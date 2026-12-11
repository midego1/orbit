package tasks

import "github.com/coollabsio/orbit/server/internal/platform/id"

// WithAssistant marks the writes as made by Ask AI (internal/assistant) for the signed-in member: their audit rows
// name the member and carry via: "assistant" instead of a token.
func (s *Store) WithAssistant() *Store {
	c := *s
	c.viaAssistant = true
	return &c
}

func assistantAttribution(actorID id.ID, metadata map[string]any) (*id.ID, map[string]any) {
	attributed := make(map[string]any, len(metadata)+1)
	for key, value := range metadata {
		attributed[key] = value
	}
	attributed["via"] = "assistant"
	return &actorID, attributed
}
