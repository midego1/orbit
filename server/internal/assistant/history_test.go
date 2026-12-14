package assistant

// The history on SQLite and Postgres: New chat archives the open conversation, only the member sees, opens, renames,
// continues or deletes their own, only the active one runs, and switching away retires what waited for approval.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"github.com/coollabsio/orbit/apps/server/migrations"
	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
	"github.com/coollabsio/orbit/server/internal/testdb"
)

func (f *routeFixture) history(token, query string) ([]map[string]any, any) {
	f.t.Helper()
	page := f.ok(token, http.MethodGet, f.path("/conversations"+query), "")
	rows := []map[string]any{}
	for _, row := range page["conversations"].([]any) {
		rows = append(rows, row.(map[string]any))
	}
	return rows, page["next_cursor"]
}

func (f *routeFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.database.Pool().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func TestHistoryKeepsEarlierChatsForTheirMemberOnly(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		first := f.conversation(f.member)
		f.provider.steps = []step{say("Hello.")}
		f.ask(f.member, first, "  First\nquestion\tabout the launch ")
		rows, next := f.history(f.member, "")
		if len(rows) != 1 || rows[0]["id"] != first || rows[0]["title"] != "First question about the launch" ||
			rows[0]["message_count"] != float64(2) || rows[0]["active"] != true || next != nil {
			t.Fatalf("history %v %v", rows, next)
		}

		// New chat archives the open one; an empty chat is not listed
		second := f.conversation(f.member)
		rows, _ = f.history(f.member, "")
		if len(rows) != 1 || rows[0]["id"] != first || rows[0]["active"] != false {
			t.Fatalf("after a new chat %v", rows)
		}
		current := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")["conversation"].(map[string]any)
		if current["id"] != second {
			t.Fatalf("current %v", current)
		}
		// an archived chat does not run
		if events := f.ask(f.member, first, "more"); events[len(events)-1]["code"] != "conversation_gone" {
			t.Fatalf("a run on an archived chat: %v", events)
		}
		opened := f.ok(f.member, http.MethodGet, f.path("/conversations/"+first), "")["conversation"].(map[string]any)
		if opened["active"] != false || len(opened["messages"].([]any)) != 2 {
			t.Fatalf("opened %v", opened)
		}

		// nobody else's: not the owner of the workspace, not a stranger
		if rows, _ := f.history(f.owner, ""); len(rows) != 0 {
			t.Fatalf("the owner lists %v", rows)
		}
		for _, request := range []struct{ method, path, body string }{
			{http.MethodGet, "/conversations/" + first, ""},
			{http.MethodPatch, "/conversations/" + first, `{"title":"Mine now"}`},
			{http.MethodDelete, "/conversations/" + first, ""},
			{http.MethodPost, "/conversations/" + first + "/continue", ""},
		} {
			if status, _ := f.call(f.owner, request.method, f.path(request.path), request.body); status != http.StatusNotFound {
				t.Fatalf("owner %s %s: %d", request.method, request.path, status)
			}
			if status, _ := f.call(f.stranger, request.method, f.path(request.path), request.body); status != http.StatusNotFound {
				t.Fatalf("stranger %s %s: %d", request.method, request.path, status)
			}
		}

		// rename: whitespace runs become one space; empty, too long or with control characters is refused
		renamed := f.ok(f.member, http.MethodPatch, f.path("/conversations/"+first), `{"title":"  Launch \n plan "}`)
		if renamed["conversation"].(map[string]any)["title"] != "Launch plan" {
			t.Fatalf("renamed %v", renamed)
		}
		for _, title := range []string{"   ", strings.Repeat("a", 121), "bad\u0007name", "bad‮name"} {
			encoded, _ := json.Marshal(map[string]string{"title": title})
			if status, _ := f.call(f.member, http.MethodPatch, f.path("/conversations/"+first), string(encoded)); status != http.StatusUnprocessableEntity {
				t.Fatalf("title %q: %d", title, status)
			}
		}
		// a later message keeps the member's own title
		f.ok(f.member, http.MethodPost, f.path("/conversations/"+first+"/continue"), "")
		f.provider.steps = []step{say("Sure.")}
		f.ask(f.member, first, "and the date?")
		rows, _ = f.history(f.member, "")
		if len(rows) != 1 || rows[0]["title"] != "Launch plan" || rows[0]["message_count"] != float64(4) ||
			rows[0]["active"] != true {
			t.Fatalf("continued %v", rows)
		}
		// the empty chat that was open is gone, not archived
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id = $1", second); n != 0 {
			t.Fatal("an empty chat is deleted when the member switches away")
		}

		// delete: the open chat too; then the panel starts a new one
		if status, _ := f.call(f.member, http.MethodDelete, f.path("/conversations/"+first), ""); status != http.StatusNoContent {
			t.Fatalf("delete: %d", status)
		}
		if rows, _ := f.history(f.member, ""); len(rows) != 0 {
			t.Fatalf("after delete %v", rows)
		}
		if status, _ := f.call(f.member, http.MethodDelete, f.path("/conversations/"+first), ""); status != http.StatusNotFound {
			t.Fatalf("delete again: %d", status)
		}
	})
}

func TestHistoryPagesNewestFirst(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		now := timestamp.Now().Int64()
		ids := []string{}
		for i := 0; i < 5; i++ {
			conversationID := id.New()
			ids = append(ids, conversationID.String())
			// two share an update time: the id orders them
			updated := now - int64(i/2)*1000
			f.exec("INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, created_at, updated_at, "+
				"expires_at, message_count, active, title) VALUES ($1, $2, $3, '{}', $4, $4, $5, 2, 0, $6)",
				conversationID, f.workspaceID, f.memberID, updated, now+60_000, fmt.Sprint("chat ", i))
		}
		// an expired one is not listed
		f.exec("INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, created_at, updated_at, "+
			"expires_at, message_count, active) VALUES ($1, $2, $3, '{}', $4, $4, $4, 2, 0)", id.New(), f.workspaceID,
			f.memberID, now-1)
		seen := []string{}
		cursor := ""
		for pages := 0; pages < 10; pages++ {
			query := "?limit=2"
			if cursor != "" {
				query += "&before=" + cursor
			}
			rows, next := f.history(f.member, query)
			for _, row := range rows {
				seen = append(seen, row["id"].(string))
			}
			if next == nil {
				break
			}
			cursor = next.(string)
		}
		if len(seen) != 5 {
			t.Fatalf("seen %v", seen)
		}
		for i := 1; i < len(seen); i++ {
			var before, after int64
			for _, conversationID := range []struct {
				id  string
				out *int64
			}{{seen[i-1], &before}, {seen[i], &after}} {
				*conversationID.out = f.count("SELECT updated_at FROM assistant_conversations WHERE id = $1", conversationID.id)
			}
			if before < after || (before == after && seen[i-1] < seen[i]) {
				t.Fatalf("order %v", seen)
			}
		}
		if status, _ := f.call(f.member, http.MethodGet, f.path("/conversations?before=nonsense"), ""); status != http.StatusBadRequest {
			t.Fatalf("bad cursor: %d", status)
		}
	})
}

func TestANewChatKeepsTheNewestConversations(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		now := timestamp.Now().Int64()
		oldest := id.New()
		for i := 0; i < maxConversations; i++ {
			conversationID := id.New()
			if i == 0 {
				conversationID = oldest
			}
			f.exec("INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, created_at, updated_at, "+
				"expires_at, message_count, active) VALUES ($1, $2, $3, '{}', $4, $4, $5, 2, 0)",
				conversationID, f.workspaceID, f.memberID, now-int64(maxConversations-i)*1000, now+60_000)
		}
		f.conversation(f.member)
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2",
			f.workspaceID, f.memberID); n != maxConversations {
			t.Fatalf("kept %d", n)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id = $1", oldest); n != 0 {
			t.Fatal("the oldest conversation goes")
		}
	})
}

// waitingApproval starts a create_task of the member that waits for approval, in a conversation where update_task is
// allowed for the chat, and returns the conversation and the interrupt.
func (f *routeFixture) waitingApproval() (string, string) {
	f.t.Helper()
	tools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
		return f.service.principal(ctx, f.workspaceID, id.New(), f.memberID)
	}}
	project, err := tools.Call(context.Background(), "create_project", json.RawMessage(`{"name":"Launch","key":"LCH"}`))
	if err != nil {
		f.t.Fatal(err)
	}
	projectID := objectOf(project)["id"].(string)
	statuses, err := tools.Call(context.Background(), "list_task_statuses", json.RawMessage(`{"project_id":"`+projectID+`"}`))
	if err != nil {
		f.t.Fatal(err)
	}
	statusID := objectOf(statuses)["items"].([]any)[0].(map[string]any)["id"].(string)
	thread := f.conversation(f.member)
	f.provider.steps = []step{
		use(call("toolu_1", "create_task", `{"project_id":"`+projectID+`","status_id":"`+statusID+`","title":"Ship it"}`)),
	}
	interruptID := interruptOf(f.t, f.ask(f.member, thread, "add a task Ship it"))
	conversationID, _ := id.Parse(thread)
	found, err := f.service.store.Get(context.Background(), conversationID, f.workspaceID, f.memberID, timestamp.Now())
	if err != nil || found == nil {
		f.t.Fatal(err)
	}
	found.State.AllowedTools["update_task"] = true
	encoded, err := encodeState(&found.State)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec("UPDATE assistant_conversations SET state_json = $1 WHERE id = $2", string(encoded), thread)
	return thread, interruptID
}

// alternates reports whether the model's messages alternate between user and assistant turns.
func alternates(messages []Message) bool {
	for i := 1; i < len(messages); i++ {
		if messages[i].Role == messages[i-1].Role {
			return false
		}
	}
	return true
}

func TestSwitchingAwayExpiresTheWaitingApproval(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		thread, interruptID := f.waitingApproval()
		f.conversation(f.member)

		// the archived chat shows no approval card, and its approval and its "Allow in this chat" are gone
		opened := f.ok(f.member, http.MethodGet, f.path("/conversations/"+thread), "")
		if strings.Contains(fmt.Sprint(opened), interruptID) || !strings.Contains(fmt.Sprint(opened), "expired") {
			t.Fatalf("opened %v", opened)
		}
		conversationID, _ := id.Parse(thread)
		archived, err := f.service.store.Get(context.Background(), conversationID, f.workspaceID, f.memberID, timestamp.Now())
		if err != nil || archived.State.Pending != nil || len(archived.State.AllowedTools) != 0 {
			t.Fatalf("archived %+v %v", archived, err)
		}

		// continued, the old approval cannot be applied
		f.ok(f.member, http.MethodPost, f.path("/conversations/"+thread+"/continue"), "")
		events := f.resume(f.member, thread, interruptID, true)
		if events[len(events)-1]["code"] != "no_pending_approval" {
			t.Fatalf("an old approval: %v", events)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title = 'Ship it'"); n != 0 {
			t.Fatal("the expired change was made")
		}
		// the model is told it was not done, and the turns keep alternating
		f.provider.steps = []step{say("Understood.")}
		if !strings.Contains(text(f.ask(f.member, thread, "never mind")), "Understood.") {
			t.Fatal("the continued chat runs")
		}
		messages := f.provider.last().Messages
		if !alternates(messages) || !strings.Contains(fmt.Sprint(messages), "expired") {
			t.Fatalf("messages %+v", messages)
		}
	})
}

func TestAChatLeftAloneStartsAfresh(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		thread, _ := f.waitingApproval()
		old := timestamp.Now().Int64() - idleWindow - 60_000
		f.exec("UPDATE assistant_conversations SET updated_at = $1 WHERE id = $2", old, thread)

		// the panel opens a new chat; the old one stays in the history
		if current := f.ok(f.member, http.MethodGet, f.path("/conversation"), ""); current["conversation"] != nil {
			t.Fatalf("current %v", current)
		}
		if rows, _ := f.history(f.member, ""); len(rows) != 1 || rows[0]["id"] != thread {
			t.Fatalf("history %v", rows)
		}
		// a tab left open on it: its approval expires, it is not answered as "moved on"
		f.provider.steps = []step{say("Hi again.")}
		f.ask(f.member, thread, "hello")
		messages := f.provider.last().Messages
		if !alternates(messages) || !strings.Contains(fmt.Sprint(messages), expiredText) ||
			strings.Contains(fmt.Sprint(messages), movedOnText) {
			t.Fatalf("messages %+v", messages)
		}
	})
}

func TestTitlesFollowTheFirstMessage(t *testing.T) {
	long := strings.Repeat("word ", 30)
	for _, test := range []struct {
		in   string
		want string
	}{
		{"  plain ", "plain"},
		{"a\r\nb\tc", "a  b c"},
		{"   ", ""},
		{long, strings.TrimRight(long[:79], " ") + "…"},
		{strings.Repeat("é", 80), strings.Repeat("é", 80)},
		{strings.Repeat("é", 81), strings.Repeat("é", 79) + "…"},
	} {
		got := ""
		if title := deriveTitle(test.in); title != nil {
			got = *title
		}
		if got != test.want {
			t.Errorf("deriveTitle(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

// historyBackfill is the statements of the migration that made the history which fill in the title, the message
// count and the active conversation of the conversations that existed before it.
// historyMigration is the statements of the history migration for the backend, as the server embeds them.
func historyMigration(t *testing.T, backend db.Backend) []string {
	t.Helper()
	pattern := "*_assistant_history.sql"
	if backend == db.Postgres {
		pattern = "postgres/" + pattern
	}
	files, err := fs.Glob(migrations.Files, pattern)
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files %v %v", files, err)
	}
	data, err := fs.ReadFile(migrations.Files, files[0])
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{}
	for _, statement := range strings.Split(string(data), ";\n") {
		lines := []string{}
		for _, line := range strings.Split(statement, "\n") {
			if !strings.HasPrefix(line, "--") {
				lines = append(lines, line)
			}
		}
		if statement = strings.TrimSpace(strings.Join(lines, "\n")); statement != "" {
			statements = append(statements, strings.TrimSuffix(statement, ";"))
		}
	}
	if len(statements) != 8 {
		t.Fatalf("migration statements %q", statements)
	}
	return statements
}

// The whole history migration, on the table as it was before it (one conversation per member, a 6-hour expiry):
// rows past the old expiry are deleted, the others get a title and a count, each member's newest becomes the active
// one, every row is kept 30 days after its last use, and the unique index allows one active row per member.
func TestTheHistoryMigrationKeepsLiveConversationsAndMakesTheNewestActive(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		ctx := context.Background()
		// back to the table before the migration
		f.exec("DROP INDEX assistant_conversations_active")
		for _, column := range []string{"title", "message_count", "active"} {
			f.exec("ALTER TABLE assistant_conversations DROP COLUMN " + column)
		}
		other := testdb.Workspace(t, f.database, f.ownerID, "Beta")
		now := timestamp.Now().Int64()
		long := strings.Repeat("é", 100)
		type row struct {
			name, state          string
			workspaceID, userID  id.ID
			updatedAt, expiresAt int64
			kept, active         bool
			title                string
			count                int64
		}
		rows := []row{
			{name: "the member's newest", state: `{"display":[{"id":"u1","role":"user","content":"  Hello\nthere\t"},` +
				`{"id":"a1","role":"assistant","content":"Hi"},{"id":"t1","role":"tool","content":"{}"},` +
				`{"id":"u2","role":"user","content":"second"}]}`, workspaceID: f.workspaceID, userID: f.memberID,
				updatedAt: now - 1000, expiresAt: now + 60_000, kept: true, active: true, title: "Hello there", count: 3},
			// left by a race of two New chats before the history: archived as it is
			{name: "the member's older", state: `{"display":[{"id":"u1","role":"user","content":"` + long + `"}]}`,
				workspaceID: f.workspaceID, userID: f.memberID, updatedAt: now - 2000, expiresAt: now + 60_000, kept: true,
				title: *deriveTitle(long), count: 1},
			{name: "past the old expiry", state: `{"display":[{"id":"u1","role":"user","content":"gone"}]}`,
				workspaceID: f.workspaceID, userID: f.ownerID, updatedAt: now - 7*3_600_000, expiresAt: now - 3_600_000},
			{name: "the owner's live one", state: `{"display":[]}`, workspaceID: f.workspaceID, userID: f.ownerID,
				updatedAt: now - 3000, expiresAt: now + 60_000, kept: true, active: true},
			{name: "another workspace", state: `not json`, workspaceID: other, userID: f.ownerID, updatedAt: now - 4000,
				expiresAt: now + 60_000, kept: true, active: true},
		}
		ids := make([]id.ID, len(rows))
		for i, r := range rows {
			ids[i] = id.New()
			f.exec("INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, created_at, updated_at, "+
				"expires_at) VALUES ($1, $2, $3, $4, $5, $5, $6)", ids[i], r.workspaceID, r.userID, r.state, r.updatedAt,
				r.expiresAt)
		}
		for _, statement := range historyMigration(t, f.database.Backend()) {
			f.exec(statement)
		}
		for i, r := range rows {
			var title sql.NullString
			var count, active, expiresAt int64
			err := f.database.Pool().QueryRowContext(ctx, "SELECT title, message_count, active, expires_at "+
				"FROM assistant_conversations WHERE id = $1", ids[i]).Scan(&title, &count, &active, &expiresAt)
			if !r.kept {
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("%s: kept (%v)", r.name, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v", r.name, err)
			}
			if title.String != r.title || title.Valid != (r.title != "") || count != r.count || (active == 1) != r.active ||
				expiresAt != r.updatedAt+conversationTTL {
				t.Fatalf("%s: %q %v %d %d %d", r.name, title.String, title.Valid, count, active, expiresAt-r.updatedAt)
			}
		}
		// one active conversation per member and workspace
		if _, err := f.database.Pool().ExecContext(ctx, "UPDATE assistant_conversations SET active = 1 WHERE id = $1",
			ids[1]); err == nil {
			t.Fatal("a second active conversation of the member")
		}
		// and the server goes on from there: the member's open chat is the newest one
		current := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")["conversation"].(map[string]any)
		if current["id"] != ids[0].String() {
			t.Fatalf("current %v", current["id"])
		}
	})
}
