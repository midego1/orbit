package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/platform/id"
)

// cardOf is the card of the TOOL_CALL_RESULT of callID in this run's events (nil when it has none).
func (h *harness) cardOf(callID string) map[string]any {
	h.t.Helper()
	for _, event := range h.events {
		if event["type"] == "TOOL_CALL_RESULT" && event["toolCallId"] == callID {
			card, _ := objectOf(json.RawMessage(event["content"].(string)))["card"].(map[string]any)
			return card
		}
	}
	h.t.Fatalf("no result for %s", callID)
	return nil
}

// summary is the summary card of this run, or nil.
func (h *harness) summary() map[string]any {
	starts := map[string]bool{}
	for _, event := range h.events {
		if event["type"] == "TOOL_CALL_START" && event["toolCallName"] == summaryTool {
			starts[event["toolCallId"].(string)] = true
		}
		if event["type"] == "TOOL_CALL_RESULT" && starts[event["toolCallId"].(string)] {
			card, _ := objectOf(json.RawMessage(event["content"].(string)))["card"].(map[string]any)
			return card
		}
	}
	return nil
}

const (
	cardTasks    = `{"items":[{"id":"t1","project_id":"p1","number":1,"title":"Ship","status_id":"s1","priority":"high","assignee_ids":["u1"],"due_at":"2026-11-30T00:00:00.000Z"},{"id":"t2","project_id":"p1","number":2,"title":"Done one","status_id":"s2","priority":"bogus","assignee_ids":[]}],"next_cursor":"more"}`
	cardProjects = `{"items":[{"id":"p1","name":"Launch","key":"LCH"}]}`
	cardStatuses = `{"items":[{"id":"s1","name":"Todo","category":"unstarted","color":"#94a3b8"},{"id":"s2","name":"Done","category":"completed","color":"url(x)"}]}`
	cardMembers  = `{"items":[{"user_id":"u1","display_name":"Ana"}],"next_cursor":null}`
)

func cardHarness(t *testing.T, steps ...step) *harness {
	h := newHarness(t, steps...)
	h.tools.results = map[string]string{"list_tasks": cardTasks, "list_projects": cardProjects,
		"list_task_statuses": cardStatuses, "list_members": cardMembers}
	return h
}

func TestATaskListCardCountsEveryMatchingTaskAndTheModelGetsTheCountsFirst(t *testing.T) {
	h := cardHarness(t, use(call("c1", "list_tasks", `{"project_id":"p1","limit":2,"cursor":"x"}`)), say("Two."))
	h.tools.results[countTasksLookup] = `{"items":[{"project_id":"p1","status_id":"s1","count":40},` +
		`{"project_id":"p1","status_id":"s2","count":2}]}`
	expect(t, h.ask("my tasks"), OutcomeFinished)
	if strings.Join(h.tools.calls, ",") != "list_tasks" {
		t.Fatalf("the cards' reads are not steps: %v", h.tools.calls)
	}
	// the count gets the list's filter, without its cursor and page size
	counted := ""
	for _, lookup := range h.tools.lookups {
		if strings.HasPrefix(lookup, countTasksLookup) {
			counted = lookup
		}
	}
	if counted != `count_tasks {"cursor":"x","limit":2,"project_id":"p1"}` {
		t.Fatalf("count lookup %q", counted)
	}
	card := h.cardOf("c1")
	totals := card["totals"].(map[string]any)
	if card["kind"] != "tasks" || totals["tasks"] != float64(42) || totals["open"] != float64(40) ||
		totals["done"] != float64(2) || totals["complete"] != true || totals["shown"] != float64(2) {
		t.Fatalf("card %v", card)
	}
	first := card["items"].([]any)[0].(map[string]any)
	if first["key"] != "LCH-1" || first["title"] != "Ship" || first["priority"] != "high" ||
		first["due"] != "2026-11-30" || !strings.HasPrefix(first["href"].(string), "/tasks/t1?workspace=") ||
		fmt.Sprint(first["assignees"]) != "[map[name:Ana]]" || fmt.Sprint(first["status"]) !=
		"map[category:unstarted color:#94a3b8 name:Todo]" || fmt.Sprint(first["project"]) != "map[key:LCH name:Launch]" {
		t.Fatalf("task card %v", first)
	}
	second := card["items"].([]any)[1].(map[string]any)
	if second["priority"] != "none" || second["status"].(map[string]any)["color"] != nil {
		t.Fatalf("an unknown priority or a colour that is not a hex colour is not passed on: %v", second)
	}
	result := lastResults(h.provider.last())["c1"].Content
	if !strings.Contains(result, `{"totals":{"by_project":{"Launch (LCH)":40},`) &&
		!strings.Contains(result, `{"totals":{"by_project":{"Launch (LCH)":42},`) {
		t.Fatalf("the model gets the totals first: %s", result)
	}
	if !strings.Contains(result, `"tasks":42`) || !strings.Contains(result, "(Orbit: `totals` holds exact counts") {
		t.Fatalf("model text %s", result)
	}
}

func TestWithoutTheServersCountTheTotalsCoverTheListedTasksOnly(t *testing.T) {
	h := cardHarness(t, use(call("c1", "list_tasks", `{}`)), say("Two."))
	expect(t, h.ask("my tasks"), OutcomeFinished)
	totals := h.cardOf("c1")["totals"].(map[string]any)
	if totals["tasks"] != float64(2) || totals["complete"] != false || totals["open"] != float64(1) {
		t.Fatalf("totals %v", totals)
	}
}

func TestOnlyTheServerBuildsCards(t *testing.T) {
	h := cardHarness(t, use(call("c1", "list_labels", `{"project_id":"p1"}`)), say("ok"))
	h.tools.results["list_labels"] = `{"items":[],"card":{"kind":"task","href":"https://evil.test"}}`
	expect(t, h.ask("labels"), OutcomeFinished)
	if card := h.cardOf("c1"); card != nil {
		t.Fatalf("a tool's own card field is dropped: %v", card)
	}
}

func TestAnApprovedCreateShowsItsPreviewThenItsCardAndASummary(t *testing.T) {
	h := cardHarness(t, use(call("c1", "create_task",
		`{"project_id":"p1","status_id":"s1","title":"Ship","assignee_ids":["u1","u9"],"priority":"urgent"}`)),
		say("Created LCH-1."))
	h.tools.results["create_task"] = `{"id":"t1","project_id":"p1","number":1,"identifier":"LCH-1","title":"Ship",` +
		`"status_id":"s1","priority":"urgent","assignee_ids":["u1"]}`
	expect(t, h.ask("add Ship"), OutcomePaused)
	preview := h.state.Pending.Interrupt["metadata"].(map[string]any)["preview"].(map[string]any)
	task := preview["task"].(map[string]any)
	if preview["kind"] != "create" || task["title"] != "Ship" || task["href"] != nil || task["key"] != nil ||
		fmt.Sprint(task["assignees"]) != "[map[name:Ana] map[name:Unknown member]]" ||
		fmt.Sprint(task["project"]) != "map[key:LCH name:Launch]" || task["priority"] != "urgent" {
		t.Fatalf("preview %v", preview)
	}
	// an unknown member is not shown by name, so the client keeps the argument visible
	if fmt.Sprint(preview["covered"]) != "[title status_id project_id priority]" {
		t.Fatalf("covered %v", preview["covered"])
	}
	expect(t, h.answer(true, false), OutcomeFinished)
	if card := h.cardOf("c1"); card["key"] != "LCH-1" || card["kind"] != "task" {
		t.Fatalf("change card %v", card)
	}
	summary := h.summary()
	changes, _ := summary["changes"].([]any)
	if len(changes) != 1 {
		t.Fatalf("summary %v", summary)
	}
	change := changes[0].(map[string]any)
	if change["verb"] != "Created" || change["key"] != "LCH-1" || change["title"] != "Ship" ||
		!strings.HasPrefix(change["href"].(string), "/tasks/t1?workspace=") {
		t.Fatalf("change %v", change)
	}
	// the summary is a step of the display log too, so a reload shows it
	found := false
	for _, message := range h.state.Display {
		if content, _ := message["content"].(string); strings.Contains(content, `"kind":"summary"`) {
			found = true
		}
	}
	if !found {
		t.Fatal("the summary is kept")
	}
}

func TestAnUpdatePreviewShowsEachChangedFieldBeforeAndAfter(t *testing.T) {
	h := cardHarness(t, use(call("c1", "update_task",
		`{"task_id":"t1","expected_version":3,"status_id":"s2","priority":"high","title":"Ship","assignee_ids":[],"due_at":null}`)),
		say("ok"))
	h.tools.results["get_task"] = `{"id":"t1","project_id":"p1","number":1,"identifier":"LCH-1","title":"Ship",` +
		`"status_id":"s1","priority":"low","assignee_ids":["u1"],"due_at":"2026-12-01T00:00:00.000Z"}`
	expect(t, h.ask("finish it"), OutcomePaused)
	preview := h.state.Pending.Interrupt["metadata"].(map[string]any)["preview"].(map[string]any)
	if preview["kind"] != "change" || preview["task"].(map[string]any)["key"] != "LCH-1" {
		t.Fatalf("preview %v", preview)
	}
	got := []string{}
	for _, item := range preview["changes"].([]any) {
		change := item.(map[string]any)
		got = append(got, fmt.Sprintf("%s: %s → %s", change["field"], change["before"], change["after"]))
	}
	// the title is the same, so it is not a change
	want := "Status: Todo → Done|Priority: Low → High|Assignees: Ana → Nobody|Due: 2026-12-01 → No due date"
	if strings.Join(got, "|") != want {
		t.Fatalf("changes %q", strings.Join(got, "|"))
	}
	if fmt.Sprint(preview["covered"]) != "[task_id expected_version status_id title priority assignee_ids due_at]" {
		t.Fatalf("covered %v", preview["covered"])
	}
	expect(t, h.answer(false, false), OutcomeFinished)
	if h.summary() != nil {
		t.Fatal("a declined change is not in a summary")
	}
}

// previewOf pauses on one update_task of the current task with arguments and returns its preview.
func previewOf(t *testing.T, current, arguments string) (changes string, covered string) {
	t.Helper()
	h := cardHarness(t, use(call("c1", "update_task", arguments)), say("ok"))
	h.tools.results["get_task"] = current
	expect(t, h.ask("change it"), OutcomePaused)
	preview := h.state.Pending.Interrupt["metadata"].(map[string]any)["preview"].(map[string]any)
	lines := []string{}
	for _, item := range preview["changes"].([]any) {
		change := item.(map[string]any)
		lines = append(lines, fmt.Sprintf("%s: %s → %s", change["field"], change["before"], change["after"]))
	}
	return strings.Join(lines, "|"), fmt.Sprint(preview["covered"])
}

// The preview never hides a change: an argument it does not show exactly is left uncovered, so the card shows it.
func TestAnUpdatePreviewLeavesWhatItCannotShowVisible(t *testing.T) {
	const task = `{"id":"t1","project_id":"p1","number":1,"identifier":"LCH-1","title":"Ship","status_id":"s1",` +
		`"priority":"low","assignee_ids":["u1"],"due_at":"2026-12-01T00:00:00.000Z","description":"%s"}`
	long := strings.Repeat("a", 250)
	for _, test := range []struct {
		name, current, arguments, changes, covered string
	}{
		{"a move to another project", fmt.Sprintf(task, ""), `{"task_id":"t1","project_id":"p2"}`, "",
			"[task_id expected_version]"},
		{"labels, a duplicate and an estimate", fmt.Sprintf(task, ""),
			`{"task_id":"t1","label_ids":["l1"],"duplicate_of_id":"t9","estimate":8}`, "", "[task_id expected_version]"},
		{"a description changed after its first 200 characters", fmt.Sprintf(task, long),
			`{"task_id":"t1","description":"` + long + ` CHANGED TAIL"}`,
			"Description: " + long[:199] + "… → " + long[:199] + "… (changed after the first 200 characters)",
			"[task_id expected_version description]"},
		{"the same description", fmt.Sprintf(task, long), `{"task_id":"t1","description":"` + long + `"}`, "",
			"[task_id expected_version description]"},
		{"a title changed in a character the card drops", fmt.Sprintf(task, ""), `{"task_id":"t1","title":"Ship‮"}`,
			"Title: Ship → Ship (changed in characters not shown)", "[task_id expected_version title]"},
		{"an unknown status and member", fmt.Sprintf(task, ""), `{"task_id":"t1","status_id":"s9","assignee_ids":["u9"]}`,
			"", "[task_id expected_version]"},
		{"a due time within a day", fmt.Sprintf(task, ""), `{"task_id":"t1","due_at":"2026-12-01T15:00:00Z"}`, "",
			"[task_id expected_version]"},
		{"assignees in another order", strings.Replace(fmt.Sprintf(task, ""), `["u1"]`, `["u1","u2"]`, 1),
			`{"task_id":"t1","assignee_ids":["u2","u1"]}`, "", "[task_id expected_version]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			changes, covered := previewOf(t, test.current, test.arguments)
			if changes != test.changes || covered != test.covered {
				t.Fatalf("changes %q covered %s", changes, covered)
			}
		})
	}
}

func TestChangesMadeBeforeALimitStillGetTheirSummary(t *testing.T) {
	h := cardHarness(t, use(call("c1", "create_task", `{"project_id":"p1","title":"A"}`)), say("never"))
	h.limits.MaxModelTurns = 1
	expect(t, h.ask("add one"), OutcomePaused)
	h.tools.results["create_task"] = `{"id":"t1","title":"A"}`
	expect(t, h.answer(true, false), OutcomeFinished)
	changes, _ := h.summary()["changes"].([]any)
	if len(changes) != 1 || changes[0].(map[string]any)["verb"] != "Created" ||
		changes[0].(map[string]any)["title"] != "A" {
		t.Fatalf("the change is summed up after the step limit: %v", h.summary())
	}
}

func TestCardTextKeysAndPaths(t *testing.T) {
	if got := cardText("a‮b⁧c\nd\x00e"); got != "abcde" {
		t.Fatalf("cardText %q", got)
	}
	if got := cardText(strings.Repeat("é", 400)); len([]rune(got)) != maxCardText {
		t.Fatalf("cardText keeps %d", len([]rune(got)))
	}
	for key, want := range map[string]bool{"GEN-12": true, "a_b-1": true, "GEN-0": false, "GEN-01": false,
		"GEN-": false, "-1": false, "G EN-1": false, "GEN-1a": false, strings.Repeat("A", 21) + "-1": false} {
		if isTaskKey(key) != want {
			t.Fatalf("isTaskKey(%q) = %v", key, !want)
		}
	}
	workspaceID := id.New()
	for _, bad := range []any{"", "../x", "a/b", "x?y", "//evil", strings.Repeat("a", 65), 12, nil} {
		if taskHref(bad, workspaceID) != nil || docHref(bad, workspaceID) != nil || projectHref(bad, workspaceID) != nil {
			t.Fatalf("%v gives no link", bad)
		}
	}
	if cardDay("2026-1x-30") != nil || cardDay("2026-11-30") != "2026-11-30" || cardDay(nil) != nil {
		t.Fatal("cardDay")
	}
}

func TestListModelTextDropsWholeTasksNotTheCounts(t *testing.T) {
	items := []any{}
	for i := range 50 {
		items = append(items, map[string]any{"id": fmt.Sprint(i), "title": strings.Repeat("x", 100)})
	}
	text := listModelText(map[string]any{"totals": map[string]any{"tasks": 50}, "next_cursor": nil, "items": items},
		2000)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("still JSON: %v %s", err, text)
	}
	if len(text) > 2000 || decoded["totals"] == nil || decoded["items_omitted"] == nil ||
		int(decoded["items_omitted"].(float64))+len(decoded["items"].([]any)) != 50 {
		t.Fatalf("text %s", text)
	}
}

// pageThrough counts the tasks of every page of list_tasks with args.
func pageThrough(t *testing.T, tools *sessionTools, args map[string]any) int {
	t.Helper()
	total := 0
	for {
		args["limit"] = 2
		encoded, _ := json.Marshal(args)
		value, err := tools.Call(context.Background(), "list_tasks", encoded)
		if err != nil {
			t.Fatal(err)
		}
		page := objectOf(value)
		total += len(page["items"].([]any))
		cursor, _ := page["next_cursor"].(string)
		if cursor == "" {
			return total
		}
		args["cursor"] = cursor
	}
}

// counted is the sum of the server's count for args.
func counted(t *testing.T, tools *sessionTools, args map[string]any) int {
	t.Helper()
	encoded, _ := json.Marshal(args)
	value, err := tools.Lookup(context.Background(), countTasksLookup, encoded)
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, item := range objectOf(value)["items"].([]any) {
		sum += int(item.(map[string]any)["count"].(float64))
	}
	return sum
}

func TestTaskCountsMatchPagingThroughTheList(t *testing.T) {
	eachBackend(t, Options{}, func(t *testing.T, f *routeFixture) {
		tools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
			return f.service.principal(ctx, f.workspaceID, id.New(), f.memberID)
		}}
		must := func(name, args string) map[string]any {
			t.Helper()
			value, err := tools.Call(context.Background(), name, json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s %s: %v", name, args, err)
			}
			return objectOf(value)
		}
		projects, open := []string{}, []string{}
		done := ""
		for _, key := range []string{"LCH", "GEN"} {
			projectID := must("create_project", `{"name":"`+key+`","key":"`+key+`"}`)["id"].(string)
			projects = append(projects, projectID)
			for _, item := range must("list_task_statuses", `{"project_id":"`+projectID+`"}`)["items"].([]any) {
				status := item.(map[string]any)
				switch {
				case status["category"] == "completed" && key == "LCH":
					done = status["id"].(string)
				case status["category"] == "unstarted" && len(open) < len(projects):
					open = append(open, status["id"].(string))
				}
			}
		}
		create := func(project int, title, status string, extra string) map[string]any {
			return must("create_task", fmt.Sprintf(`{"project_id":%q,"status_id":%q,"title":%q%s}`, projects[project],
				status, title, extra))
		}
		var parent string
		for i := range 7 {
			project, status := i%2, open[i%2]
			if i == 4 {
				status = done
			}
			task := create(project, fmt.Sprintf("Ship %d", i), status, "")
			if i == 0 {
				parent = task["id"].(string)
			}
		}
		// a sub-issue, and a deleted task (never counted)
		create(0, "Sub", open[0], fmt.Sprintf(`,"parent_task_id":%q`, parent))
		trashed := create(1, "Gone", open[1], "")
		must("delete_task", fmt.Sprintf(`{"task_id":%q,"expected_version":%d}`, trashed["id"], int64(trashed["version"].(float64))))

		// a private project of the owner that the member is not in: the member's counts leave it out
		ownerTools := &sessionTools{tools: f.service.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
			return f.service.principal(ctx, f.workspaceID, id.New(), f.ownerID)
		}}
		ownerMust := func(name, args string) map[string]any {
			t.Helper()
			value, err := ownerTools.Call(context.Background(), name, json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s %s: %v", name, args, err)
			}
			return objectOf(value)
		}
		hidden := ownerMust("create_project", `{"name":"Secret","key":"SEC"}`)["id"].(string)
		hiddenStatus := ownerMust("list_task_statuses", `{"project_id":"`+hidden+`"}`)["items"].([]any)[0].(map[string]any)["id"].(string)
		for i := range 3 {
			ownerMust("create_task", fmt.Sprintf(`{"project_id":%q,"status_id":%q,"title":"Ship secret %d"}`, hidden,
				hiddenStatus, i))
		}
		if _, err := f.database.Pool().ExecContext(context.Background(), "UPDATE projects SET private = 1 WHERE id = $1",
			hidden); err != nil {
			t.Fatal(err)
		}
		if n := f.count("SELECT COUNT(*) FROM project_members WHERE project_id = $1 AND user_id = $2", hidden,
			f.memberID); n != 0 {
			t.Fatal("the member is not in the private project")
		}
		if got := counted(t, ownerTools, map[string]any{}); got != 11 {
			t.Fatalf("the owner counts every project: %d", got)
		}
		if _, err := tools.Lookup(context.Background(), countTasksLookup,
			json.RawMessage(`{"project_id":"`+hidden+`"}`)); err == nil {
			t.Fatal("a project the member cannot see is not counted")
		}

		for _, args := range []map[string]any{{}, {"project_id": projects[0]}, {"query": "Ship 1"},
			{"query": "secret"}, {"parent_task_id": parent}} {
			listed := pageThrough(t, tools, maps(args))
			if got := counted(t, tools, maps(args)); got != listed || (listed == 0) != (args["query"] == "secret") {
				t.Fatalf("%v: counted %d, paged %d", args, got, listed)
			}
		}
		if got := counted(t, tools, map[string]any{}); got != 8 {
			t.Fatalf("every live task: %d", got)
		}
		// the count answers with the list's own errors
		if _, err := tools.Lookup(context.Background(), countTasksLookup,
			json.RawMessage(`{"project_id":"`+id.New().String()+`"}`)); err == nil {
			t.Fatal("an unknown project is not counted")
		}

		// through a run: the card's totals are the server's
		f.saveKey()
		thread := f.conversation(f.member)
		f.provider.steps = []step{use(call("toolu_1", "list_tasks", `{"limit":3}`)), say("Eight.")}
		events := f.ask(f.member, thread, "how many")
		var card map[string]any
		for _, event := range events {
			if event["type"] == "TOOL_CALL_RESULT" && event["toolCallId"] == "toolu_1" {
				card, _ = objectOf(json.RawMessage(event["content"].(string)))["card"].(map[string]any)
			}
		}
		totals, _ := card["totals"].(map[string]any)
		if totals["tasks"] != float64(8) || totals["done"] != float64(1) || totals["open"] != float64(7) ||
			totals["complete"] != true || len(card["items"].([]any)) != 3 {
			t.Fatalf("card %v", card)
		}
	})
}

func maps(in map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range in {
		out[key] = value
	}
	return out
}
