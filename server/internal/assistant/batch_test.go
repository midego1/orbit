package assistant

// Several changes proposed together: the server checks the batch before anyone sees it, stores each item's arguments,
// runs only the items the user approved, in order, and stops at the first failure.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func proposal(changes ...string) string {
	return `{"changes":[` + strings.Join(changes, ",") + `]}`
}

func change(tool, input string) string {
	return fmt.Sprintf(`{"tool":%q,"input":%s}`, tool, input)
}

func (h *harness) approveItems(items []string) Outcome {
	h.t.Helper()
	if h.state.Pending == nil {
		h.t.Fatal("nothing is waiting for approval")
	}
	return h.runCtx(context.Background(), Input{Resume: true, InterruptID: h.state.Pending.InterruptID,
		Approved: true, Items: items})
}

func TestABatchTheServerCannotRunIsRefusedBeforeAnyoneSeesIt(t *testing.T) {
	many := []string{}
	for range maxBatch + 1 {
		many = append(many, change("create_task", `{"title":"x"}`))
	}
	for name, input := range map[string]string{
		"unknown tool": proposal(change("drop_everything", `{}`)),
		"hidden tool":  proposal(change("delete_task", `{"task_id":"t1"}`)),
		"nested batch": proposal(change(proposeChangesTool, proposal(change("create_task", `{}`)))),
		"a read":       proposal(change("list_projects", `{}`)),
		"not object":   proposal(change("create_task", `"Ship"`)),
		"not loaded":   proposal(change("update_project", `{"project_id":"p1","name":"New"}`)),
		"empty":        proposal(),
		"too many":     proposal(many...),
		"no changes":   `{"items":[]}`,
		"one bad item": proposal(change("create_task", `{"title":"fine"}`), change("list_tasks", `{}`)),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, use(call("b1", proposeChangesTool, input)), say("Sorry."))
			expect(t, h.ask("do it"), OutcomeFinished)
			if h.state.Pending != nil || len(h.tools.calls) != 0 {
				t.Fatalf("pending %v, calls %v", h.state.Pending, h.tools.calls)
			}
			result := lastResults(h.provider.last())["b1"]
			if !result.IsError || !strings.HasPrefix(result.Content, "Not run") {
				t.Fatalf("result %+v", result)
			}
		})
	}
}

func TestABatchWaitsAsOneApprovalWithTheStoredArguments(t *testing.T) {
	h := newHarness(t, use(call("b1", proposeChangesTool, proposal(
		change("create_task", `{"project_id":"p1","title":"One"}`),
		change("create_task", `{"project_id":"p1","title":"Two"}`)))))
	h.state.LoadedTools = map[string]bool{}
	expect(t, h.ask("add One and Two"), OutcomePaused)
	pending := h.state.Pending
	if pending == nil || len(pending.Batch) != 2 || pending.Batch[0].ID != "c1" || pending.Batch[1].ID != "c2" ||
		string(pending.Batch[1].Input) != `{"project_id":"p1","title":"Two"}` {
		t.Fatalf("pending %+v", pending)
	}
	interrupt := pending.Interrupt
	metadata := interrupt["metadata"].(map[string]any)
	items := metadata["batch"].(map[string]any)["items"].([]any)
	if len(items) != 2 || metadata["allowForConversation"] != false || interrupt["message"] != "Make 2 changes?" {
		t.Fatalf("interrupt %v", interrupt)
	}
	// the interrupt id has a part the model does not choose
	if !strings.HasPrefix(pending.InterruptID, "approve:b1:") || len(pending.InterruptID) <= len("approve:b1:") {
		t.Fatalf("interrupt id %q", pending.InterruptID)
	}
	first := pending.InterruptID
	h.script(use(call("b1", proposeChangesTool, proposal(change("create_task", `{"title":"Again"}`)))))
	expect(t, h.ask("again"), OutcomePaused)
	if h.state.Pending.InterruptID == first {
		t.Fatal("a repeated tool_use id must not meet the older approval")
	}
}

func TestOnlyASelectionThatFitsTheBatchRuns(t *testing.T) {
	h := newHarness(t, use(call("b1", proposeChangesTool, proposal(
		change("create_task", `{"title":"One"}`), change("create_task", `{"title":"Two"}`)))))
	expect(t, h.ask("add both"), OutcomePaused)
	for _, items := range [][]string{{"c3"}, {"c1", "c1"}, {}, nil, {"c1", "c2", "c1"}} {
		expect(t, h.approveItems(items), OutcomeRejected)
		if len(h.tools.calls) != 0 || h.state.Pending == nil {
			t.Fatalf("%v: calls %v", items, h.tools.calls)
		}
		if last := h.events[len(h.events)-1]; last["code"] != "invalid_selection" {
			t.Fatalf("%v: %v", items, last)
		}
	}
	h.script(say("Made Two."))
	expect(t, h.approveItems([]string{"c2"}), OutcomeFinished)
	if strings.Join(h.tools.args, ",") != `{"title":"Two"}` {
		t.Fatalf("ran %v", h.tools.args)
	}
}

func TestItemsForASingleChangeAreRefused(t *testing.T) {
	h := newHarness(t, use(call("c1", "create_task", `{"title":"Ship"}`)))
	expect(t, h.ask("add Ship"), OutcomePaused)
	expect(t, h.approveItems([]string{"c1"}), OutcomeRejected)
	if len(h.tools.calls) != 0 || h.state.Pending == nil {
		t.Fatal("a single change ran with items")
	}
}

func TestDecliningABatchAuditsEachChangeAndRunsNothing(t *testing.T) {
	h := newHarness(t, use(call("b1", proposeChangesTool, proposal(
		change("create_task", `{"title":"One"}`), change("update_task", `{"task_id":"t1","title":"Two"}`)))),
		say("OK."))
	expect(t, h.ask("do both"), OutcomePaused)
	expect(t, h.answer(false, false), OutcomeFinished)
	if len(h.tools.calls) != 0 {
		t.Fatalf("calls %v", h.tools.calls)
	}
	if strings.Join(h.hooks.audits, ",") != "create_task:declined,update_task:declined" {
		t.Fatalf("audits %v", h.hooks.audits)
	}
	if got := lastResults(h.provider.last())["b1"].Content; got != batchDeclinedText {
		t.Fatalf("model told %q", got)
	}
}

func TestABatchRunsInOrderAndStopsAtTheFirstFailure(t *testing.T) {
	h := newHarness(t, use(call("b1", proposeChangesTool, proposal(
		change("create_task", `{"title":"One"}`),
		change("create_task", `{"title":"Skipped"}`),
		change("update_project", `{"project_id":"p1","name":"New"}`),
		change("create_task", `{"title":"After"}`)))), say("Reported."))
	h.state.LoadedTools = map[string]bool{"update_project": true}
	expect(t, h.ask("do all"), OutcomePaused)
	expect(t, h.approveItems([]string{"c1", "c3", "c4"}), OutcomeFinished)
	if strings.Join(h.tools.calls, ",") != "create_task,update_project" {
		t.Fatalf("calls %v", h.tools.calls)
	}
	if strings.Join(h.hooks.audits, ",") != "create_task:applied,update_project:failed" {
		t.Fatalf("audits %v", h.hooks.audits)
	}
	result := lastResults(h.provider.requests[len(h.provider.requests)-1])["b1"].Content
	for _, line := range []string{"- c1 create_task: applied.", "- c2 create_task: NOT run (not selected by the user).",
		"- c3 update_project: FAILED.", "- c4 create_task: NOT run (an earlier change of the batch failed)."} {
		if !strings.Contains(result, line) {
			t.Fatalf("no %q in %s", line, result)
		}
	}
	var client map[string]any
	for _, message := range h.state.Display {
		if message["toolCallId"] == "b1" {
			_ = json.Unmarshal([]byte(message["content"].(string)), &client)
		}
	}
	batch, _ := client["batch"].(map[string]any)
	if batch["applied"] != float64(1) || batch["failed"] != float64(1) || batch["skipped"] != float64(2) {
		t.Fatalf("client %v", client)
	}
	// the summary names every change, made or not
	outcomes := []string{}
	for _, entry := range h.state.Display {
		content, _ := entry["content"].(string)
		var view map[string]any
		if json.Unmarshal([]byte(content), &view) != nil {
			continue
		}
		if card, _ := view["card"].(map[string]any); card["kind"] == "summary" {
			for _, raw := range card["changes"].([]any) {
				outcomes = append(outcomes, raw.(map[string]any)["outcome"].(string))
			}
		}
	}
	if strings.Join(outcomes, ",") != "applied,skipped,failed,skipped" {
		t.Fatalf("summary outcomes %v", outcomes)
	}
}

func TestEachBatchChangeCountsTowardTheToolCallLimit(t *testing.T) {
	h := newHarness(t, use(call("b1", proposeChangesTool, proposal(
		change("create_task", `{"title":"One"}`), change("create_task", `{"title":"Two"}`),
		change("create_task", `{"title":"Three"}`)))), say("Fewer then."))
	h.limits.MaxToolCalls = 2
	expect(t, h.ask("add three"), OutcomeFinished)
	if h.state.Pending != nil {
		t.Fatal("a batch past the limit waits for approval")
	}
	if result := lastResults(h.provider.last())["b1"]; !result.IsError || !strings.Contains(result.Content, "at most 2") {
		t.Fatalf("result %+v", result)
	}
}
