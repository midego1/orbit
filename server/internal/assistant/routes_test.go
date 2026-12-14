package assistant

// The routes on SQLite and Postgres: settings, conversations, runs through the real MCP tools with a scripted model,
// usage, limits and the audit trail.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/httpx"
	"github.com/coollabsio/orbit/server/internal/mcp"
	"github.com/coollabsio/orbit/server/internal/platform/config"
	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
	"github.com/coollabsio/orbit/server/internal/session"
	"github.com/coollabsio/orbit/server/internal/teamspaces"
	"github.com/coollabsio/orbit/server/internal/testdb"
	"github.com/coollabsio/orbit/server/internal/tokenapi"
)

const testOrigin = "http://orbit.test"

var testAppKey = &[32]byte{1, 2, 3}

type routeFixture struct {
	t           *testing.T
	database    *db.Database
	router      *httpx.Router
	service     *Service
	provider    *fakeProvider
	workspaceID id.ID
	ownerID     id.ID
	memberID    id.ID
	owner       string
	member      string
	guest       string
	stranger    string
}

func eachBackend(t *testing.T, options Options, test func(t *testing.T, f *routeFixture)) {
	testdb.EachBackendNamed(t, "go_assistant_", func(t *testing.T, database *db.Database) {
		provider := &fakeProvider{}
		options := options // each backend gets its own provider
		if options.NewProvider == nil {
			options.NewProvider = func(string) Provider { return provider }
		}
		options.AppKey = testAppKey
		router := httpx.NewRouter()
		tools := mcp.NewTools(mcp.NewCalls(tokenapi.New(database, testOrigin)))
		service := NewService(database, session.NewAuthenticator(database, session.SecureCookies()), tools, options)
		Register(router, service)
		ownerID := testdb.User(t, database, "owner@example.com")
		memberID := testdb.User(t, database, "member@example.com")
		guestID := testdb.User(t, database, "guest@example.com")
		strangerID := testdb.User(t, database, "stranger@example.com")
		workspaceID := testdb.Workspace(t, database, ownerID, "Acme")
		testdb.Member(t, database, workspaceID, memberID, "member")
		testdb.Member(t, database, workspaceID, guestID, "guest")
		testdb.Workspace(t, database, strangerID, "Other")
		tx, err := database.Pool().BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := teamspaces.InsertDefault(context.Background(), tx, workspaceID, ownerID, timestamp.Now()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		test(t, &routeFixture{t: t, database: database, router: router, service: service, provider: provider,
			workspaceID: workspaceID, ownerID: ownerID, memberID: memberID,
			owner: testdb.Session(t, database, ownerID), member: testdb.Session(t, database, memberID),
			guest: testdb.Session(t, database, guestID), stranger: testdb.Session(t, database, strangerID)})
	})
}

func (f *routeFixture) path(rest string) string {
	return "/api/v1/workspaces/" + f.workspaceID.String() + "/assistant" + rest
}

func (f *routeFixture) raw(token, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	return response
}

func (f *routeFixture) call(token, method, path, body string) (int, map[string]any) {
	f.t.Helper()
	response := f.raw(token, method, path, body)
	var decoded map[string]any
	if response.Body.Len() > 0 {
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			f.t.Fatalf("%s %s: %v: %s", method, path, err, response.Body)
		}
	}
	return response.Code, decoded
}

func (f *routeFixture) ok(token, method, path, body string) map[string]any {
	f.t.Helper()
	status, decoded := f.call(token, method, path, body)
	if status != http.StatusOK {
		f.t.Fatalf("%s %s: status %d, body %v", method, path, status, decoded)
	}
	return decoded
}

// conversation starts a new conversation of the user and returns its id.
func (f *routeFixture) conversation(token string) string {
	f.t.Helper()
	created := f.ok(token, http.MethodPost, f.path("/conversations"), "")
	return created["conversation"].(map[string]any)["id"].(string)
}

// run posts one AG-UI run and returns its events.
func (f *routeFixture) run(token string, input map[string]any) []Event {
	f.t.Helper()
	encoded, _ := json.Marshal(input)
	response := f.raw(token, http.MethodPost, f.path("/run"), string(encoded))
	if response.Code != http.StatusOK {
		f.t.Fatalf("run: status %d, body %s", response.Code, response.Body)
	}
	events := []Event{}
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			var event Event
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				f.t.Fatalf("event %q: %v", data, err)
			}
			events = append(events, event)
		}
	}
	return events
}

func (f *routeFixture) ask(token, threadID, text string) []Event {
	return f.run(token, map[string]any{"threadId": threadID, "runId": "run-" + id.New().String(),
		"messages": []any{map[string]any{"id": "m1", "role": "user", "content": text}},
		"context":  []any{map[string]any{"description": "page", "value": "/tasks"}}})
}

func (f *routeFixture) resume(token, threadID, interruptID string, approved bool) []Event {
	return f.run(token, map[string]any{"threadId": threadID, "runId": "run-" + id.New().String(), "messages": []any{},
		"resume": []any{map[string]any{"interruptId": interruptID, "status": "resolved",
			"payload": map[string]any{"approved": approved}}}})
}

func text(events []Event) string {
	var out strings.Builder
	for _, event := range events {
		if event["type"] == "TEXT_MESSAGE_CONTENT" {
			out.WriteString(event["delta"].(string))
		}
	}
	return out.String()
}

func interruptOf(t *testing.T, events []Event) string {
	t.Helper()
	last := events[len(events)-1]
	outcome, _ := last["outcome"].(map[string]any)
	if last["type"] != "RUN_FINISHED" || outcome == nil {
		t.Fatalf("no interrupt in %v", last)
	}
	return outcome["interrupts"].([]any)[0].(map[string]any)["id"].(string)
}

func (f *routeFixture) saveKey() {
	f.t.Helper()
	f.ok(f.owner, http.MethodPut, f.path("/settings"), `{"model":"claude-sonnet-5-5","api_key":"`+fakeKey+`"}`)
}

func (f *routeFixture) count(query string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.database.Pool().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestRoutesRefuseStrangersAndGuests(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		if status, _ := f.call("", http.MethodGet, f.path("/conversation"), ""); status != http.StatusUnauthorized {
			t.Fatalf("no session: %d", status)
		}
		for _, token := range []string{f.guest, f.stranger} {
			for _, route := range [][2]string{{"GET", "/conversation"}, {"POST", "/conversations"}, {"GET", "/settings"}} {
				if status, _ := f.call(token, route[0], f.path(route[1]), ""); status != http.StatusNotFound {
					t.Fatalf("%s %s: %d", route[0], route[1], status)
				}
			}
		}
		current := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")
		if current["setup"] != "no_key" || current["can_manage"] != false || current["conversation"] != nil {
			t.Fatalf("current %v", current)
		}
	})
}

func TestOnlyAdminsSaveTheKeyAndItIsStoredSealed(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		if status, _ := f.call(f.member, http.MethodPut, f.path("/settings"), `{"model":"claude-sonnet-5-5"}`); status != http.StatusForbidden {
			t.Fatalf("member saving: %d", status)
		}
		if status, body := f.call(f.owner, http.MethodPut, f.path("/settings"), `{"model":"claude-sonnet-5-5","api_key":"not-a-key"}`); status != http.StatusUnprocessableEntity {
			t.Fatalf("invalid key: %d %v", status, body)
		}
		if status, _ := f.call(f.owner, http.MethodPut, f.path("/settings"), `{"model":"gpt-9"}`); status != http.StatusUnprocessableEntity {
			t.Fatalf("unknown model: %d", status)
		}
		f.saveKey()
		view := f.ok(f.owner, http.MethodGet, f.path("/settings"), "")
		key := view["key"].(map[string]any)
		if key["set"] != true || key["last4"] != fakeKey[len(fakeKey)-4:] || key["source"] != "workspace" {
			t.Fatalf("key %v", key)
		}
		if strings.Contains(fmt.Sprint(view), fakeKey) {
			t.Fatal("the key never comes back")
		}
		var sealed []byte
		if err := f.database.Pool().QueryRowContext(context.Background(),
			"SELECT api_key_sealed FROM workspace_ai_settings WHERE workspace_id = $1", f.workspaceID).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		if len(sealed) == 0 || strings.Contains(string(sealed), fakeKey) {
			t.Fatal("the key is stored sealed")
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE workspace_id = $1 AND action = 'workspace.ai_settings_updated'",
			f.workspaceID); n != 1 {
			t.Fatalf("audit rows %d", n)
		}
		// keeping the key while the cap changes
		f.ok(f.owner, http.MethodPut, f.path("/settings"), `{"model":"claude-haiku-5-5","daily_token_cap":5000}`)
		current := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")
		if current["setup"] != "ready" || current["model"] != "claude-haiku-5-5" {
			t.Fatalf("current %v", current)
		}
		removed := f.ok(f.owner, http.MethodDelete, f.path("/settings/key"), "")
		if removed["key"].(map[string]any)["set"] != false {
			t.Fatalf("removed %v", removed)
		}
	})
}

func TestServerKeyCapsTheDailyLimit(t *testing.T) {
	eachBackend(t, Options{ServerKey: "sk-ant-test-server-key-000", ServerKeyMax: 10_000}, func(t *testing.T, f *routeFixture) {
		view := f.ok(f.owner, http.MethodGet, f.path("/settings"), "")
		if view["key"].(map[string]any)["source"] != "server" || view["daily_token_cap"] != float64(10_000) {
			t.Fatalf("view %v", view)
		}
		if status, _ := f.call(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","daily_token_cap":20000}`); status != http.StatusUnprocessableEntity {
			t.Fatalf("above the server maximum: %d", status)
		}
		// with the workspace's own key, the limit may go higher
		f.ok(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","api_key":"`+fakeKey+`","daily_token_cap":20000}`)
	})
}

func TestConversationBelongsToItsUserAndHasOneRunAtATime(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		mine := f.conversation(f.member)
		current := f.ok(f.owner, http.MethodGet, f.path("/conversation"), "")
		if current["conversation"] != nil {
			t.Fatal("another member's conversation is not shown")
		}
		if status, _ := f.call(f.owner, http.MethodPost, f.path("/conversations/"+mine+"/stop"), ""); status != http.StatusNotFound {
			t.Fatalf("stopping another member's run: %d", status)
		}
		events := f.ask(f.owner, mine, "hi")
		if events[len(events)-1]["code"] != "conversation_gone" {
			t.Fatalf("running another member's conversation: %v", events)
		}
		if status, _ := f.call(f.member, http.MethodPost, f.path("/conversations/"+mine+"/stop"), ""); status != http.StatusNoContent {
			t.Fatalf("stop: %d", status)
		}

		conversationID, _ := id.Parse(mine)
		store := f.service.store
		found, err := store.Get(context.Background(), conversationID, f.workspaceID, f.memberID, timestamp.Now())
		if err != nil || found == nil {
			t.Fatal(err)
		}
		until := timestamp.Now().Int64() + 60_000
		if ok, err := store.Lease(context.Background(), found, "run-a", until, timestamp.Now()); !ok || err != nil {
			t.Fatalf("first lease: %v %v", ok, err)
		}
		if ok, _ := store.Lease(context.Background(), found, "run-b", until, timestamp.Now()); ok {
			t.Fatal("one run at a time")
		}
		if status, _ := f.call(f.member, http.MethodPost, f.path("/conversations"), ""); status != http.StatusConflict {
			t.Fatalf("a new chat while a run works: %d", status)
		}

		// Stop reaches a run on another server through the conversation row
		if stop, err := store.StopRequested(context.Background(), conversationID, "run-a"); err != nil || stop {
			t.Fatalf("no stop asked yet: %v %v", stop, err)
		}
		if status, _ := f.call(f.member, http.MethodPost, f.path("/conversations/"+mine+"/stop"), ""); status != http.StatusNoContent {
			t.Fatalf("stop: %d", status)
		}
		if stop, err := store.StopRequested(context.Background(), conversationID, "run-a"); err != nil || !stop {
			t.Fatalf("the running run is asked to stop: %v %v", stop, err)
		}
		// a checkpoint renews the lease
		renewed := timestamp.Now().Int64() + 600_000
		if saved, err := store.Save(context.Background(), found, &found.State, "run-a", false, renewed, timestamp.Now()); !saved || err != nil {
			t.Fatalf("checkpoint: %v %v", saved, err)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id = $1 AND run_until = $2", mine, renewed); n != 1 {
			t.Fatal("the lease is renewed")
		}
		// the next run's lease clears the stop
		if saved, err := store.Save(context.Background(), found, &found.State, "run-a", true, 0, timestamp.Now()); !saved || err != nil {
			t.Fatalf("release: %v %v", saved, err)
		}
		if ok, err := store.Lease(context.Background(), found, "run-c", until, timestamp.Now()); !ok || err != nil {
			t.Fatalf("next lease: %v %v", ok, err)
		}
		if stop, _ := store.StopRequested(context.Background(), conversationID, "run-c"); stop {
			t.Fatal("a stop of an earlier run does not stop the next one")
		}
	})
}

func TestRunWritesThroughMCPAsTheMemberViaTheAssistant(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		// a project, created through the same tools as the member
		tools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
			return f.service.principal(ctx, f.workspaceID, id.New(), f.memberID)
		}}
		project, err := tools.Call(context.Background(), "create_project", json.RawMessage(`{"name":"Launch","key":"LCH"}`))
		if err != nil {
			t.Fatal(err)
		}
		projectID := objectOf(project)["id"].(string)
		statuses, err := tools.Call(context.Background(), "list_task_statuses",
			json.RawMessage(`{"project_id":"`+projectID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		statusID := objectOf(statuses)["items"].([]any)[0].(map[string]any)["id"].(string)

		thread := f.conversation(f.member)
		f.provider.steps = []step{
			use(call("toolu_1", "create_task", `{"project_id":"`+projectID+`","status_id":"`+statusID+`","title":"Ship it"}`)),
			say("Created the task."),
		}
		events := f.ask(f.member, thread, "add a task Ship it")
		interruptID := interruptOf(t, events)
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title = 'Ship it'"); n != 0 {
			t.Fatal("nothing is written before the approval")
		}
		// a reload shows the same approval card
		current := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")
		if !strings.Contains(fmt.Sprint(current), interruptID) {
			t.Fatalf("reload lost the approval: %v", current)
		}

		events = f.resume(f.member, thread, interruptID, true)
		if !strings.Contains(text(events), "Created the task.") {
			t.Fatalf("events %v", events)
		}
		if n := f.count("SELECT COUNT(*) FROM tasks WHERE title = 'Ship it'"); n != 1 {
			t.Fatalf("tasks %d, events %v", n, events)
		}
		var actor id.ID
		var metadata string
		if err := f.database.Pool().QueryRowContext(context.Background(),
			"SELECT actor_id, metadata_json FROM audit_events WHERE workspace_id = $1 AND action = 'task.created'",
			f.workspaceID).Scan(&actor, &metadata); err != nil {
			t.Fatal(err)
		}
		if actor != f.memberID || !strings.Contains(metadata, `"via":"assistant"`) || strings.Contains(metadata, "api_token_id") {
			t.Fatalf("task.created by %s with %s", actor, metadata)
		}
		if n := f.count("SELECT COUNT(*) FROM audit_events WHERE workspace_id = $1 AND action = 'assistant.change' "+
			"AND actor_id = $2", f.workspaceID, f.memberID); n != 1 {
			t.Fatalf("assistant.change rows %d", n)
		}
		// two model requests, each reserved and then settled
		if n := f.count("SELECT COUNT(*) FROM assistant_usage WHERE workspace_id = $1 AND user_id = $2 "+
			"AND input_tokens = 100 AND output_tokens = 10", f.workspaceID, f.memberID); n != 2 {
			t.Fatalf("settled usage rows %d", n)
		}
		usage := f.ok(f.owner, http.MethodGet, f.path("/settings"), "")["usage"].(map[string]any)["today"].(map[string]any)
		if usage["total"].(map[string]any)["requests"] != float64(2) {
			t.Fatalf("usage %v", usage)
		}
		// the model saw the tool result as untrusted data
		last := f.provider.last().Messages
		result := last[len(last)-1].Content[0]
		if result.Type != BlockToolResult || !strings.Contains(result.Content, "<untrusted-data-") ||
			!strings.Contains(result.Content, "Ship it") {
			t.Fatalf("result %+v", result)
		}
	})
}

// spend stores a settled model request of the member that used tokens today.
func (f *routeFixture) spend(tokens int64) {
	f.t.Helper()
	if _, err := f.database.Pool().ExecContext(context.Background(), "INSERT INTO assistant_usage (id, workspace_id, "+
		"user_id, provider, model, input_tokens, created_at) VALUES ($1, $2, $3, 'anthropic', 'claude-sonnet-5-5', $4, $5)",
		id.New(), f.workspaceID, f.memberID, tokens, timestamp.Now()); err != nil {
		f.t.Fatal(err)
	}
}

func TestDailyCapStopsRunsBeforeARequest(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.ok(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","api_key":"`+fakeKey+`","daily_token_cap":1000000}`)
		thread := f.conversation(f.member)
		f.provider.steps = []step{say("Hello"), say("never")}
		f.ask(f.member, thread, "hi")
		if f.provider.count() != 1 {
			t.Fatalf("requests %d", f.provider.count())
		}
		// under the limit, but the next request's estimate (its input and whole output budget) does not fit
		f.spend(990_000)
		events := f.ask(f.member, thread, "again")
		if !strings.Contains(text(events), "tokens for today") || f.provider.count() != 1 {
			t.Fatalf("requests %d, said %q", f.provider.count(), text(events))
		}
		// at the limit: refused before anything is reserved
		f.spend(10_000)
		reservations := f.count("SELECT COUNT(*) FROM assistant_usage WHERE workspace_id = $1", f.workspaceID)
		events = f.ask(f.member, thread, "and again")
		if !strings.Contains(text(events), "tokens for today") || f.provider.count() != 1 ||
			f.count("SELECT COUNT(*) FROM assistant_usage WHERE workspace_id = $1", f.workspaceID) != reservations {
			t.Fatalf("requests %d, said %q", f.provider.count(), text(events))
		}
	})
}

func TestConcurrentReservationsStayWithinTheDailyLimit(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		settings := f.service.settings
		conversationID := id.New()
		var wg sync.WaitGroup
		var mu sync.Mutex
		taken, failed := 0, 0
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, fits, err := settings.ReserveUsage(context.Background(), f.workspaceID, f.memberID, conversationID,
					"claude-sonnet-5-5", Usage{InputTokens: 200, OutputTokens: 100}, 1000, timestamp.Now())
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					failed++
				case fits:
					taken++
				}
			}()
		}
		wg.Wait()
		if failed != 0 || taken != 3 {
			t.Fatalf("taken %d, failed %d", taken, failed)
		}
		if used, _ := settings.TokensToday(context.Background(), f.workspaceID, timestamp.Now()); used != 900 {
			t.Fatalf("used %d", used)
		}
	})
}

func TestRunWithoutAKeyExplainsTheSetup(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		thread := f.conversation(f.member)
		events := f.ask(f.member, thread, "hi")
		if !strings.Contains(text(events), "needs an Anthropic API key") || f.provider.count() != 0 {
			t.Fatalf("events %v", events)
		}
	})
}

func TestKeyTestListsModelsForAGoodKeyOnly(t *testing.T) {
	fake := &fakeAnthropic{}
	anthropic := fake.serve(t)
	options := Options{NewProvider: func(key string) Provider {
		return NewAnthropic(anthropic.client, anthropic.baseURL, key)
	}}
	eachBackend(t, options, func(t *testing.T, f *routeFixture) {
		good := f.ok(f.owner, http.MethodPost, f.path("/settings/test"), `{"api_key":"`+fakeKey+`"}`)
		if good["ok"] != true || fmt.Sprint(good["available"]) != "[claude-sonnet-5-5 claude-haiku-5-5]" {
			t.Fatalf("good %v", good)
		}
		bad := f.ok(f.owner, http.MethodPost, f.path("/settings/test"), `{"api_key":"sk-ant-test-wrong-key-0000"}`)
		if bad["ok"] != false || !strings.Contains(bad["error"].(string), "refused") {
			t.Fatalf("bad %v", bad)
		}
		none := f.ok(f.owner, http.MethodPost, f.path("/settings/test"), "")
		if none["ok"] != false {
			t.Fatalf("none %v", none)
		}
		if status, _ := f.call(f.member, http.MethodPost, f.path("/settings/test"), ""); status != http.StatusForbidden {
			t.Fatalf("member testing: %d", status)
		}
	})
}

func TestARemovedMemberCanRunNoMoreTools(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		tools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
			return f.service.principal(ctx, f.workspaceID, id.New(), f.memberID)
		}}
		if _, err := tools.Call(context.Background(), "list_projects", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.database.Pool().ExecContext(context.Background(),
			"DELETE FROM memberships WHERE workspace_id = $1 AND user_id = $2", f.workspaceID, f.memberID); err != nil {
			t.Fatal(err)
		}
		_, err := tools.Call(context.Background(), "list_projects", json.RawMessage(`{}`))
		if err == nil || !strings.Contains(err.Error(), "no longer a member") {
			t.Fatalf("err %v", err)
		}
	})
}

func TestPurgeDeletesExpiredConversationsAndThoseOfRemovedMembers(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		ctx := context.Background()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := f.database.Pool().ExecContext(ctx, query, args...); err != nil {
				t.Fatal(err)
			}
		}
		thirdID := testdb.User(t, f.database, "third@example.com")
		testdb.Member(t, f.database, f.workspaceID, thirdID, "member")
		// (a new conversation drops the workspace's expired ones itself: all are made before any expires)
		live := f.conversation(f.member)
		expired := f.conversation(f.owner)
		leasedID, _ := id.Parse(f.conversation(testdb.Session(t, f.database, thirdID)))
		past := timestamp.Now().Int64() - 1
		exec("UPDATE assistant_conversations SET expires_at = $1 WHERE id = $2", past, expired)
		// expired, but a run holds it: kept until the run ends
		exec("UPDATE assistant_conversations SET expires_at = $1, run_id = 'run', run_until = $2 WHERE id = $3", past,
			timestamp.Now().Int64()+60_000, leasedID)

		deleted, err := f.service.PurgeConversations(ctx)
		if err != nil || deleted != 1 {
			t.Fatalf("deleted %d, %v", deleted, err)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id = $1", expired); n != 0 {
			t.Fatal("the expired conversation is gone")
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id IN ($1, $2)", live, leasedID); n != 2 {
			t.Fatalf("kept %d", n)
		}

		// a member who leaves the workspace: their live conversation goes too
		exec("DELETE FROM memberships WHERE workspace_id = $1 AND user_id = $2", f.workspaceID, f.memberID)
		if deleted, err := f.service.PurgeConversations(ctx); err != nil || deleted != 1 {
			t.Fatalf("deleted %d, %v", deleted, err)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_conversations WHERE id = $1", live); n != 0 {
			t.Fatal("a removed member's conversation is gone")
		}

		// token usage older than 31 days goes; the last 30 days stay for Settings → AI
		day := int64(24 * 60 * 60 * 1000)
		old, recent := id.New(), id.New()
		for _, row := range []struct {
			usage id.ID
			at    int64
		}{{old, timestamp.Now().Int64() - 32*day}, {recent, timestamp.Now().Int64() - 29*day}} {
			exec("INSERT INTO assistant_usage (id, workspace_id, user_id, provider, model, created_at) VALUES "+
				"($1, $2, $3, 'anthropic', 'm', $4)", row.usage, f.workspaceID, f.ownerID, row.at)
		}
		if _, err := f.service.PurgeConversations(ctx); err != nil {
			t.Fatal(err)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_usage WHERE id IN ($1, $2)", old, recent); n != 1 {
			t.Fatalf("usage rows left %d", n)
		}
		if n := f.count("SELECT COUNT(*) FROM assistant_usage WHERE id = $1", recent); n != 1 {
			t.Fatal("recent usage is kept")
		}
	})
}

// targetsOf is the targets of the run's approval card, as "Label: value" lines.
func targetsOf(t *testing.T, events []Event) []string {
	t.Helper()
	outcome, _ := events[len(events)-1]["outcome"].(map[string]any)
	if outcome == nil {
		t.Fatalf("no interrupt in %v", events[len(events)-1])
	}
	interrupt := outcome["interrupts"].([]any)[0].(map[string]any)
	lines := []string{}
	for _, target := range interrupt["metadata"].(map[string]any)["targets"].([]any) {
		entry := target.(map[string]any)
		lines = append(lines, entry["label"].(string)+": "+entry["value"].(string))
	}
	return lines
}

func TestApprovalCardsNameWhatAChangeActsOn(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		tools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
			return f.service.principal(ctx, f.workspaceID, id.New(), f.memberID)
		}}
		project, err := tools.Call(context.Background(), "create_project", json.RawMessage(`{"name":"Launch","key":"LCH"}`))
		if err != nil {
			t.Fatal(err)
		}
		projectID := objectOf(project)["id"].(string)
		statuses, _ := tools.Call(context.Background(), "list_task_statuses", json.RawMessage(`{"project_id":"`+projectID+`"}`))
		statusID := objectOf(statuses)["items"].([]any)[0].(map[string]any)["id"].(string)
		task, err := tools.Call(context.Background(), "create_task",
			json.RawMessage(`{"project_id":"`+projectID+`","status_id":"`+statusID+`","title":"Ship it"}`))
		if err != nil {
			t.Fatal(err)
		}
		taskID := objectOf(task)["id"].(string)

		thread := f.conversation(f.member)
		// granting access: the card names the member (with their email) and the project
		f.provider.steps = []step{use(call("toolu_1", "add_project_member",
			`{"project_id":"`+projectID+`","user_id":"`+f.ownerID.String()+`"}`)), say("ok")}
		events := f.ask(f.member, thread, "add the owner")
		got := strings.Join(targetsOf(t, events), "\n")
		if got != "Member: owner@example.com\nProject: “Launch”" {
			t.Fatalf("targets %q", got)
		}
		f.resume(f.member, thread, interruptOf(t, events), false)

		// an id-only change of a task: the card names the task by key and title
		f.provider.steps = []step{use(call("toolu_2", "update_task",
			`{"task_id":"`+taskID+`","expected_version":1,"priority":"high"}`)), say("ok")}
		events = f.ask(f.member, thread, "raise it")
		if got := strings.Join(targetsOf(t, events), "\n"); got != "Task: LCH-1 “Ship it”" {
			t.Fatalf("targets %q", got)
		}
		if message := events[len(events)-1]["outcome"].(map[string]any)["interrupts"].([]any)[0].(map[string]any)["message"]; message != "update task LCH-1 “Ship it”?" {
			t.Fatalf("message %q", message)
		}
		f.resume(f.member, thread, interruptOf(t, events), false)

		// someone outside the workspace, and a task that does not exist, are said to be so
		stranger := testdb.User(t, f.database, "outsider@example.com")
		f.provider.steps = []step{use(call("toolu_3", "add_project_member",
			`{"project_id":"`+projectID+`","user_id":"`+stranger.String()+`"}`)), say("ok")}
		events = f.ask(f.member, thread, "add them")
		if got := targetsOf(t, events)[0]; got != "Member: Not a member of this workspace: "+stranger.String() {
			t.Fatalf("targets %q", got)
		}
		f.resume(f.member, thread, interruptOf(t, events), false)
		missing := id.New().String()
		f.provider.steps = []step{use(call("toolu_4", "update_task",
			`{"task_id":"`+missing+`","expected_version":1,"priority":"high"}`)), say("ok")}
		events = f.ask(f.member, thread, "raise that one")
		if got := targetsOf(t, events)[0]; got != "Task: Not found or not visible to you: "+missing {
			t.Fatalf("targets %q", got)
		}
		f.resume(f.member, thread, interruptOf(t, events), false)

		// a doc comment is found in its doc's threads
		doc, err := tools.Call(context.Background(), "create_doc", json.RawMessage(`{"title":"Plan","markdown":"Some text"}`))
		if err != nil {
			t.Fatal(err)
		}
		pageID := objectOf(doc)["id"].(string)
		comment, err := tools.Call(context.Background(), "create_doc_comment",
			json.RawMessage(`{"page_id":"`+pageID+`","body":"Looks good","quote":"Some"}`))
		if err != nil {
			t.Fatal(err)
		}
		commentID, threadID := objectOf(comment)["id"].(string), objectOf(comment)["thread_id"].(string)
		f.provider.steps = []step{use(call("toolu_5", "update_doc_comment",
			`{"page_id":"`+pageID+`","thread_id":"`+threadID+`","comment_id":"`+commentID+`","body":"Fine"}`)), say("ok")}
		events = f.ask(f.member, thread, "edit my comment")
		got = strings.Join(targetsOf(t, events), "\n")
		if !strings.Contains(got, "“Looks good”") || !strings.Contains(got, "Doc: “Plan”") || strings.Contains(got, "Not found") {
			t.Fatalf("targets %q", got)
		}
	})
}

func TestThroughAGatewayKeysRequestsAndSettingsUseIt(t *testing.T) {
	fake := &fakeAnthropic{}
	anthropic := fake.serve(t)
	gateway := &Gateway{Headers: []config.GatewayHeader{{Name: "x-magic-feature", Value: "ai-agent-chat"}},
		UserHeader: "x-magic-user", UserKey: GatewayUserKey(testAppKey)}
	eachBackend(t, Options{BaseURL: anthropic.baseURL, Gateway: gateway}, func(t *testing.T, f *routeFixture) {
		// the real client, against the fake gateway
		f.service.options.NewProvider = nil
		f.service.client = anthropic.client
		fake.mu.Lock()
		fake.answers = []answer{{200, textStream("Hi")}}
		fake.bodies, fake.headers, fake.modelHeaders = nil, nil, nil
		fake.mu.Unlock()

		if view := f.ok(f.owner, http.MethodGet, f.path("/settings"), ""); view["gateway"] != true {
			t.Fatalf("view %v", view)
		}
		// a gateway's key (a LiteLLM virtual key) is not an Anthropic key, and is accepted here
		saved := f.ok(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","api_key":"sk-litellm-0123456789abcdef"}`)
		if key := saved["key"].(map[string]any); key["last4"] != "cdef" || key["source"] != "workspace" {
			t.Fatalf("saved %v", saved)
		}
		status, refused := f.call(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","api_key":"pk-litellm-0123456789abcdef"}`)
		if status != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(refused), "gateway key") {
			t.Fatalf("refused %d %v", status, refused)
		}

		tested := f.ok(f.owner, http.MethodPost, f.path("/settings/test"), `{"api_key":"`+fakeKey+`"}`)
		if tested["ok"] != true {
			t.Fatalf("tested %v", tested)
		}
		fake.mu.Lock()
		modelHeaders := fake.modelHeaders[0]
		fake.mu.Unlock()
		if modelHeaders.Get("x-magic-feature") != "ai-agent-chat" || modelHeaders.Get("x-magic-user") != UserHash(gateway.UserKey, f.ownerID) {
			t.Fatalf("model list headers %v", modelHeaders)
		}

		events := f.ask(f.member, f.conversation(f.member), "hi")
		if text(events) != "Hi" {
			t.Fatalf("events %v", events)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		headers, body := fake.headers[0], fake.bodies[0]
		if headers.Get("x-api-key") != "sk-litellm-0123456789abcdef" || headers.Get("x-magic-user") != UserHash(gateway.UserKey, f.memberID) ||
			headers.Get("x-magic-feature") != "ai-agent-chat" {
			t.Fatalf("headers %v", headers)
		}
		if _, set := body["fallbacks"]; set || headers.Get("anthropic-beta") != "" {
			t.Fatalf("fallbacks through a gateway: %v", body)
		}
	})
}

func TestWithoutAGatewayOnlyAnthropicKeysAreAccepted(t *testing.T) {
	if !validKey("sk-ant-api03-abcdefghijklmnop", false) || validKey("sk-litellm-abcdefghijklmnop", false) ||
		!validKey("sk-litellm-abcdefghijklmnop", true) || validKey("sk-short", true) ||
		validKey("sk-with space-abcdefghijk", true) {
		t.Fatal("key rules")
	}
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		if view := f.ok(f.owner, http.MethodGet, f.path("/settings"), ""); view["gateway"] != false {
			t.Fatalf("view %v", view)
		}
		status, refused := f.call(f.owner, http.MethodPut, f.path("/settings"),
			`{"model":"claude-sonnet-5-5","api_key":"sk-litellm-0123456789abcdef"}`)
		if status != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(refused), "Anthropic API key") {
			t.Fatalf("refused %d %v", status, refused)
		}
	})
}

func TestOptionsFromConfigPrefersTheGateway(t *testing.T) {
	t.Setenv(DevBaseURLEnv, "http://127.0.0.1:18960")
	direct := OptionsFromConfig(nil, config.AIConfig{}, true)
	if direct.BaseURL != "http://127.0.0.1:18960" || direct.Gateway != nil {
		t.Fatalf("%+v", direct)
	}
	if production := OptionsFromConfig(nil, config.AIConfig{}, false); production.BaseURL != DefaultBaseURL {
		t.Fatal(production.BaseURL)
	}
	through := OptionsFromConfig(testAppKey, config.AIConfig{BaseURL: "https://ai.example.com", GatewayUserHeader: "x-u",
		GatewayHeaders: []config.GatewayHeader{{Name: "x-a", Value: "1"}}}, true)
	if through.BaseURL != "https://ai.example.com" || through.Gateway == nil || through.Gateway.UserHeader != "x-u" ||
		len(through.Gateway.Headers) != 1 || len(through.Gateway.UserKey) != 32 {
		t.Fatalf("%+v", through)
	}
}
