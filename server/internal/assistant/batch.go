package assistant

// Several changes proposed together (propose_changes): one approval for the group, item by item. The server checks the
// batch before anyone sees it, stores every item's exact arguments with the approval, and runs only the items the
// user approved, in the batch's order, each through the normal change path, stopping at the first failure.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
)

const proposeChangesTool = "propose_changes"

// propose checks a propose_changes batch, all or nothing: every item a change tool the model may call now, with an
// object input. It returns the items with server-made ids and the highest risk, or why the batch was refused.
func (e *Engine) propose(state *ConversationState, input json.RawMessage) ([]BatchItem, Risk, string) {
	var request struct {
		Changes []struct {
			Tool  string          `json:"tool"`
			Input json.RawMessage `json:"input"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(input, &request); err != nil || request.Changes == nil {
		return nil, "", "Not run: propose_changes needs `changes`, a list of {tool, input}."
	}
	if len(request.Changes) == 0 || len(request.Changes) > maxBatch {
		return nil, "", fmt.Sprintf("Not run: a batch holds 1 to %d changes; this one has %d.", maxBatch,
			len(request.Changes))
	}
	items := []BatchItem{}
	risk := RiskWrite
	problems := []string{}
	for index, change := range request.Changes {
		number := index + 1
		itemRisk, known := e.Registry.risk(change.Tool)
		def := e.Registry.get(change.Tool)
		available := def != nil && (def.Label.Exposure == Core || state.LoadedTools[change.Tool])
		isObject := len(change.Input) > 0 && change.Input[0] == '{' && objectOf(change.Input) != nil
		switch {
		case !known || change.Tool == proposeChangesTool:
			problems = append(problems, fmt.Sprintf("change %d: there is no change tool named %q available to you",
				number, change.Tool))
		case itemRisk == RiskRead:
			problems = append(problems, fmt.Sprintf("change %d: %s is a read; call it directly, not in a batch",
				number, change.Tool))
		case !isObject:
			problems = append(problems, fmt.Sprintf("change %d: `input` must be an object", number))
		case !available:
			problems = append(problems, fmt.Sprintf("change %d: load %s with load_tools first", number, change.Tool))
		default:
			if itemRisk == RiskDangerous {
				risk = RiskDangerous
			}
			items = append(items, BatchItem{ID: fmt.Sprintf("c%d", number), Tool: change.Tool,
				Input: change.Input, Risk: itemRisk})
		}
	}
	if len(problems) > 0 {
		return nil, "", "Not run, and not shown to the user: " + strings.Join(problems, "; ") +
			". Fix the batch and propose it again."
	}
	return items, risk, ""
}

// pauseBatch pauses the run on a batch: one approval with a card per change (its preview read by the server now),
// every item's exact arguments stored with it. Like pause, it returns toolsPaused, toolsCancelled when the run was
// stopped meanwhile, or toolsDone when the approval could not be saved.
func (e *Engine) pauseBatch(ctx context.Context, state *ConversationState, messageID string, block Block,
	items []BatchItem, risk Risk, queue, results []Block) toolsOutcome {
	expiresAt := timestamp.Now().Int64() + e.Limits.ApprovalTTL.Milliseconds()
	// a server-made part as well: a model that repeats a tool_use id can never meet an older approval
	interruptID := "approve:" + block.ID + ":" + newNonce()
	lookup, cancel := context.WithTimeout(ctx, targetsTimeout)
	shown := []any{}
	for i := range items {
		item := &items[i]
		// what the change acts on, named as the member sees it (as on a single change's card)
		targets := []Target{}
		if e.Targets != nil {
			targets = e.Targets(lookup, item.Tool, item.Input)
		}
		entry := map[string]any{"id": item.ID, "tool": item.Tool, "risk": item.Risk, "args": item.Input,
			"targets": targets,
			// text Orbit renders as Markdown or HTML elsewhere, actually given (the card points at it)
			"freeText": e.Registry.freeText(item.Tool) && carriesRichText(objectOf(item.Input))}
		if preview := e.approvalPreview(lookup, item.Tool, item.Input); preview != nil {
			if task, _ := preview["task"].(map[string]any); task != nil {
				item.Subject = map[string]any{"key": task["key"], "title": task["title"]}
			}
			entry["preview"] = preview
		}
		shown = append(shown, entry)
	}
	cancel()
	if ctx.Err() != nil {
		return toolsCancelled
	}
	// a batch is never "allowed for this chat": every item waits for this approval
	metadata := map[string]any{"tool": proposeChangesTool, "risk": risk, "allowForConversation": false,
		"batch": map[string]any{"items": shown}}
	message := fmt.Sprintf("Make %d changes?", len(items))
	if len(items) == 1 {
		message = "Make 1 change?"
	}
	interrupt := approvalInterrupt(interruptID, block.ID, message, timestamp.FromMillis(expiresAt).String(), metadata)
	state.Pending = &Pending{InterruptID: interruptID, ToolUseID: block.ID, Name: proposeChangesTool,
		Input: block.Input, Risk: risk, ExpiresAt: expiresAt, MessageID: messageID, Interrupt: interrupt,
		Queue: append([]Block{}, queue...), Results: append([]Block{}, results...), Batch: items}
	if !e.Hooks.Checkpoint(context.WithoutCancel(ctx), state) {
		state.Pending = nil
		return toolsDone
	}
	e.Out.runFinished(e.ThreadID, e.RunID, map[string]any{"type": "interrupt", "interrupts": []any{interrupt}})
	return toolsPaused
}

// applyBatch applies the selected items of a batch in the batch's order, each through the normal change path (the
// member's own permissions, audit, card, undo record). The first failure stops it: the rest are not run, and every
// item's outcome is reported (to the model, the panel and the summary card).
func (e *Engine) applyBatch(ctx context.Context, state *ConversationState, messageID, toolUseID string,
	batch []BatchItem, selected []string) callResult {
	stopped := ""
	// the same wall-clock limit as a run: a slow batch stops between changes
	deadline := time.Now().Add(e.Limits.RunTime)
	lines := []string{"Orbit ran the changes of this batch that the user approved, in order, and stops at the " +
		"first failure:"}
	items := []any{}
	applied, failed, skipped := 0, 0, 0
	for _, item := range batch {
		label := item.ID + " " + item.Tool
		reason := ""
		switch {
		case !slices.Contains(selected, item.ID):
			reason = "not selected by the user"
		case stopped != "":
			reason = stopped
		case ctx.Err() != nil:
			stopped = "the user stopped the run"
			reason = stopped
		case !time.Now().Before(deadline):
			stopped = "the time limit for one run was reached"
			reason = stopped
		}
		if reason != "" {
			skipped++
			lines = append(lines, fmt.Sprintf("- %s: NOT run (%s).", label, reason))
			items = append(items, map[string]any{"id": item.ID, "tool": item.Tool, "outcome": "skipped",
				"reason": reason})
			state.Turn.Changes = append(state.Turn.Changes, outcomeEntry(item, "skipped", reason))
			continue
		}
		// the same checks as a single change: still a change the assistant may make
		var result callResult
		if risk, known := e.Registry.risk(item.Tool); known && (risk == RiskWrite || risk == RiskDangerous) {
			result = e.runChange(ctx, state, messageID, toolUseID, item.Tool, item.Input, changeBatch)
		} else {
			result = callError(item.Tool + " is not available to you.")
		}
		if result.isError {
			failed++
			stopped = "an earlier change of the batch failed"
			problem := errorText(result.client)
			lines = append(lines, fmt.Sprintf("- %s: FAILED. %s", label, result.model))
			items = append(items, map[string]any{"id": item.ID, "tool": item.Tool, "outcome": "failed",
				"error": problem})
			state.Turn.Changes = append(state.Turn.Changes, outcomeEntry(item, "failed", problem))
			continue
		}
		applied++
		lines = append(lines, fmt.Sprintf("- %s: applied. %s", label, result.model))
		items = append(items, map[string]any{"id": item.ID, "tool": item.Tool, "outcome": "applied"})
	}
	if failed > 0 {
		lines = append(lines, "Tell the user which changes were made and which were not; do not retry without "+
			"asking.")
	}
	if skipped > 0 {
		lines = append(lines, "Do not make the changes the user did not select.")
	}
	return callResult{model: strings.Join(lines, "\n"), client: jsonText(map[string]any{"batch": map[string]any{
		"items": items, "applied": applied, "failed": failed, "skipped": skipped}})}
}

// validSelection reports whether the ids a client approved fit the waiting batch: at least one, no repeats, every one
// an item of it.
func validSelection(batch []BatchItem, ids []string) bool {
	if len(ids) == 0 || len(ids) > len(batch) {
		return false
	}
	for at, selected := range ids {
		if !slices.ContainsFunc(batch, func(item BatchItem) bool { return item.ID == selected }) ||
			slices.Contains(ids[:at], selected) {
			return false
		}
	}
	return true
}

// carriesRichText reports whether a change's arguments hold a rich-text argument (richTextArgs) with a value, at any
// depth.
func carriesRichText(value any) bool {
	given := func(value any) bool {
		switch typed := value.(type) {
		case nil:
			return false
		case string:
			return typed != ""
		case []any:
			return len(typed) > 0
		case map[string]any:
			return len(typed) > 0
		}
		return true
	}
	switch typed := value.(type) {
	case map[string]any:
		for name, field := range typed {
			if (slices.Contains(richTextArgs, name) && given(field)) || carriesRichText(field) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(typed, carriesRichText)
	}
	return false
}

// errorText is the error of a failed call as the panel got it ({"error": …}), without the untrusted-data wrapper,
// cut for the summary (where it is plain text).
func errorText(client string) string {
	var decoded struct {
		Error string `json:"error"`
	}
	raw := "The change failed."
	if json.Unmarshal([]byte(client), &decoded) == nil && decoded.Error != "" {
		raw = decoded.Error
	}
	if strings.HasPrefix(raw, "<untrusted-data") {
		start, end := strings.Index(raw, "\n"), strings.LastIndex(raw, "\n</untrusted-data")
		if start >= 0 && end > start {
			raw = raw[start+1 : end]
		}
	}
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	if runes := []rune(raw); len(runes) > 300 {
		raw = string(runes[:300])
	}
	return raw
}

// pendingChanges are the changes a waiting approval holds (each item of a batch, or the single change): what retiring
// the chat drops unanswered, audited as declined.
func pendingChanges(state *ConversationState) []string {
	pending := state.Pending
	switch {
	case pending == nil:
		return nil
	case pending.Batch != nil:
		tools := []string{}
		for _, item := range pending.Batch {
			tools = append(tools, item.Tool)
		}
		return tools
	}
	return []string{pending.Name}
}
