package assistant

// AG-UI 1.0 events (the wire format between the run loop and the client, over SSE) and the AG-UI messages of a
// conversation, which a reload hands back to the client.

import (
	"bytes"
	"encoding/json"

	"github.com/coollabsio/orbit/server/internal/platform/jsonx"
)

// Event is one AG-UI event.
type Event = map[string]any

// Emitter sends AG-UI events to the open SSE response. A send after the browser went away is dropped; the run
// notices through its context.
type Emitter struct {
	Send func(Event)
	// AfterStart is a CUSTOM event sent once, right after RUN_STARTED (AG-UI wants that event first).
	AfterStart Event
}

func (e *Emitter) emit(event Event) {
	if e != nil && e.Send != nil {
		e.Send(event)
	}
}

func (e *Emitter) runStarted(threadID, runID string) {
	e.emit(Event{"type": "RUN_STARTED", "threadId": threadID, "runId": runID})
	if e != nil && e.AfterStart != nil {
		after := e.AfterStart
		e.AfterStart = nil
		e.emit(after)
	}
}

func (e *Emitter) runFinished(threadID, runID string, outcome map[string]any) {
	event := Event{"type": "RUN_FINISHED", "threadId": threadID, "runId": runID}
	if outcome != nil {
		event["outcome"] = outcome
	}
	e.emit(event)
}

func (e *Emitter) runError(message, code string) {
	e.emit(Event{"type": "RUN_ERROR", "message": message, "code": code})
}

func (e *Emitter) textStart(messageID string) {
	e.emit(Event{"type": "TEXT_MESSAGE_START", "messageId": messageID, "role": "assistant"})
}

func (e *Emitter) textContent(messageID, delta string) {
	if delta == "" {
		return
	}
	e.emit(Event{"type": "TEXT_MESSAGE_CONTENT", "messageId": messageID, "delta": delta})
}

func (e *Emitter) textEnd(messageID string) {
	e.emit(Event{"type": "TEXT_MESSAGE_END", "messageId": messageID})
}

// toolCall is a whole tool call: start, its arguments, end.
func (e *Emitter) toolCall(messageID, callID, name string, args json.RawMessage) {
	e.emit(Event{"type": "TOOL_CALL_START", "toolCallId": callID, "toolCallName": name, "parentMessageId": messageID})
	e.emit(Event{"type": "TOOL_CALL_ARGS", "toolCallId": callID, "delta": compactJSON(args)})
	e.emit(Event{"type": "TOOL_CALL_END", "toolCallId": callID})
}

func (e *Emitter) toolResult(callID, content string) {
	e.emit(Event{"type": "TOOL_CALL_RESULT", "messageId": "tool-" + callID, "toolCallId": callID, "content": content,
		"role": "tool"})
}

// approvalInterrupt pauses a run for the user's approval of one tool call.
func approvalInterrupt(interruptID, callID, message, expiresAtISO string, metadata map[string]any) map[string]any {
	return map[string]any{
		"id":         interruptID,
		"reason":     "tool_call",
		"toolCallId": callID,
		"message":    message,
		"expiresAt":  expiresAtISO,
		"responseSchema": map[string]any{
			"type":       "object",
			"properties": map[string]any{"approved": map[string]any{"type": "boolean"}, "reason": map[string]any{"type": "string"}},
			"required":   []string{"approved"},
		},
		"metadata": metadata,
	}
}

// AG-UI transcript messages, as the client's runtime rebuilds them after a reload.

func userDisplay(messageID, text string) map[string]any {
	return map[string]any{"id": messageID, "role": "user", "content": text}
}

func assistantDisplay(messageID string) map[string]any {
	return map[string]any{"id": messageID, "role": "assistant", "content": "", "toolCalls": []any{}}
}

func toolDisplay(callID, content string) map[string]any {
	return map[string]any{"id": "tool-" + callID, "role": "tool", "toolCallId": callID, "content": content}
}

func toolCallEntry(callID, name string, args json.RawMessage) map[string]any {
	return map[string]any{"id": callID, "type": "function",
		"function": map[string]any{"name": name, "arguments": compactJSON(args)}}
}

// compactJSON is a JSON value as compact text, numbers as written ({} for nothing).
func compactJSON(value json.RawMessage) string {
	var out bytes.Buffer
	if len(value) == 0 || json.Compact(&out, value) != nil {
		return "{}"
	}
	return out.String()
}

// decodeAny decodes JSON with numbers kept as written (json.Number), so encoding it again changes nothing.
func decodeAny(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func jsonText(value any) string {
	encoded, err := jsonx.Marshal(value)
	if err != nil {
		return "null"
	}
	return string(encoded)
}
