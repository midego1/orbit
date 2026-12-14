package assistant

// Undo on SQLite and Postgres: only the member, in their own active chat, undoes what Ask AI changed, with their own
// access; a task changed since is left alone; a batch runs only the approved items; a retired approval is audited.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
)

// board is a project of the member with its first status, and the member's own tools.
type board struct {
	f         *routeFixture
	tools     *sessionTools
	projectID string
	statusID  string
}

func (f *routeFixture) toolsOf(userID id.ID) *sessionTools {
	return &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
		return f.service.principal(ctx, f.workspaceID, id.New(), userID)
	}}
}

func (f *routeFixture) board() *board {
	f.t.Helper()
	b := &board{f: f, tools: f.toolsOf(f.memberID)}
	b.projectID = b.must("create_project", `{"name":"Launch","key":"LCH"}`)["id"].(string)
	status := b.must("list_task_statuses", `{"project_id":"`+b.projectID+`"}`)["items"].([]any)[0]
	b.statusID = status.(map[string]any)["id"].(string)
	return b
}

func (b *board) must(name, args string) map[string]any {
	b.f.t.Helper()
	value, err := b.tools.Call(context.Background(), name, json.RawMessage(args))
	if err != nil {
		b.f.t.Fatalf("%s %s: %v", name, args, err)
	}
	return objectOf(value)
}

func (b *board) createArgs(title string) string {
	return fmt.Sprintf(`{"project_id":%q,"status_id":%q,"title":%q}`, b.projectID, b.statusID, title)
}

func (b *board) task(taskID string) map[string]any {
	return b.must("get_task", `{"task_id":"`+taskID+`"}`)
}

func version(task map[string]any) int64 {
	v, _ := versionOf(task["version"])
	return v
}

// change asks Ask AI for one change and approves it.
func (f *routeFixture) change(thread, name, args string) {
	f.t.Helper()
	f.provider.steps = []step{use(call("toolu_"+id.New().String()[:8], name, args)), say("Done.")}
	f.resume(f.member, thread, interruptOf(f.t, f.ask(f.member, thread, "please")), true)
}

// undoStates are the summary cards' undo entries of the conversation, in order: id and state.
func (f *routeFixture) undoStates(token, path string) [][2]string {
	f.t.Helper()
	view := f.ok(token, http.MethodGet, path, "")["conversation"].(map[string]any)
	out := [][2]string{}
	for _, raw := range view["messages"].([]any) {
		message := raw.(map[string]any)
		content, _ := message["content"].(string)
		var parsed map[string]any
		if message["role"] != "tool" || json.Unmarshal([]byte(content), &parsed) != nil {
			continue
		}
		card, _ := parsed["card"].(map[string]any)
		if card["kind"] != "summary" {
			continue
		}
		for _, entry := range card["changes"].([]any) {
			if undo, ok := entry.(map[string]any)["undo"].(map[string]any); ok {
				out = append(out, [2]string{undo["id"].(string), undo["state"].(string)})
			} else {
				out = append(out, [2]string{"", "none"})
			}
		}
	}
	return out
}

func (f *routeFixture) undo(token, thread string, ids ...string) (int, map[string]any) {
	f.t.Helper()
	encoded, _ := json.Marshal(map[string]any{"ids": ids})
	return f.call(token, http.MethodPost, f.path("/conversations/"+thread+"/undo"), string(encoded))
}

// undone asks for an undo that must be answered, and returns its outcomes in order.
func (f *routeFixture) undone(thread string, ids ...string) string {
	f.t.Helper()
	status, body := f.undo(f.member, thread, ids...)
	return outcomesOf(f.t, status, body)
}

func outcomesOf(t *testing.T, status int, body map[string]any) string {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("undo: status %d, %v", status, body)
	}
	words := []string{}
	for _, raw := range body["results"].([]any) {
		words = append(words, raw.(map[string]any)["outcome"].(string))
	}
	return strings.Join(words, ",")
}

func TestUndoPutsBackAnUpdateAndTrashesACreatedTask(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Ship it"))
		var taskID string
		if err := f.database.Pool().QueryRowContext(context.Background(),
			"SELECT id FROM tasks WHERE title = 'Ship it'").Scan(&taskID); err != nil {
			t.Fatal(err)
		}
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Shipped","priority":"high"}`,
			taskID, version(b.task(taskID))))
		states := f.undoStates(f.member, f.path("/conversation"))
		if len(states) != 2 || states[0][1] != "available" || states[1][1] != "available" {
			t.Fatalf("states %v", states)
		}
		created, updated := states[0][0], states[1][0]

		// the older change first: the later one to the same task stands in its way
		if got := f.undone(thread, created); got != "conflict" {
			t.Fatalf("undo of the create under an update: %s", got)
		}
		// both at once: newest first, so both go
		if got := f.undone(thread, created, updated); got != "undone,undone" {
			t.Fatalf("undo all: %s", got)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE id = $1 AND deleted_at IS NOT NULL AND title = 'Ship it'",
			taskID); n != 1 {
			t.Fatal("the task is in the trash with its first title")
		}
		if got := f.undone(thread, updated); got != "already_undone" {
			t.Fatalf("again: %s", got)
		}
		states = f.undoStates(f.member, f.path("/conversation"))
		if states[0][1] != "undone" || states[1][1] != "undone" {
			t.Fatalf("states %v", states)
		}
		// an audit row for each undo tried on a task, as the member
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE workspace_id = $1 AND action = 'assistant.undo' "+
			"AND actor_id = $2 AND outcome = 'success'", f.workspaceID, f.memberID); n != 2 {
			t.Fatalf("assistant.undo rows %d", n)
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE workspace_id = $1 AND action = 'task.updated' "+
			"AND actor_id = $2 AND metadata_json LIKE '%\"via\":\"assistant\"%'", f.workspaceID, f.memberID); n < 2 {
			t.Fatalf("task.updated via the assistant %d", n)
		}
		// the model hears of it with the next message, from Orbit
		f.provider.steps = []step{say("Noted.")}
		f.ask(f.member, thread, "what now?")
		messages := f.provider.last().Messages
		blocks := messages[len(messages)-1].Content
		note := blocks[len(blocks)-2].Text
		if !strings.HasPrefix(note, "<orbit-note>") || !strings.Contains(note, "now in the trash") ||
			blocks[len(blocks)-1].Text != "what now?" {
			t.Fatalf("blocks %+v", blocks)
		}
		// told once
		f.provider.steps = []step{say("Sure.")}
		f.ask(f.member, thread, "and then?")
		if last := f.provider.last().Messages; strings.Contains(fmt.Sprint(last[len(last)-1].Content), "<orbit-note>") {
			t.Fatal("the note came twice")
		}
	})
}

func TestUndoLeavesATaskThatChangedSince(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Ship it"))
		taskID := b.must("list_tasks", `{"project_id":"`+b.projectID+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		b.must("update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Mine now"}`, taskID,
			version(b.task(taskID))))
		undoID := f.undoStates(f.member, f.path("/conversation"))[0][0]
		if got := f.undone(thread, undoID); got != "conflict" {
			t.Fatalf("undo: %s", got)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE id = $1 AND deleted_at IS NULL AND title = 'Mine now'",
			taskID); n != 1 {
			t.Fatal("a task changed since was touched")
		}
		if states := f.undoStates(f.member, f.path("/conversation")); states[0][1] != "conflict" {
			t.Fatalf("states %v", states)
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE workspace_id = $1 AND action = 'assistant.undo' "+
			"AND outcome = 'failure'", f.workspaceID); n != 1 {
			t.Fatalf("failed undo rows %d", n)
		}
	})
}

func TestUndoChainsAcrossRequestsWhileTheTaskStaysAsItWasLeft(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		taskID := b.must("create_task", b.createArgs("First"))["id"].(string)
		thread := f.conversation(f.member)
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Second"}`, taskID,
			version(b.task(taskID))))
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Third"}`, taskID,
			version(b.task(taskID))))
		states := f.undoStates(f.member, f.path("/conversation"))
		if got := f.undone(thread, states[1][0]); got != "undone" {
			t.Fatalf("later: %s", got)
		}
		if got := f.undone(thread, states[0][0]); got != "undone" {
			t.Fatalf("earlier, in another request: %s", got)
		}
		if title := b.task(taskID)["title"]; title != "First" {
			t.Fatalf("title %v", title)
		}

		// once the task changed after the later undo, the earlier change stays
		thread = f.conversation(f.member)
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Second"}`, taskID,
			version(b.task(taskID))))
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Third"}`, taskID,
			version(b.task(taskID))))
		states = f.undoStates(f.member, f.path("/conversation"))
		if got := f.undone(thread, states[1][0]); got != "undone" {
			t.Fatalf("later: %s", got)
		}
		b.must("update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"priority":"low"}`, taskID,
			version(b.task(taskID))))
		if got := f.undone(thread, states[0][0]); got != "conflict" {
			t.Fatalf("earlier after another change: %s", got)
		}
		if title := b.task(taskID)["title"]; title != "Second" {
			t.Fatalf("title %v", title)
		}
	})
}

func TestUndoIsOnlyForTheOwnersActiveChatAndNeverDuringARun(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Ship it"))
		undoID := f.undoStates(f.member, f.path("/conversation"))[0][0]

		for _, body := range []string{`{"ids":[]}`, `{"ids":[""]}`, `{"ids":["` + strings.Repeat("x", 65) + `"]}`,
			`{"ids":[` + strings.TrimSuffix(strings.Repeat(`"a",`, maxUndoIDs+1), ",") + `]}`} {
			if status, _ := f.call(f.member, http.MethodPost, f.path("/conversations/"+thread+"/undo"),
				body); status != http.StatusUnprocessableEntity {
				t.Fatalf("%s: status %d", body, status)
			}
		}
		// another member's conversation is not found, whoever asks
		if status, _ := f.undo(f.owner, thread, undoID); status != http.StatusNotFound {
			t.Fatalf("the owner of the workspace: %d", status)
		}
		if got := f.undone(thread, "nope"); got != "not_found" {
			t.Fatalf("an unknown id: %s", got)
		}
		// while a run holds the conversation
		f.exec("UPDATE assistant_conversations SET run_id = 'run-x', run_until = $1 WHERE id = $2",
			timestamp.Now().Int64()+60_000, thread)
		if status, body := f.undo(f.member, thread, undoID); status != http.StatusConflict || body["code"] != "busy" {
			t.Fatalf("during a run: %d %v", status, body)
		}
		f.exec("UPDATE assistant_conversations SET run_id = NULL, run_until = NULL WHERE id = $1", thread)
		// past its 24 hours
		conversationID, _ := id.Parse(thread)
		found, err := f.service.store.Get(context.Background(), conversationID, f.workspaceID, f.memberID, timestamp.Now())
		if err != nil || found == nil {
			t.Fatal(err)
		}
		found.State.Undo[0].ExpiresAt = timestamp.Now().Int64() - 1
		encoded, _ := encodeState(&found.State)
		f.exec("UPDATE assistant_conversations SET state_json = $1 WHERE id = $2", string(encoded), thread)
		if got := f.undone(thread, undoID); got != "expired" {
			t.Fatalf("expired: %s", got)
		}
		if states := f.undoStates(f.member, f.path("/conversation")); states[0][1] != "expired" {
			t.Fatalf("states %v", states)
		}
		// an earlier chat of the history is read-only, and its cards have no Undo
		f.conversation(f.member)
		if status, body := f.undo(f.member, thread, undoID); status != http.StatusConflict || body["code"] != "read_only" {
			t.Fatalf("an earlier chat: %d %v", status, body)
		}
		if states := f.undoStates(f.member, f.path("/conversations/"+thread)); states[0][1] != "none" {
			t.Fatalf("earlier chat states %v", states)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title = 'Ship it' AND deleted_at IS NULL"); n != 1 {
			t.Fatal("a refused undo changed the task")
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE action = 'assistant.undo'"); n != 0 {
			t.Fatalf("refusals from the stored state are not audited: %d", n)
		}
	})
}

func TestUndoOfACreatedTaskKeepsItWhenItHasSubIssues(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Parent"))
		parentID := b.must("list_tasks", `{"project_id":"`+b.projectID+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		b.must("create_task", fmt.Sprintf(`{"project_id":%q,"status_id":%q,"title":"Child","parent_task_id":%q}`,
			b.projectID, b.statusID, parentID))
		undoID := f.undoStates(f.member, f.path("/conversation"))[0][0]
		status, body := f.undo(f.member, thread, undoID)
		if got := outcomesOf(t, status, body); got != "conflict" ||
			!strings.Contains(fmt.Sprint(body), "has sub-issues now") {
			t.Fatalf("undo: %v", body)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL"); n != 2 {
			t.Fatalf("live tasks %d", n)
		}
	})
}

// scriptedTools answers each tool with a fixed result or error, recording the calls.
type scriptedTools struct {
	calls   []string
	results map[string]string
	errors  map[string]string
}

func (s *scriptedTools) Call(_ context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	s.calls = append(s.calls, name+" "+string(input))
	if message, ok := s.errors[name]; ok {
		return nil, errors.New(message)
	}
	if result, ok := s.results[name]; ok {
		return json.RawMessage(result), nil
	}
	return json.RawMessage(`{}`), nil
}

func TestASubIssueAddedDuringTheUndoIsNeverReportedAsAClean(t *testing.T) {
	record := UndoRecord{ID: "u1", Tool: "create_task", TaskID: id.New().String(), Key: "LCH-1", AfterVersion: 1,
		ExpiresAt: 1 << 62, State: UndoAvailable}
	base := map[string]string{"get_task": `{"version":1}`, "list_tasks": `{"items":[]}`}
	for name, test := range map[string]struct {
		trash, restoreError, want string
	}{
		"alone":          {trash: `{"items":[{"id":"%s","version":2,"trashed_descendant_count":0}]}`, want: ""},
		"restored":       {trash: `{"items":[{"id":"%s","version":2,"trashed_descendant_count":1}]}`, want: "put back from the trash"},
		"restore failed": {trash: `{"items":[{"id":"%s","version":2,"trashed_descendant_count":1}]}`, restoreError: "boom", want: "could not put it back"},
		"not found":      {trash: `{"items":[],"next_cursor":null}`, want: "could not check"},
		"unreadable":     {want: "could not check"},
	} {
		t.Run(name, func(t *testing.T) {
			tools := &scriptedTools{results: map[string]string{}, errors: map[string]string{}}
			for tool, result := range base {
				tools.results[tool] = result
			}
			if test.trash != "" {
				tools.results["list_task_trash"] = fmt.Sprintf(test.trash, record.TaskID)
			} else {
				tools.errors["list_task_trash"] = "unavailable"
			}
			if test.restoreError != "" {
				tools.errors["restore_task"] = test.restoreError
			}
			_, failure := undoOne(context.Background(), tools, record, nil)
			switch {
			case test.want == "" && failure != nil:
				t.Fatalf("failure %+v", failure)
			case test.want != "" && (failure == nil || !strings.Contains(failure.message, test.want)):
				t.Fatalf("failure %+v, want %q", failure, test.want)
			}
			restored := strings.Contains(strings.Join(tools.calls, "\n"), "restore_task")
			if restored != strings.Contains(test.trash, `"trashed_descendant_count":1`) {
				t.Fatalf("calls %v", tools.calls)
			}
		})
	}
}

func TestABatchRunsThroughMCPAsTheMemberWithTheApprovedItemsOnly(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.provider.steps = []step{use(call("toolu_b", proposeChangesTool, proposal(
			change("create_task", b.createArgs("One")), change("create_task", b.createArgs("Two")),
			change("update_task", `{"task_id":"`+id.New().String()+`","title":"Gone"}`),
			change("create_task", b.createArgs("Three"))))), say("Reported.")}
		interruptID := interruptOf(t, f.ask(f.member, thread, "set up the board"))
		if n := f.count("SELECT COUNT(*) FROM tasks"); n != 0 {
			t.Fatal("nothing runs before the approval")
		}
		resume := func(items any) []Event {
			return f.run(f.member, map[string]any{"threadId": thread, "runId": "run-" + id.New().String(),
				"messages": []any{}, "resume": []any{map[string]any{"interruptId": interruptID, "status": "resolved",
					"payload": map[string]any{"approved": true, "items": items}}}})
		}
		if events := resume([]any{1}); events[len(events)-1]["code"] != "invalid_input" {
			t.Fatalf("items that are not ids: %v", events)
		}
		if events := resume([]string{"c9"}); events[len(events)-1]["code"] != "invalid_selection" {
			t.Fatalf("an id the batch does not have: %v", events)
		}
		resume([]string{"c1", "c3", "c4"})
		var titles []string
		rows, err := f.database.Pool().QueryContext(context.Background(), "SELECT title FROM tasks ORDER BY title")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var title string
			_ = rows.Scan(&title)
			titles = append(titles, title)
		}
		rows.Close()
		if strings.Join(titles, ",") != "One" {
			t.Fatalf("tasks %v", titles)
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE action = 'assistant.change' AND actor_id = $1",
			f.memberID); n != 2 {
			t.Fatalf("assistant.change rows %d", n)
		}
		// the made change can be undone from its summary card
		states := f.undoStates(f.member, f.path("/conversation"))
		if len(states) != 4 || states[0][1] != "available" || states[1][1] != "none" {
			t.Fatalf("states %v", states)
		}
	})
}

func TestARetiredApprovalIsAuditedAsDeclinedOnce(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		retired := func() int64 {
			return f.count("SELECT COUNT(*) FROM audit_events WHERE action = 'assistant.change' AND outcome = 'success' " +
				"AND metadata_json LIKE '%chat_retired%'")
		}
		// New chat while a batch of two waits
		first := f.conversation(f.member)
		f.provider.steps = []step{use(call("toolu_b", proposeChangesTool, proposal(
			change("create_task", b.createArgs("One")), change("create_task", b.createArgs("Two")))))}
		interruptOf(t, f.ask(f.member, first, "two"))
		second := f.conversation(f.member)
		if n := retired(); n != 2 {
			t.Fatalf("after New chat: %d", n)
		}
		// continuing the first one while a change waits in the second
		f.provider.steps = []step{use(call("toolu_c", "create_task", b.createArgs("Three")))}
		interruptOf(t, f.ask(f.member, second, "three"))
		f.ok(f.member, http.MethodPost, f.path("/conversations/"+first+"/continue"), "")
		if n := retired(); n != 3 {
			t.Fatalf("after continue: %d", n)
		}
		// a chat left alone: its approval is audited when the next run retires it, once
		f.provider.steps = []step{use(call("toolu_d", "create_task", b.createArgs("Four")))}
		interruptOf(t, f.ask(f.member, first, "four"))
		f.exec("UPDATE assistant_conversations SET updated_at = $1 WHERE id = $2",
			timestamp.Now().Int64()-idleWindow-60_000, first)
		f.provider.steps = []step{say("Hello.")}
		f.ask(f.member, first, "hello")
		f.provider.steps = []step{say("Again.")}
		f.ask(f.member, first, "again")
		if n := retired(); n != 4 {
			t.Fatalf("after idle: %d", n)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks"); n != 0 {
			t.Fatal("a retired approval ran")
		}
	})
}

// summaryChanges are the summary cards' lines of the conversation, in order.
func (f *routeFixture) summaryChanges(token string) []map[string]any {
	f.t.Helper()
	view := f.ok(token, http.MethodGet, f.path("/conversation"), "")["conversation"].(map[string]any)
	out := []map[string]any{}
	for _, raw := range view["messages"].([]any) {
		message := raw.(map[string]any)
		content, _ := message["content"].(string)
		var parsed map[string]any
		if message["role"] != "tool" || json.Unmarshal([]byte(content), &parsed) != nil {
			continue
		}
		if card, _ := parsed["card"].(map[string]any); card["kind"] == "summary" {
			for _, entry := range card["changes"].([]any) {
				out = append(out, entry.(map[string]any))
			}
		}
	}
	return out
}

func TestADescriptionChangeGetsNoUndoAndTheSummarySaysWhy(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		taskID := b.must("create_task", b.createArgs("Spec"))["id"].(string)
		// a description with what Markdown cannot hold: a colour, an alignment, a toggle and block ids
		blocks := `[{"id":"blk-red","type":"paragraph","props":{"textColor":"red","backgroundColor":"default",` +
			`"textAlignment":"center"},"content":[{"type":"text","text":"Red and centred","styles":{}}],"children":[]},` +
			`{"id":"blk-toggle","type":"toggleListItem","props":{"textColor":"default","backgroundColor":"default",` +
			`"textAlignment":"left"},"content":[{"type":"text","text":"Folded","styles":{}}],"children":[]}]`
		if _, err := f.database.Pool().ExecContext(context.Background(),
			"UPDATE tasks SET description_json = $1, description = $2 WHERE id = $3", blocks, "Red and centred\n\n- Folded",
			taskID); err != nil {
			t.Fatal(err)
		}
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"description":"Plain now"}`,
			taskID, version(b.task(taskID))))
		changes := f.summaryChanges(f.member)
		if len(changes) != 1 || changes[0]["undo"] != nil || !strings.Contains(fmt.Sprint(changes[0]["noUndo"]),
			"cannot undo a description change") {
			t.Fatalf("a description change: %v", changes)
		}
		// with the description put back by hand (as the member would), a later title change still has its undo, and
		// that undo leaves the description's blocks exactly as they are
		if _, err := f.database.Pool().ExecContext(context.Background(),
			"UPDATE tasks SET description_json = $1 WHERE id = $2", blocks, taskID); err != nil {
			t.Fatal(err)
		}
		f.change(thread, "update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Spec v2"}`,
			taskID, version(b.task(taskID))))
		changes = f.summaryChanges(f.member)
		undo, _ := changes[1]["undo"].(map[string]any)
		if undo == nil || changes[1]["noUndo"] != nil {
			t.Fatalf("a title change: %v", changes[1])
		}
		if got := f.undone(thread, undo["id"].(string)); got != "undone" {
			t.Fatalf("undo: %s", got)
		}
		var title, stored string
		if err := f.database.Pool().QueryRowContext(context.Background(),
			"SELECT title, description_json FROM tasks WHERE id = $1", taskID).Scan(&title, &stored); err != nil {
			t.Fatal(err)
		}
		var want, got any
		_ = json.Unmarshal([]byte(blocks), &want)
		if err := json.Unmarshal([]byte(stored), &got); err != nil || title != "Spec" || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("after the undo: %q %s", title, stored)
		}
	})
}

func TestUndoOfACreatedTaskKeepsItWhenItHasComments(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Discussed"))
		taskID := b.must("list_tasks", `{"project_id":"`+b.projectID+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		// someone else comments: the task's version stays, but the comment would go to the trash with it
		owner := &board{f: f, tools: f.toolsOf(f.ownerID)}
		owner.must("create_comment", fmt.Sprintf(`{"task_id":%q,"body":"Keep this, please"}`, taskID))
		undoID := f.undoStates(f.member, f.path("/conversation"))[0][0]
		status, body := f.undo(f.member, thread, undoID)
		if got := outcomesOf(t, status, body); got != "conflict" {
			t.Fatalf("undo: %s", got)
		}
		if message := body["results"].([]any)[0].(map[string]any)["message"].(string); !strings.Contains(message, "has comments now") {
			t.Fatalf("message %q", message)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE id = $1 AND deleted_at IS NULL", taskID); n != 1 {
			t.Fatal("the task and its comment stay")
		}
		// the audit row names the task and the change it tried to undo
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE action = 'assistant.undo' AND outcome = 'failure' "+
			"AND metadata_json LIKE $1 AND metadata_json LIKE '%\"tool\":\"create_task\"%'", "%\"task_id\":\""+taskID+"\"%"); n != 1 {
			t.Fatalf("assistant.undo rows with the task %d", n)
		}
	})
}

// hideProject makes a project private and takes the member off it: they can no longer open its tasks.
func (f *routeFixture) hideProject(projectID string) {
	f.t.Helper()
	for _, statement := range []string{"UPDATE projects SET private = 1 WHERE id = $1",
		"DELETE FROM project_members WHERE project_id = $1 AND user_id = $2"} {
		args := []any{projectID}
		if strings.Contains(statement, "$2") {
			args = append(args, f.memberID.String())
		}
		if _, err := f.database.Pool().ExecContext(context.Background(), statement, args...); err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestUndoAfterTheMemberLostAccessToTheTaskChangesNothing(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		thread := f.conversation(f.member)
		f.change(thread, "create_task", b.createArgs("Secret soon"))
		taskID := b.must("list_tasks", `{"project_id":"`+b.projectID+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		undoID := f.undoStates(f.member, f.path("/conversation"))[0][0]
		f.hideProject(b.projectID)
		status, body := f.undo(f.member, thread, undoID)
		if got := outcomesOf(t, status, body); got != "conflict" {
			t.Fatalf("undo: %s", got)
		}
		if message := body["results"].([]any)[0].(map[string]any)["message"].(string); !strings.Contains(message, "can no longer open it") {
			t.Fatalf("message %q", message)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE id = $1 AND deleted_at IS NULL", taskID); n != 1 {
			t.Fatal("the task stays where it is")
		}
	})
}

func TestABatchStopsAtATaskTheMemberCannotEdit(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		b := f.board()
		// the owner's task in a project the member cannot see
		owner := &board{f: f, tools: f.toolsOf(f.ownerID)}
		owner.projectID = owner.must("create_project", `{"name":"Board","key":"BRD"}`)["id"].(string)
		owner.statusID = owner.must("list_task_statuses", `{"project_id":"`+owner.projectID+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		hidden := owner.must("create_task", owner.createArgs("Salaries"))
		f.hideProject(owner.projectID)
		thread := f.conversation(f.member)
		f.provider.steps = []step{use(call("toolu_h", proposeChangesTool, proposal(
			change("create_task", b.createArgs("One")),
			change("update_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d,"title":"Mine"}`, hidden["id"], version(hidden))),
			change("create_task", b.createArgs("Three"))))), say("Reported.")}
		interruptID := interruptOf(t, f.ask(f.member, thread, "set up the board"))
		f.run(f.member, map[string]any{"threadId": thread, "runId": "run-" + id.New().String(), "messages": []any{},
			"resume": []any{map[string]any{"interruptId": interruptID, "status": "resolved",
				"payload": map[string]any{"approved": true, "items": []string{"c1", "c2", "c3"}}}}})
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title = 'Salaries' AND id = $1", hidden["id"]); n != 1 {
			t.Fatal("the hidden task is unchanged")
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title IN ('One', 'Three')"); n != 1 {
			t.Fatal("the batch stopped at the failure")
		}
		outcomes := []string{}
		for _, entry := range f.summaryChanges(f.member) {
			outcomes = append(outcomes, entry["outcome"].(string))
		}
		if strings.Join(outcomes, ",") != "applied,failed,skipped" {
			t.Fatalf("outcomes %v", outcomes)
		}
	})
}
