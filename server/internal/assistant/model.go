// Package assistant is Ask AI: the in-app assistant. A real model (Anthropic, with the workspace's own API key or
// the server's) acts as the signed-in member through the MCP tools, in-process, while the user watches.
//
//   - registry.go: the tools, their risk and the page that shows their result.
//   - model.go, anthropic.go: the provider interface and the Anthropic Messages streaming client.
//   - engine.go: the run loop (approvals, limits, stopping); prompt.go: what the model is told.
//   - store.go: conversations, kept for a few hours; settings.go: the sealed key, usage, rate limit.
//   - agui.go: the AG-UI 1.0 events the client reads over SSE; routes.go: the HTTP routes.
//
// docs/assistant.md describes the behavior.
package assistant

import (
	"context"
	"encoding/json"
	"fmt"
)

// Role is the author of a transcript message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// The block types of the transcript.
const (
	BlockText       = "text"
	BlockToolUse    = "tool_use"
	BlockToolResult = "tool_result"
	// BlockOpaque is a provider's own block, sent back unchanged on the next request (a thinking block with its
	// signature, a fallback marker). Never shown to the user.
	BlockOpaque = "opaque"
)

// Block is one content block of a transcript message, in a provider-neutral form.
//
// A tool_use block's Input is nil when the model sent arguments that are not a JSON object (cut off or malformed);
// Raw keeps what arrived so the model can be told.
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Raw       string          `json:"raw,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Provider  string          `json:"provider,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
}

func textBlock(text string) Block { return Block{Type: BlockText, Text: text} }

func toolResult(toolUseID, content string, isError bool) Block {
	return Block{Type: BlockToolResult, ToolUseID: toolUseID, Content: content, IsError: isError}
}

// Message is one transcript message.
type Message struct {
	Role    Role    `json:"role"`
	Content []Block `json:"content"`
}

func userMessage(content []Block) Message {
	if content == nil {
		content = []Block{}
	}
	return Message{Role: RoleUser, Content: content}
}

// ToolSpec is a tool as the model sees it.
type ToolSpec struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// ModelRequest is one model turn's request.
type ModelRequest struct {
	Model string
	// System is stable for the whole conversation, so the provider can cache it.
	System    string
	Messages  []Message
	Tools     []ToolSpec
	MaxTokens int64
}

// EstimatedInputTokens is a rough input size in tokens (four bytes a token), reserved against the daily limit
// before the request.
func (r *ModelRequest) EstimatedInputTokens() int64 {
	messages, _ := json.Marshal(r.Messages)
	size := len(messages) + len(r.System)
	for _, tool := range r.Tools {
		size += len(tool.Name) + len(tool.Description) + len(tool.InputSchema)
	}
	return int64(size / 4)
}

// The stop reasons a turn can end with; anything else (pause_turn, stop_sequence, a value added later) is kept as
// sent.
const (
	StopEndTurn   = "end_turn"
	StopToolUse   = "tool_use"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
)

// Usage is the token usage of one request, as the provider reported it.
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

// ModelTurn is one finished model turn.
type ModelTurn struct {
	Content []Block
	Stop    string
	// RefusalCategory is the category of a refusal, when the provider gave one.
	RefusalCategory string
	Usage           Usage
	// Model is the model that answered (a fallback model when the provider switched).
	Model string
}

// Delta is what the run loop shows while a turn streams: a piece of text, or the token usage so far (from the first
// event on: what a stopped or broken turn still cost).
type Delta struct {
	Text  string
	Usage *Usage
}

// ErrorKind classifies a provider error.
type ErrorKind int

const (
	// ErrInvalidKey: the API key was refused.
	ErrInvalidKey ErrorKind = iota + 1
	// ErrForbidden: the API key may not use this model or feature.
	ErrForbidden
	// ErrRateLimited: the provider is rate limiting this key.
	ErrRateLimited
	// ErrUnavailable: the provider is overloaded or failing.
	ErrUnavailable
	// ErrBadRequest: the provider refused the request.
	ErrBadRequest
	// ErrNetwork: the provider could not be reached.
	ErrNetwork
	// ErrProtocol: the provider sent an answer that could not be read.
	ErrProtocol
	// ErrCancelled: stopped (Stop, a closed tab, the time limit).
	ErrCancelled
)

// ProviderError is a failed model request. Detail never contains the API key.
type ProviderError struct {
	Kind   ErrorKind
	Detail string
	// Streamed: the error ended a stream that had started, so the request may be billed.
	Streamed bool
}

func (e *ProviderError) Error() string {
	switch e.Kind {
	case ErrInvalidKey:
		return "the API key was refused"
	case ErrForbidden:
		return "the API key may not use this model or feature"
	case ErrRateLimited:
		return "the provider is rate limiting this key"
	case ErrUnavailable:
		return "the provider is overloaded or failing"
	case ErrBadRequest:
		return fmt.Sprintf("the provider refused the request: %s", e.Detail)
	case ErrNetwork:
		return "the provider could not be reached"
	case ErrProtocol:
		return fmt.Sprintf("the provider sent an answer that could not be read: %s", e.Detail)
	default:
		return "stopped"
	}
}

// MayBeBilled reports whether the provider may have billed the request although no usage arrived (it was cut off
// after it was sent, or an error event ended a stream that had started). A refusal by status (bad key, rate limit,
// bad request) is not billed.
func (e *ProviderError) MayBeBilled() bool {
	return e.Kind == ErrCancelled || e.Kind == ErrNetwork || e.Kind == ErrProtocol || e.Streamed
}

func providerError(kind ErrorKind, detail string) *ProviderError {
	return &ProviderError{Kind: kind, Detail: detail}
}

// Provider is a model provider. Turn streams one model turn: deltas get the text and usage while it runs, and the
// finished turn comes back. It stops promptly when ctx ends (an ErrCancelled error).
type Provider interface {
	Turn(ctx context.Context, request *ModelRequest, deltas func(Delta)) (*ModelTurn, *ProviderError)
}
