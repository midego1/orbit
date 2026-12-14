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

// TaskCount is how many tasks of one project have one status.
type TaskCount struct {
	ProjectID string `json:"project_id"`
	StatusID  string `json:"status_id"`
	Count     int64  `json:"count"`
}

// CountAssistantTasks counts the tasks that a list_tasks call with args matches over all its pages, per project and
// status: Ask AI's exact totals. It is not an MCP tool: the same arguments and checks as list_tasks (the cursor and
// limit are ignored).
func (t *Tools) CountAssistantTasks(ctx context.Context, principal *apitokens.Principal,
	args map[string]json.RawMessage) ([]TaskCount, error) {
	api, err := t.calls.api.Authorize(ctx, principal, *requiredScope("list_tasks"), tokenapi.AssistantRequestID)
	if err != nil {
		return nil, err
	}
	filter := map[string]json.RawMessage{}
	for key, value := range args {
		if key != "cursor" && key != "limit" {
			filter[key] = value
		}
	}
	query, err := listTasksQuery(ctx, api, filter)
	if err != nil {
		return nil, err
	}
	counts, err := api.TaskCounts(ctx, query)
	if err != nil {
		return nil, err
	}
	out := make([]TaskCount, len(counts))
	for i, count := range counts {
		out[i] = TaskCount{ProjectID: count.ProjectID.String(), StatusID: count.StatusID.String(), Count: count.Count}
	}
	return out, nil
}
