package assistant

// The run loop of one user message: model turns, tool calls, approvals, limits and stopping.
//
//   - Reads run at once. Every change pauses the run with an approval card: the call (name and exact arguments) is
//     stored server-side in the conversation, and the client only answers approve or decline for that interrupt id.
//     A change the user allowed "for this conversation" runs without asking; dangerous tools always ask. Approvals
//     expire.
//   - Per user message: at most MaxModelTurns model turns and MaxToolCalls tool calls; per run a wall-clock limit. The
//     run stops on Stop or when the browser goes away (its context).
//   - Tool results reach the model wrapped as untrusted data (wrapUntrusted).
//   - When the model says it did something without a change having been made, it is asked once to correct itself.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
)

// ToolRunner runs a tool as the signed-in user (the MCP tools in-process). A failed call's error text goes to the
// model.
type ToolRunner interface {
	Call(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error)
}

// RunHooks is what a run needs from the database, behind an interface so the loop can be tested on its own. Every
// hook gets a context that a Stop does not end.
type RunHooks interface {
	// TakeRequest checks the workspace's daily token limit and counts one model request against the user's rate
	// limit.
	TakeRequest(ctx context.Context) Gate
	// ReserveUsage reserves estimate against the workspace's daily limit before a model request (so requests in
	// flight count) and returns the reservation with GateOpen. It returns GateDailyCap when the estimate does not fit
	// in what is left of the limit, and GateUnavailable when it could not be stored; then no request goes out.
	ReserveUsage(ctx context.Context, model string, estimate Usage) (id.ID, Gate)
	// SettleUsage replaces a reservation with what the request used.
	SettleUsage(ctx context.Context, reservation id.ID, model string, usage Usage)
	// AuditChange writes an audit row for a change the assistant made, declined or failed.
	AuditChange(ctx context.Context, tool, outcome string)
	// Checkpoint saves the conversation in the middle of a run; false when it was not saved (then no change may run).
	Checkpoint(ctx context.Context, state *ConversationState) bool
}

// Limits bound one run.
type Limits struct {
	MaxModelTurns int
	MaxToolCalls  int
	RunTime       time.Duration
	ApprovalTTL   time.Duration
	MaxTokens     int64
}

// DefaultLimits: 12 steps and 20 tool calls a message, 4 minutes a run, 15 minutes to answer an approval.
func DefaultLimits() Limits {
	return Limits{MaxModelTurns: 12, MaxToolCalls: 20, RunTime: 240 * time.Second, ApprovalTTL: 15 * time.Minute,
		// Room for adaptive thinking plus an answer; a chat answer is far shorter.
		MaxTokens: 16_000}
}

// Input is what a run is asked to do: a new message (Text, with the page the user has open), or the answer to the
// pending approval (Resume).
type Input struct {
	Text string
	Page string
	// Mentions are the items the message names with "@", as the panel sent them (read again before the message).
	Mentions []MentionRequest

	Resume      bool
	InterruptID string
	Approved    bool
	// AllowForConversation: "Allow this action for this conversation" (structured changes only).
	AllowForConversation bool
	// Items, for a batch: the ids of the items the user approved (the server's own ids of the waiting batch). Nil
	// when the answer named none.
	Items []string
}

// maxBatch is the most changes one propose_changes batch may hold.
const maxBatch = 20

// changeMode is how a change runs: after its own approval card (the page follows), as part of an approved batch (no
// page moves; the summary links each change), or allowed for the chat without a card (no page moves for the rest of
// the message).
type changeMode int

const (
	changeCarded changeMode = iota + 1
	changeBatch
	changeAllowed
)

// Outcome is how a run ended.
type Outcome int

const (
	OutcomeFinished Outcome = iota + 1
	// OutcomePaused waits for the user's approval.
	OutcomePaused
	OutcomeCancelled
	// OutcomeRejected: the request did not fit the conversation (a stale approval, nothing to resume).
	OutcomeRejected
)

type toolsOutcome int

const (
	toolsDone toolsOutcome = iota
	toolsPaused
	toolsCancelled
)

// callResult is what a tool call returns to the model and to the client.
type callResult struct {
	model   string
	isError bool
	client  string
	// declined: the user said no to (or did not answer) this change
	declined bool
}

func callError(message string) callResult {
	return callResult{model: message, isError: true, client: jsonText(map[string]any{"error": message})}
}

const (
	declinedText = "The user declined this action, so it was NOT performed. Do not try it again and do not try " +
		"another way to get the same result; ask the user what they want instead."
	expiredText = "The approval request expired before the user answered, so the action was NOT performed. Do not " +
		"retry it unless the user asks again."
	movedOnText   = "The user sent a new message instead of answering the approval, so this action was NOT performed."
	notRunText    = "Not run: an earlier action in the same step waited for the user, who moved on."
	notRunAfterNo = "Not run: the user did not approve an earlier action in the same step, so the rest of that step " +
		"was not run either. Ask the user before you try any of it again."
	stoppedText       = "Not run: the user stopped the run."
	batchDeclinedText = "The user declined this whole batch, so NONE of its changes were made. Do not try them " +
		"again and do not try another way to get the same result; ask the user what they want instead."
	uncertain = "The server stopped while this approved change ran, so it may or may not have been made. Read the " +
		"item to check before you do anything else; do not repeat the change without asking the user."
	modelResultLimit  = 20_000
	clientResultLimit = 4_000
	limitsUnavailable = "Ask AI cannot check this workspace's limits right now, so it stops here. Try again shortly."
	timeLimitText     = "I stopped here: this took longer than the time limit. Tell me to continue if you want me to go on."
)

// Engine runs one run of a conversation.
type Engine struct {
	Provider Provider
	Tools    ToolRunner
	// Targets names what a change acts on for its approval card (nil: the card shows the arguments only).
	Targets     func(ctx context.Context, tool string, input json.RawMessage) []Target
	Hooks       RunHooks
	Registry    *Registry
	Model       string
	System      string
	WorkspaceID id.ID
	ThreadID    string
	RunID       string
	Out         *Emitter
	Limits      Limits
	// FollowAlong is the client's switch for this run: whether the pages Ask AI opens are shown to the user.
	FollowAlong bool

	// deadline is the end of this run's time (Limits.RunTime from its start).
	deadline time.Time
	// names are the names the cards show, looked up once per run.
	names *cardNames
}

const (
	// readTimeout bounds one read tool call; targetsTimeout the lookups that name an approval's targets.
	readTimeout    = 60 * time.Second
	targetsTimeout = 10 * time.Second
	timeUpText     = "Not run: this message reached its time limit."
	unsavedText    = "Not run: the approval could not be saved."
)

func newMessageID(prefix string) string { return prefix + "-" + id.New().String() }

// Run runs the input on state. ctx ends on Stop or when the browser goes away.
func (e *Engine) Run(ctx context.Context, state *ConversationState, input Input) Outcome {
	state.normalize()
	e.names = newCardNames()
	keep := context.WithoutCancel(ctx)
	e.Out.runStarted(e.ThreadID, e.RunID)
	deadline := time.Now().Add(e.Limits.RunTime)
	e.deadline = deadline
	if input.Resume {
		outcome, results, ok := e.resume(ctx, state, input)
		if !ok {
			return OutcomeRejected
		}
		switch outcome {
		case toolsPaused:
			return OutcomePaused
		case toolsCancelled:
			state.Transcript = append(state.Transcript, userMessage(results))
			return OutcomeCancelled
		}
		state.Transcript = append(state.Transcript, userMessage(results))
		e.Hooks.Checkpoint(keep, state)
	} else {
		// the member's mentions, read again with their own access before the first model step
		mentions, dropped := e.resolveMentions(ctx, input.Mentions)
		if ctx.Err() != nil {
			return OutcomeCancelled
		}
		if dropped > 0 {
			// the panel tells the member under their message
			e.Out.emit(Event{"type": "CUSTOM", "name": "orbit.mentions_dropped", "value": map[string]any{"count": dropped}})
		}
		e.startMessage(state, input.Text, input.Page, mentions, dropped)
	}
	return e.modelLoop(ctx, state, deadline)
}

func (e *Engine) startMessage(state *ConversationState, text, page string, mentions []Mention, dropped int) {
	content := []Block{}
	// A call still waiting for approval is answered as "moved on", with the rest of its turn.
	if pending := state.Pending; pending != nil {
		state.Pending = nil
		content = append(content, pending.Results...)
		content = append(content, toolResult(pending.ToolUseID, movedOnText, false))
		state.Display = append(state.Display, toolDisplay(pending.ToolUseID, jsonText(map[string]any{"skipped": true})))
		for _, block := range pending.Queue {
			if block.Type == BlockToolUse {
				content = append(content, toolResult(block.ID, notRunText, false))
			}
		}
	}
	if described, ok := pageContext(page); ok && page != "" {
		content = append(content, textBlock("<page-context>"+described+"</page-context>"))
	}
	if described := mentionsText(state.Nonce, mentions); described != "" {
		content = append(content, textBlock(described))
	}
	if dropped > 0 {
		content = append(content, textBlock(mentionsDroppedText(dropped)))
	}
	// what the user did in the panel since (an undo): Orbit's own words, built from task keys only
	for _, note := range state.Notes {
		content = append(content, textBlock("<orbit-note>"+note+"</orbit-note>"))
	}
	state.Notes = nil
	content = append(content, textBlock(text))
	// a user turn that is already last (the results of a stopped run, or of a chat switched away from) takes the
	// message too, so user and assistant turns keep alternating
	if last := len(state.Transcript) - 1; last >= 0 && state.Transcript[last].Role == RoleUser {
		state.Transcript[last].Content = append(state.Transcript[last].Content, content...)
	} else {
		state.Transcript = append(state.Transcript, userMessage(content))
	}
	message := userDisplay(newMessageID("user"), text)
	metadata := map[string]any{}
	if shown := mentionsDisplay(mentions); len(shown) > 0 {
		// the panel shows these "@label" texts of the message as chips
		metadata["mentions"] = shown
	}
	if dropped > 0 {
		// and a note under the message that some mentions were left out
		metadata["mentionsDropped"] = dropped
	}
	if len(metadata) > 0 {
		message["metadata"] = metadata
	}
	state.Display = append(state.Display, message)
	state.Turn = TurnState{}
}

func (e *Engine) resume(ctx context.Context, state *ConversationState, input Input) (toolsOutcome, []Block, bool) {
	pending := state.Pending
	if pending == nil {
		e.Out.runError("Nothing is waiting for your approval anymore.", "no_pending_approval")
		return 0, nil, false
	}
	if pending.InterruptID != input.InterruptID {
		e.Out.runError("This approval is no longer current; reload the conversation.", "stale_approval")
		return 0, nil, false
	}
	// The client only names which of the server's own items it approves; a list that does not fit the waiting
	// approval (an id it does not have, a repeat, none at all, or items for a single change) runs nothing.
	batch := pending.Batch != nil
	if (batch && input.Approved && !validSelection(pending.Batch, input.Items)) || (!batch && input.Items != nil) {
		e.Out.runError("That selection does not match the changes waiting for your approval; reload the "+
			"conversation.", "invalid_selection")
		return 0, nil, false
	}
	state.Pending = nil
	keep := context.WithoutCancel(ctx)
	// What this run shows (the page it opens, the calls after the approved one) goes in a message of its own: the
	// client does not add parts to a message of an earlier run.
	messageID := newMessageID("msg")
	state.Display = append(state.Display, assistantDisplay(messageID))
	results := append([]Block{}, pending.Results...)
	queue := pending.Queue
	if batch {
		var result callResult
		switch {
		case timestamp.Now().Int64() > pending.ExpiresAt:
			result = callResult{model: expiredText, client: jsonText(map[string]any{"expired": true}), declined: true}
		case !input.Approved:
			for _, item := range pending.Batch {
				e.Hooks.AuditChange(keep, item.Tool, "declined")
			}
			result = callResult{model: batchDeclinedText, client: jsonText(map[string]any{"declined": true}),
				declined: true}
		default:
			result = e.applyBatch(ctx, state, messageID, pending.ToolUseID, pending.Batch, input.Items)
		}
		results = append(results, e.deliver(state, pending.ToolUseID, result))
		outcome, results := e.continueTurnResults(ctx, state, messageID, queue, results, result.declined)
		return outcome, results, true
	}
	var result callResult
	switch {
	case timestamp.Now().Int64() > pending.ExpiresAt:
		result = callResult{model: expiredText, client: jsonText(map[string]any{"expired": true}), declined: true}
	case !input.Approved:
		e.Hooks.AuditChange(keep, pending.Name, "declined")
		result = callResult{model: declinedText, client: jsonText(map[string]any{"declined": true}), declined: true}
	default:
		if input.AllowForConversation && pending.Risk == RiskWrite && !e.Registry.freeText(pending.Name) {
			state.AllowedTools[pending.Name] = true
		}
		result = e.runChange(ctx, state, messageID, pending.ToolUseID, pending.Name, pending.Input, changeCarded)
	}
	results = append(results, e.deliver(state, pending.ToolUseID, result))
	outcome, results := e.continueTurnResults(ctx, state, messageID, queue, results, result.declined)
	return outcome, results, true
}

// continueTurnResults runs the rest of the model turn after an answered approval, in the resumed run's own message.
func (e *Engine) continueTurnResults(ctx context.Context, state *ConversationState, messageID string,
	queue, results []Block, declined bool) (toolsOutcome, []Block) {
	if declined {
		// the calls after a "no" are not run without asking, even ones allowed for the chat
		for _, block := range queue {
			if block.Type == BlockToolUse {
				results = append(results, toolResult(block.ID, notRunAfterNo, false))
			}
		}
		queue = nil
	}
	outcome, results := e.runTools(ctx, state, messageID, queue, results, false)
	// nothing was shown in it (a decline): no empty message on reload
	for i, message := range state.Display {
		if message["id"] == messageID {
			if calls, _ := message["toolCalls"].([]any); len(calls) == 0 {
				state.Display = append(state.Display[:i], state.Display[i+1:]...)
			}
			break
		}
	}
	return outcome, results
}

func (e *Engine) modelLoop(ctx context.Context, state *ConversationState, deadline time.Time) Outcome {
	keep := context.WithoutCancel(ctx)
	for {
		if ctx.Err() != nil {
			return OutcomeCancelled
		}
		if state.Turn.ModelTurns >= e.Limits.MaxModelTurns {
			e.say(state, fmt.Sprintf("I stopped here: one message may take at most %d steps. Tell me to continue if "+
				"you want me to go on.", e.Limits.MaxModelTurns))
			return e.finish(state)
		}
		if !time.Now().Before(deadline) {
			e.say(state, timeLimitText)
			return e.finish(state)
		}
		if refusal := gateRefusal(e.Hooks.TakeRequest(keep)); refusal != "" {
			e.say(state, refusal)
			return e.finish(state)
		}
		state.Turn.ModelTurns++
		applying := state.Applying
		state.Applying = ""
		state.Transcript = repair(state.Transcript, applying)
		request := &ModelRequest{Model: e.Model, System: e.System, Messages: state.Transcript,
			Tools: e.Registry.specs(state.LoadedTools), MaxTokens: e.Limits.MaxTokens}
		estimatedInput := request.EstimatedInputTokens()
		reservation, gate := e.Hooks.ReserveUsage(keep, e.Model,
			Usage{InputTokens: estimatedInput, OutputTokens: request.MaxTokens})
		if refusal := gateRefusal(gate); refusal != "" {
			e.say(state, refusal)
			return e.finish(state)
		}
		messageID := newMessageID("msg")
		state.Display = append(state.Display, assistantDisplay(messageID))
		turn, failure, shown, seen := e.streamTurn(ctx, request, messageID, deadline)
		// what the request cost
		var used Usage
		usedModel := e.Model
		switch {
		case failure == nil:
			used, usedModel = turn.Usage, turn.Model
		case failure.MayBeBilled():
			// Cut off after it was sent (stop, timeout, closed tab, broken stream): the input as the stream showed it
			// (else the estimate), and the whole output budget, because output and thinking streamed before the stop
			// are billed but not reported until the end.
			used = Usage{InputTokens: estimatedInput}
			if seen != nil {
				used = *seen
			}
			used.OutputTokens = max(used.OutputTokens, request.MaxTokens)
		case seen != nil:
			// refused by status before any output (bad key, rate limit, bad request): not billed
			used = *seen
		}
		e.Hooks.SettleUsage(keep, reservation, usedModel, used)
		if message := displayMessage(state, messageID); message != nil {
			message["content"] = shown
		}
		if failure != nil {
			switch {
			case failure.Kind == ErrCancelled && ctx.Err() != nil:
				return OutcomeCancelled
			case failure.Kind == ErrCancelled:
				e.say(state, timeLimitText)
			default:
				slog.Warn("assistant model request failed", "error", failure.Error())
				e.say(state, providerErrorText(failure, e.Model))
			}
			return e.finish(state)
		}
		if turn.Stop == StopRefusal {
			// The partial answer is dropped from the transcript, as the API advises.
			category := turn.RefusalCategory
			if category == "" {
				category = "unspecified"
			}
			e.say(state, fmt.Sprintf("The model's safety system declined this request (category: %s). Try rephrasing it.",
				category))
			return e.finish(state)
		}
		toolUses := []Block{}
		texts := []string{}
		for _, block := range turn.Content {
			switch block.Type {
			case BlockToolUse:
				toolUses = append(toolUses, block)
			case BlockText:
				texts = append(texts, block.Text)
			}
		}
		if len(turn.Content) > 0 {
			state.Transcript = append(state.Transcript, Message{Role: RoleAssistant, Content: turn.Content})
		}
		if len(toolUses) == 0 {
			if turn.Stop == StopMaxTokens {
				e.say(state, "(The answer was cut off at the length limit.)")
			}
			if !state.Turn.Nudged && !state.Turn.Wrote && claimsAction(strings.Join(texts, "\n")) {
				state.Turn.Nudged = true
				state.Transcript = append(state.Transcript, userMessage([]Block{textBlock(honestyNudge)}))
				continue
			}
			e.summarize(state, messageID)
			return e.finish(state)
		}
		outcome, results := e.runTools(ctx, state, messageID, toolUses, nil, turn.Stop == StopMaxTokens)
		switch outcome {
		case toolsPaused:
			return OutcomePaused
		case toolsCancelled:
			state.Transcript = append(state.Transcript, userMessage(results))
			return OutcomeCancelled
		}
		state.Transcript = append(state.Transcript, userMessage(results))
		e.Hooks.Checkpoint(keep, state)
	}
}

// streamTurn streams one model turn and shows its text; it returns the turn, the text shown and the last usage seen.
func (e *Engine) streamTurn(ctx context.Context, request *ModelRequest, messageID string, deadline time.Time) (
	*ModelTurn, *ProviderError, string, *Usage) {
	turnCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var shown strings.Builder
	started := false
	var seen *Usage
	turn, failure := e.Provider.Turn(turnCtx, request, func(delta Delta) {
		if delta.Usage != nil {
			usage := *delta.Usage
			seen = &usage
		}
		if delta.Text != "" {
			if !started {
				e.Out.textStart(messageID)
				started = true
			}
			e.Out.textContent(messageID, delta.Text)
			shown.WriteString(delta.Text)
		}
	})
	if started {
		e.Out.textEnd(messageID)
	}
	return turn, failure, shown.String(), seen
}

// runTools runs a turn's tool calls in order. A change that needs approval pauses the run: it and the calls after it
// are stored as the pending approval.
func (e *Engine) runTools(ctx context.Context, state *ConversationState, messageID string, queue, results []Block,
	truncated bool) (toolsOutcome, []Block) {
	if results == nil {
		results = []Block{}
	}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if block.Type != BlockToolUse {
			continue
		}
		if ctx.Err() != nil {
			return toolsCancelled, notRun(results, block, queue, stoppedText)
		}
		// past the time limit nothing more runs; the model loop then ends the message
		if !e.deadline.IsZero() && !time.Now().Before(e.deadline) {
			return toolsDone, notRun(results, block, queue, timeUpText)
		}
		args := block.Input
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		e.announce(state, messageID, block.ID, block.Name, args)
		state.Turn.ToolCalls++
		var result callResult
		switch {
		case state.Turn.ToolCalls > e.Limits.MaxToolCalls:
			result = callError(fmt.Sprintf("Not run: one message may make at most %d tool calls. Answer the user with "+
				"what you have.", e.Limits.MaxToolCalls))
		case truncated:
			result = callError("Not run: your answer was cut off (max_tokens) before this tool call was complete. " +
				"Call it again with shorter input.")
		case len(block.Input) == 0:
			result = callError(jsonText(map[string]any{"INVALID_JSON": block.Raw}))
		case block.Name == proposeChangesTool:
			items, risk, refusal := e.propose(state, block.Input)
			switch {
			case refusal != "":
				result = callError(refusal)
			// each change of a batch counts toward the message's tool calls (the batch itself already did)
			case state.Turn.ToolCalls+len(items)-1 > e.Limits.MaxToolCalls:
				result = callError(fmt.Sprintf("Not run: one message may make at most %d tool calls, and this "+
					"batch's %d changes would pass that. Propose fewer changes, or answer the user with what you "+
					"have.", e.Limits.MaxToolCalls, len(items)))
			default:
				state.Turn.ToolCalls += len(items) - 1
				switch e.pauseBatch(ctx, state, messageID, block, items, risk, queue, results) {
				case toolsPaused:
					return toolsPaused, results
				case toolsCancelled:
					return toolsCancelled, notRun(results, block, queue, stoppedText)
				default:
					e.say(state, "Ask AI could not save this approval, so it stopped here. Try again.")
					return toolsCancelled, notRun(results, block, queue, unsavedText)
				}
			}
		default:
			risk, known := e.Registry.risk(block.Name)
			switch {
			case !known:
				result = callError(fmt.Sprintf("Not run: there is no tool named %s available to you.", block.Name))
			case risk == RiskRead:
				result = e.runRead(ctx, state, messageID, block.Name, block.Input)
			// allowed for the chat, unless its text could load something from outside once shown
			case risk == RiskWrite && state.AllowedTools[block.Name] && !e.Registry.freeText(block.Name) &&
				!plantsOutsideContent(block.Input):
				result = e.runChange(ctx, state, messageID, block.ID, block.Name, block.Input, changeAllowed)
			default:
				switch e.pause(ctx, state, messageID, block, risk, queue, results) {
				case toolsPaused:
					return toolsPaused, results
				case toolsCancelled:
					return toolsCancelled, notRun(results, block, queue, stoppedText)
				default:
					e.say(state, "Ask AI could not save this approval, so it stopped here. Try again.")
					return toolsCancelled, notRun(results, block, queue, unsavedText)
				}
			}
		}
		results = append(results, e.deliver(state, block.ID, result))
	}
	return toolsDone, results
}

// notRun answers block and the calls queued after it with text, after results.
func notRun(results []Block, block Block, queue []Block, text string) []Block {
	results = append(results, toolResult(block.ID, text, false))
	for _, rest := range queue {
		if rest.Type == BlockToolUse {
			results = append(results, toolResult(rest.ID, text, false))
		}
	}
	return results
}

// pause stores the change as the pending approval and sends its card: toolsPaused. It returns toolsCancelled when the
// run was stopped meanwhile, and toolsDone when the approval could not be saved (then no card is sent, as approving
// it would find nothing waiting).
func (e *Engine) pause(ctx context.Context, state *ConversationState, messageID string, block Block, risk Risk,
	queue, results []Block) toolsOutcome {
	expiresAt := timestamp.Now().Int64() + e.Limits.ApprovalTTL.Milliseconds()
	// a server-made part as well: a model that repeats a tool_use id can never meet an older approval
	interruptID := "approve:" + block.ID + ":" + newNonce()
	// what the change acts on, named as the member sees it: the card shows these first
	targets := []Target{}
	lookup, cancel := context.WithTimeout(ctx, targetsTimeout)
	if e.Targets != nil {
		targets = e.Targets(lookup, block.Name, block.Input)
	}
	// what the change does, from the server's own reading of the item now (kept with the interrupt, so a reload
	// shows the same card)
	preview := e.approvalPreview(lookup, block.Name, block.Input)
	cancel()
	if ctx.Err() != nil {
		return toolsCancelled
	}
	metadata := map[string]any{"tool": block.Name, "risk": risk,
		"allowForConversation": risk == RiskWrite && !e.Registry.freeText(block.Name), "targets": targets}
	if preview != nil {
		metadata["preview"] = preview
	}
	interrupt := approvalInterrupt(interruptID, block.ID, approvalMessage(block.Name, block.Input, targets),
		timestamp.FromMillis(expiresAt).String(), metadata)
	state.Pending = &Pending{InterruptID: interruptID, ToolUseID: block.ID, Name: block.Name, Input: block.Input,
		Risk: risk, ExpiresAt: expiresAt, MessageID: messageID, Interrupt: interrupt,
		Queue: append([]Block{}, queue...), Results: append([]Block{}, results...)}
	if !e.Hooks.Checkpoint(context.WithoutCancel(ctx), state) {
		state.Pending = nil
		return toolsDone
	}
	e.Out.runFinished(e.ThreadID, e.RunID, map[string]any{"type": "interrupt", "interrupts": []any{interrupt}})
	return toolsPaused
}

func (e *Engine) runRead(ctx context.Context, state *ConversationState, messageID, name string,
	input json.RawMessage) callResult {
	switch name {
	case loadToolsTool:
		var request struct {
			Names []string `json:"names"`
		}
		_ = json.Unmarshal(input, &request)
		loaded, unknown := []string{}, []string{}
		for i, tool := range request.Names {
			if i == 20 {
				break
			}
			found := false
			for _, def := range e.Registry.loadable() {
				if def.Name == tool {
					found = true
				}
			}
			switch {
			case found:
				state.LoadedTools[tool] = true
				loaded = append(loaded, tool)
			case !state.LoadedTools[tool]:
				unknown = append(unknown, tool)
			}
		}
		text := fmt.Sprintf("Loaded: %s. They can be called from your next step on.", strings.Join(loaded, ", "))
		if len(unknown) > 0 {
			text += fmt.Sprintf(" Not available: %s.", strings.Join(unknown, ", "))
		}
		return callResult{model: text, client: jsonText(map[string]any{"summary": fmt.Sprintf("%d tools", len(loaded))})}
	case openPageTool:
		var request struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(input, &request)
		link, ok := openPagePath(request.Path, e.WorkspaceID)
		switch {
		case !ok:
			return callError(fmt.Sprintf("Not opened: %s is not a page of this app.", request.Path))
		case state.Turn.NoFollow:
			return callResult{model: fmt.Sprintf("Not opened: after a change made without an approval card, pages are "+
				"not opened in this message. Tell the user where to find %s.", request.Path),
				client: jsonText(map[string]any{"notOpened": request.Path})}
		default:
			// the client opens the page from this step's own result
			return callResult{model: pageNote(e.FollowAlong, link),
				client: jsonText(map[string]any{"url": link, "opened": e.FollowAlong})}
		}
	}
	nonce := state.Nonce
	// A read stops with the run (Stop, a closed connection, the time limit) and has a time limit of its own.
	readCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	if !e.deadline.IsZero() {
		var cancelDeadline context.CancelFunc
		readCtx, cancelDeadline = context.WithDeadline(readCtx, e.deadline)
		defer cancelDeadline()
	}
	value, err := e.Tools.Call(readCtx, name, input)
	switch {
	case err != nil && ctx.Err() != nil:
		return callResult{model: stoppedText, client: jsonText(map[string]any{"stopped": true})}
	case err != nil && readCtx.Err() != nil:
		return callError("Not run to the end: the read took too long.")
	case err != nil:
		return callError(wrapUntrusted(nonce, name, err.Error()))
	}
	// the server's card of this result, built from the result itself
	var card map[string]any
	decoded, decodeErr := decodeAny(value)
	if decodeErr == nil {
		cardCtx, cancelCard := context.WithTimeout(ctx, targetsTimeout)
		card = e.readCard(cardCtx, name, input, decoded)
		cancelCard()
	}
	result := success(nonce, name, value)
	if object, ok := decoded.(map[string]any); ok && name == "list_tasks" && object["totals"] != nil {
		// the counts first and whole tasks after them, so a long list never cuts the counts off
		result = withNote(successText(nonce, name, listModelText(object, modelResultLimit), value), totalsNote)
	}
	if def := e.Registry.get(name); def != nil && def.Label.Shows {
		if link, ok := pageURL(def.Label.Page, name, input, value, e.WorkspaceID); ok {
			result = withNote(result, e.navigate(state, messageID, link))
		}
	}
	return withCard(result, card)
}

// runChange runs an approved (or allowed) change. After a change the user approved on a card the page follows to
// what it changed; after one that ran without a card ("Allow in this chat") it does not: the step's link opens it.
func (e *Engine) runChange(ctx context.Context, state *ConversationState, messageID, callID, name string,
	input json.RawMessage, mode changeMode) callResult {
	keep := context.WithoutCancel(ctx)
	// what an undo would set back: the task as it is right before the update, read by the server
	var before map[string]any
	if name == "update_task" {
		readCtx, cancelRead := context.WithTimeout(keep, targetsTimeout)
		before, _ = e.lookup(readCtx, "get_task", map[string]any{"task_id": objectOf(input)["task_id"]}).(map[string]any)
		cancelRead()
	}
	// Saved before the effect: the approval is used up, and if the server stops during the write the model is told
	// it may or may not have happened (never "approve it again").
	state.Applying = callID
	if !e.Hooks.Checkpoint(keep, state) {
		state.Applying = ""
		return callError("Not run: the conversation could not be saved, so the change was not made. Try again.")
	}
	value, err := e.Tools.Call(keep, name, input)
	state.Applying = ""
	if mode == changeAllowed {
		// nothing moves the page for the rest of this message: a change made without a card could otherwise be
		// opened (and shown) by a later step the user did not see coming
		state.Turn.NoFollow = true
	}
	if err != nil {
		e.Hooks.AuditChange(keep, name, "failed")
		return callError(wrapUntrusted(state.Nonce, name, err.Error()))
	}
	state.Turn.Wrote = true
	e.Hooks.AuditChange(keep, name, "applied")
	decoded, _ := decodeAny(value)
	cardCtx, cancelCard := context.WithTimeout(ctx, targetsTimeout)
	card := e.changeCard(cardCtx, name, decoded)
	cancelCard()
	link, linked := "", false
	if def := e.Registry.get(name); def != nil {
		link, linked = pageURL(def.Label.Page, name, input, value, e.WorkspaceID)
	}
	entry := changeEntry(name, input, decoded, card, link)
	now := timestamp.Now().Int64()
	var record *UndoRecord
	if task, _ := decoded.(map[string]any); task != nil {
		switch {
		case name == "create_task":
			record = recordCreate(task, entry["key"], now)
		case name == "update_task" && before != nil:
			record = recordUpdate(input, before, task, entry["key"], now)
		}
	}
	switch {
	case record != nil:
		entry["undo"] = map[string]any{"id": record.ID, "state": string(UndoAvailable)}
		remember(state, *record)
	case name == "update_task":
		// the summary says why this one has no Undo
		entry["noUndo"] = noUndoReason(input)
	}
	state.Turn.Changes = append(state.Turn.Changes, entry)
	result := success(state.Nonce, name, value)
	if mode == changeCarded && linked {
		result = withNote(result, e.navigate(state, messageID, link))
	}
	return withCard(result, card)
}

func (e *Engine) announce(state *ConversationState, messageID, callID, name string, args json.RawMessage) {
	e.Out.toolCall(messageID, callID, name, args)
	if message := displayMessage(state, messageID); message != nil {
		calls, _ := message["toolCalls"].([]any)
		message["toolCalls"] = append(calls, toolCallEntry(callID, name, args))
	}
}

func (e *Engine) deliver(state *ConversationState, callID string, result callResult) Block {
	e.Out.toolResult(callID, result.client)
	state.Display = append(state.Display, toolDisplay(callID, result.client))
	return toolResult(callID, result.model, result.isError)
}

// navigate asks the client to open a page (it follows unless Follow along is off) and returns what the model should
// know about it: the truth, whether it was opened or the user has a link.
func (e *Engine) navigate(state *ConversationState, messageID, link string) string {
	if state.Turn.NoFollow {
		return "The app did not open this page: a change ran without an approval card in this message."
	}
	callID := newMessageID("nav")
	e.announce(state, messageID, callID, "navigate", json.RawMessage(jsonText(map[string]any{"url": link})))
	// opened false (Follow along off): the client shows the step as a link, not as done
	content := jsonText(map[string]any{"url": link, "opened": e.FollowAlong})
	e.Out.toolResult(callID, content)
	state.Display = append(state.Display, toolDisplay(callID, content))
	return pageNote(e.FollowAlong, link)
}

// say shows a message from Orbit itself (a limit, an error), not sent to the model.
func (e *Engine) say(state *ConversationState, text string) {
	messageID := newMessageID("msg")
	e.Out.textStart(messageID)
	e.Out.textContent(messageID, text)
	e.Out.textEnd(messageID)
	message := assistantDisplay(messageID)
	message["content"] = text
	state.Display = append(state.Display, message)
}

// summarize ends a message that made changes with their summary card: one line and link per change. It goes in
// messageID, or in a message of its own when the run stops early (a step or time limit, an error).
func (e *Engine) summarize(state *ConversationState, messageID string) {
	if len(state.Turn.Changes) == 0 {
		return
	}
	changes := state.Turn.Changes
	state.Turn.Changes = nil
	if messageID == "" {
		messageID = newMessageID("msg")
		state.Display = append(state.Display, assistantDisplay(messageID))
	}
	callID := newMessageID("summary")
	e.announce(state, messageID, callID, summaryTool, json.RawMessage("{}"))
	content := jsonText(map[string]any{"card": summaryCard(changes)})
	e.Out.toolResult(callID, content)
	state.Display = append(state.Display, toolDisplay(callID, content))
}

// finish ends the run; changes made in this message and not summed up yet get their summary first.
func (e *Engine) finish(state *ConversationState) Outcome {
	e.summarize(state, "")
	e.Out.runFinished(e.ThreadID, e.RunID, nil)
	return OutcomeFinished
}

var outsideMarkers = []string{"http://", "https://", "//", "www.", "<img", "![", "mermaid", "@{", "url("}

// plantsOutsideContent reports whether a change's text holds something that could load from outside once shown in
// Orbit (a link, an image or a diagram, which can carry data in its address): such a change always gets a card.
func plantsOutsideContent(input json.RawMessage) bool {
	value, err := decodeAny(input)
	if err != nil {
		return true
	}
	var walk func(any) bool
	walk = func(node any) bool {
		switch v := node.(type) {
		case string:
			lower := strings.ToLower(v)
			for _, marker := range outsideMarkers {
				if strings.Contains(lower, marker) {
					return true
				}
			}
		case []any:
			for _, item := range v {
				if walk(item) {
					return true
				}
			}
		case map[string]any:
			for key, item := range v {
				if walk(key) || walk(item) {
					return true
				}
			}
		}
		return false
	}
	return walk(value)
}

// pageNote is what the model is told about a page the app was asked to open: opened only when Follow along is on.
func pageNote(followAlong bool, link string) string {
	path, _, _ := strings.Cut(link, "?")
	if followAlong {
		return fmt.Sprintf("The app opened %s for the user (Follow along is on).", path)
	}
	return fmt.Sprintf("Not opened: Follow along is off (the user's choice, not an error), so their page stays where "+
		"it is. A 'go there' link to %s is shown to them: say the page is ready behind that link. Do not say you "+
		"opened it, and do not call it a failure.", path)
}

// withNote adds a note from Orbit itself after the (untrusted) tool output.
func withNote(result callResult, note string) callResult {
	result.model += "\n(Orbit: " + note + ")"
	return result
}

func displayMessage(state *ConversationState, messageID string) map[string]any {
	for i := len(state.Display) - 1; i >= 0; i-- {
		if state.Display[i]["id"] == messageID {
			return state.Display[i]
		}
	}
	return nil
}

func success(nonce, name string, value json.RawMessage) callResult {
	text := compactJSON(value)
	if len(value) == 0 {
		text = "null"
	}
	return successText(nonce, name, text, value)
}

// successText is a result whose model text is text (cut at the limit), and whose panel view is value.
func successText(nonce, name, text string, value json.RawMessage) callResult {
	if len(text) > modelResultLimit {
		cut := modelResultLimit
		for cut > 0 && !utf8Start(text[cut]) {
			cut--
		}
		text = text[:cut] + " …[truncated: ask for less, or page with a cursor]"
	}
	return callResult{model: wrapUntrusted(nonce, name, text), client: clientView(value)}
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// clientView is what the client gets of a result: the result itself when small, else its title, link and size.
func clientView(value json.RawMessage) string {
	text := compactJSON(value)
	if len(value) == 0 {
		text = "null"
	}
	if len(text) <= clientResultLimit {
		return text
	}
	compact := map[string]any{}
	decoded, _ := decodeAny(value)
	switch v := decoded.(type) {
	case map[string]any:
		for _, key := range []string{"id", "identifier", "title", "name", "url"} {
			if field, ok := v[key].(string); ok {
				compact[key] = truncateChars(field, 200)
			}
		}
		// the first list field, in key order
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if items, ok := v[key].([]any); ok {
				compact["summary"] = fmt.Sprintf("%d results", len(items))
				break
			}
		}
	case []any:
		compact["summary"] = fmt.Sprintf("%d results", len(v))
	}
	return jsonText(compact)
}

// retire closes a conversation the member switches away from (New chat, or continuing another one), and one left
// alone longer than idleWindow: the approval that waits expires for good (its call and the calls queued after it are
// answered as not done, so the transcript stays valid and the panel shows "Expired"), and every "Allow in this chat"
// is withdrawn, so continuing the conversation later asks again for each change. It reports whether the state changed.
func retire(state *ConversationState) bool {
	changed := len(state.AllowedTools) > 0
	state.AllowedTools = map[string]bool{}
	if pending := state.Pending; pending != nil {
		changed = true
		state.Pending = nil
		content := append(append([]Block{}, pending.Results...), toolResult(pending.ToolUseID, expiredText, false))
		for _, block := range pending.Queue {
			if block.Type == BlockToolUse {
				content = append(content, toolResult(block.ID, notRunText, false))
			}
		}
		state.Transcript = append(state.Transcript, userMessage(content))
		state.Display = append(state.Display, toolDisplay(pending.ToolUseID, jsonText(map[string]any{"expired": true})))
	}
	return changed
}

// repair gives every tool_use of the last assistant message a result, so a stopped run never leaves the transcript
// in a shape the provider refuses.
func repair(transcript []Message, applying string) []Message {
	position := -1
	for i := len(transcript) - 1; i >= 0; i-- {
		if transcript[i].Role == RoleAssistant {
			position = i
			break
		}
	}
	if position < 0 {
		return transcript
	}
	ids := []string{}
	for _, block := range transcript[position].Content {
		if block.Type == BlockToolUse {
			ids = append(ids, block.ID)
		}
	}
	if len(ids) == 0 {
		return transcript
	}
	if position+1 == len(transcript) {
		transcript = append(transcript, userMessage(nil))
	}
	next := &transcript[position+1]
	answered := map[string]bool{}
	for _, block := range next.Content {
		if block.Type == BlockToolResult {
			answered[block.ToolUseID] = true
		}
	}
	missing := []Block{}
	for _, callID := range ids {
		if answered[callID] {
			continue
		}
		text := stoppedText
		if callID == applying {
			text = uncertain
		}
		missing = append(missing, toolResult(callID, text, false))
	}
	// results go first in the message
	at := 0
	for at < len(next.Content) && next.Content[at].Type == BlockToolResult {
		at++
	}
	content := append([]Block{}, next.Content[:at]...)
	content = append(content, missing...)
	next.Content = append(content, next.Content[at:]...)
	return transcript
}

// gateRefusal is what the user is told when a limit stops a model request; empty when the gate is open.
func gateRefusal(gate Gate) string {
	switch gate {
	case GateOpen:
		return ""
	case GateRateLimited:
		return "You are sending requests faster than this workspace allows. Wait a minute and try again."
	case GateDailyCap:
		return "This workspace has used its Ask AI tokens for today. A workspace owner or admin can raise the " +
			"daily limit in Settings → AI."
	default:
		return limitsUnavailable
	}
}

func approvalMessage(name string, input json.RawMessage, targets []Target) string {
	args := objectOf(input)
	title := ""
	for _, key := range []string{"title", "name"} {
		if text, ok := args[key].(string); ok {
			title = " \"" + truncateChars(text, 80) + "\""
			break
		}
	}
	if title == "" && len(targets) > 0 {
		title = " " + truncateChars(targets[0].Value, 80)
	}
	return strings.ReplaceAll(name, "_", " ") + title + "?"
}

func providerErrorText(failure *ProviderError, model string) string {
	switch failure.Kind {
	case ErrInvalidKey:
		return "Anthropic refused this workspace's API key. A workspace admin can replace it in Settings → AI."
	case ErrForbidden:
		return fmt.Sprintf("This workspace's API key may not use %s. A workspace admin can pick another model in "+
			"Settings → AI.", model)
	case ErrRateLimited:
		return "Anthropic is rate limiting this workspace's API key. Try again in a minute."
	case ErrUnavailable:
		return "Anthropic is overloaded or unavailable right now. Try again shortly."
	case ErrBadRequest:
		return "Anthropic refused the request: " + failure.Detail
	case ErrNetwork:
		return "Orbit could not reach Anthropic. Try again shortly."
	case ErrProtocol:
		return "Anthropic's answer could not be read. Try again."
	default:
		return "Stopped."
	}
}
