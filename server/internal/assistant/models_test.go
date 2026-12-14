package assistant

// The models of a chat on SQLite and Postgres: an admin chooses which offered models members may pick, a member picks
// one of them for their open chat, and every run checks the pick again.

import (
	"database/sql"
	"net/http"
	"reflect"
	"testing"
)

const (
	sonnet = "claude-sonnet-5-5"
	opus   = "claude-opus-5-5"
	haiku  = "claude-haiku-5-5"
)

// anyList is a JSON array as decoded into any.
func anyList(values ...any) []any { return values }

func (f *routeFixture) lastModel() string {
	f.t.Helper()
	f.provider.mu.Lock()
	defer f.provider.mu.Unlock()
	if len(f.provider.requests) == 0 {
		f.t.Fatal("no model request")
	}
	return f.provider.requests[len(f.provider.requests)-1].Model
}

func (f *routeFixture) storedModel(conversationID string) sql.NullString {
	f.t.Helper()
	var model sql.NullString
	if err := f.database.Pool().QueryRow("SELECT model FROM assistant_conversations WHERE id = $1",
		conversationID).Scan(&model); err != nil {
		f.t.Fatal(err)
	}
	return model
}

func (f *routeFixture) allow(models string) map[string]any {
	f.t.Helper()
	return f.ok(f.owner, http.MethodPut, f.path("/settings"), `{"model":"`+sonnet+`","allowed_models":`+models+`}`)
}

func TestChatModelsAndRunModelKeepOfferedModelsOnly(t *testing.T) {
	if got := ChatModels(nil); !reflect.DeepEqual(got, []string{DefaultModel}) {
		t.Fatalf("no settings: %v", got)
	}
	settings := &AISettings{Model: haiku, AllowedModels: []string{opus, haiku}}
	if got := ChatModels(settings); !reflect.DeepEqual(got, []string{haiku, opus}) {
		t.Fatalf("the workspace's model first, then the others in the offered order: %v", got)
	}
	for _, test := range []struct {
		picked         *string
		model, dropped string
	}{
		{nil, haiku, ""},
		{ptr(opus), opus, ""},
		{ptr(sonnet), haiku, sonnet},
		{ptr("gpt-5"), haiku, "gpt-5"},
	} {
		if model, dropped := RunModel(settings, test.picked); model != test.model || dropped != test.dropped {
			t.Fatalf("RunModel(%v) = %q, %q", test.picked, model, dropped)
		}
	}
	for raw, want := range map[string][]string{
		`not json`: {},
		`["gpt-5","claude-haiku-5-5","claude-opus-5-5","claude-haiku-5-5"]`: {opus, haiku},
		`{"model":"claude-opus-5-5"}`:                                       {},
	} {
		if got := parseAllowed(sql.NullString{String: raw, Valid: true}); !reflect.DeepEqual(got, want) {
			t.Fatalf("parseAllowed(%s) = %v", raw, got)
		}
	}
}

func ptr(value string) *string { return &value }

func TestAdminsChooseTheModelsMembersMayPickPerChat(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		if got := f.ok(f.owner, http.MethodGet, f.path("/settings"), "")["allowed_models"]; !reflect.DeepEqual(got,
			anyList(sonnet)) {
			t.Fatalf("by default only the workspace's model: %v", got)
		}
		// the workspace's own model is always allowed and not stored twice
		if got := f.allow(`["` + opus + `","` + sonnet + `"]`)["allowed_models"]; !reflect.DeepEqual(got,
			anyList(sonnet, opus)) {
			t.Fatalf("allowed %v", got)
		}
		if stored := f.count("SELECT COUNT(*) FROM workspace_ai_settings WHERE allowed_models = $1",
			`["`+opus+`"]`); stored != 1 {
			t.Fatal("the stored list holds the other models only")
		}
		// a save without the field keeps the list; members see it with the open chat
		f.ok(f.owner, http.MethodPut, f.path("/settings"), `{"model":"`+sonnet+`"}`)
		if got := f.ok(f.member, http.MethodGet, f.path("/conversation"), "")["models"]; !reflect.DeepEqual(got,
			anyList(sonnet, opus)) {
			t.Fatalf("a member's models %v", got)
		}
		for _, body := range []string{
			`["gpt-5"]`,
			`["claude-opus-5-5","claude-opus-5-5","claude-haiku-5-5","claude-sonnet-5-5"]`,
		} {
			status, problem := f.call(f.owner, http.MethodPut, f.path("/settings"),
				`{"model":"`+sonnet+`","allowed_models":`+body+`}`)
			if status != http.StatusUnprocessableEntity || problem["code"] != "unknown_model" {
				t.Fatalf("%s: %d %v", body, status, problem)
			}
		}
		if status, _ := f.call(f.member, http.MethodPut, f.path("/settings"),
			`{"model":"`+sonnet+`","allowed_models":["`+haiku+`"]}`); status != http.StatusForbidden {
			t.Fatalf("a member saves the list: %d", status)
		}
		// an empty list leaves only the workspace's model
		if got := f.allow(`[]`)["allowed_models"]; !reflect.DeepEqual(got, anyList(sonnet)) {
			t.Fatalf("cleared %v", got)
		}
		if f.count("SELECT COUNT(*) FROM workspace_ai_settings WHERE allowed_models IS NULL") != 1 {
			t.Fatal("an empty list is stored as none")
		}
		if f.count("SELECT COUNT(*) FROM audit_events WHERE action = 'workspace.ai_settings_updated' AND "+
			"workspace_id = $1", f.workspaceID) < 3 {
			t.Fatal("each save is audited")
		}
	})
}

func TestAChatPicksAnAllowedModelAndEachRunChecksItAgain(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		f.saveKey()
		chat := f.conversation(f.member)
		pick := func(token, conversation, model string) (int, map[string]any) {
			return f.call(token, http.MethodPut, f.path("/conversations/"+conversation+"/model"), `{"model":"`+model+`"}`)
		}
		if status, problem := pick(f.member, chat, opus); status != http.StatusUnprocessableEntity ||
			problem["code"] != "model_not_allowed" {
			t.Fatalf("a model the workspace does not allow: %d %v", status, problem)
		}
		f.allow(`["` + opus + `","` + haiku + `"]`)
		// the three model names the gateway serves each reach the provider as they are
		for _, model := range []string{opus, haiku, sonnet} {
			status, picked := pick(f.member, chat, model)
			if status != http.StatusOK || picked["model"] != model ||
				!reflect.DeepEqual(picked["models"], anyList(sonnet, opus, haiku)) {
				t.Fatalf("pick %s: %d %v", model, status, picked)
			}
			f.provider.steps = []step{say("Hi.")}
			f.ask(f.member, chat, "hello")
			if got := f.lastModel(); got != model {
				t.Fatalf("the run used %s, not %s", got, model)
			}
		}
		// the workspace's own model is stored as no pick, so the chat follows a change of that model
		if stored := f.storedModel(chat); stored.Valid {
			t.Fatalf("stored %v", stored)
		}
		if status, problem := pick(f.member, chat, "claude-3-opus"); status != http.StatusUnprocessableEntity ||
			problem["code"] != "model_not_allowed" {
			t.Fatalf("a model name Orbit does not offer: %d %v", status, problem)
		}
		// only the member's own open chat
		if status, _ := pick(f.owner, chat, opus); status != http.StatusNotFound {
			t.Fatalf("the owner picks for the member's chat: %d", status)
		}
		if status, _ := pick(f.stranger, chat, opus); status != http.StatusNotFound &&
			status != http.StatusForbidden {
			t.Fatalf("a stranger: %d", status)
		}

		// an admin takes the chat's model off the list: the next run uses the workspace's model and says so once
		if status, _ := pick(f.member, chat, opus); status != http.StatusOK {
			t.Fatal("pick opus")
		}
		view := f.ok(f.member, http.MethodGet, f.path("/conversations/"+chat), "")["conversation"].(map[string]any)
		if view["model"] != opus {
			t.Fatalf("view %v", view["model"])
		}
		f.allow(`["` + haiku + `"]`)
		view = f.ok(f.member, http.MethodGet, f.path("/conversation"), "")["conversation"].(map[string]any)
		if view["model"] != sonnet {
			t.Fatalf("the view shows the model the next run uses: %v", view["model"])
		}
		f.provider.steps = []step{say("Hi.")}
		events := f.ask(f.member, chat, "again")
		if events[0]["type"] != "RUN_STARTED" || events[1]["type"] != "CUSTOM" ||
			events[1]["name"] != "orbit.model_fallback" ||
			!reflect.DeepEqual(events[1]["value"], map[string]any{"model": sonnet, "previous": opus}) {
			t.Fatalf("events %v", events[:2])
		}
		if got := f.lastModel(); got != sonnet {
			t.Fatalf("the run used %s", got)
		}
		if stored := f.storedModel(chat); stored.Valid {
			t.Fatalf("the pick is cleared: %v", stored)
		}
		f.provider.steps = []step{say("Hi.")}
		for _, event := range f.ask(f.member, chat, "once more") {
			if event["type"] == "CUSTOM" && event["name"] == "orbit.model_fallback" {
				t.Fatal("the member is told only once")
			}
		}

		// an earlier chat keeps its pick but cannot change it; continuing it checks the pick again
		if status, _ := pick(f.member, chat, haiku); status != http.StatusOK {
			t.Fatal("pick haiku")
		}
		f.conversation(f.member)
		if status, problem := pick(f.member, chat, sonnet); status != http.StatusNotFound ||
			problem["code"] != "conversation_gone" {
			t.Fatalf("an earlier chat: %d %v", status, problem)
		}
		continued := f.ok(f.member, http.MethodPost, f.path("/conversations/"+chat+"/continue"), "")
		if got := continued["conversation"].(map[string]any)["model"]; got != haiku {
			t.Fatalf("continued %v", got)
		}
		f.provider.steps = []step{say("Hi.")}
		f.ask(f.member, chat, "back")
		if got := f.lastModel(); got != haiku {
			t.Fatalf("the continued chat used %s", got)
		}
	})
}
