package mcp

import (
	"context"
	"encoding/json"

	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/tokenapi"
)

// Ask AI (internal/assistant) runs the same tools in-process, as the signed-in member, without the transport.

// Definition is one tool as tools/list shows it: its name and the tools/list item (description, inputSchema,
// annotations). It is the source of Ask AI's registry.
type Definition struct {
	Name string
	Tool json.RawMessage
}

// Definitions is every MCP tool, in the order of tools/list.
func Definitions() []Definition {
	out := make([]Definition, 0, len(definitions))
	for _, def := range definitions {
		out = append(out, Definition{Name: def.name, Tool: def.raw})
	}
	return out
}

// CallAssistant runs one tool for principal. Writes are audited with request_id assistant. The result is the
// CallToolResult JSON object, or a protocol error (bad arguments, an unknown tool).
func (t *Tools) CallAssistant(ctx context.Context, principal *apitokens.Principal, name string,
	args map[string]json.RawMessage) (json.RawMessage, *RPCError) {
	if args == nil {
		args = map[string]json.RawMessage{}
	}
	return t.calls.executeAs(ctx, []*apitokens.Principal{principal}, name, args, tokenapi.AssistantRequestID)
}
