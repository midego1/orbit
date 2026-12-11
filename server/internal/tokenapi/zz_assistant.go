package tokenapi

import "github.com/coollabsio/orbit/server/internal/tasks"

// AssistantRequestID is the audit request_id of Ask AI (internal/assistant), which runs the MCP tools in-process as
// the signed-in member. Its task writes are attributed to the member with via: "assistant" (tasks.WithAssistant).
const AssistantRequestID = "assistant"

// viaAssistant marks the store's writes as Ask AI's when the call came from it.
func (a *Authorized) viaAssistant(store *tasks.Store) *tasks.Store {
	if a.requestID == AssistantRequestID {
		return store.WithAssistant()
	}
	return store
}
