package assistant

// Mentions: the tasks, projects, docs and people a member names with "@" in a message. The panel sends only kinds and
// ids (context entry "mentions"); each is read again here through the same tools the model uses, as the member, so an
// id they cannot see (or that does not exist) is dropped and every name the model gets comes from Orbit, never from
// the client. The model gets them marked as untrusted data (names are user content).
//
// The token the panel sends is only the "@label" text in the member's own message: it is kept for the panel to show
// that text as a chip, and only when the message contains it as a whole mention.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// maxMentions is the most mentions a message carries; the panel sends no more either.
	maxMentions     = 10
	maxMentionToken = 80
	// mentionResolveTime is how long the reads of a message's mentions may take before the message goes without them.
	mentionResolveTime = 10 * time.Second
)

var mentionKinds = map[string]bool{"task": true, "project": true, "doc": true, "person": true}

// MentionRequest is a mention as the panel sent it: nothing in it is trusted yet.
type MentionRequest struct {
	Kind string
	ID   string
	// Token is the "@label" text of the message, or empty when the message does not contain it.
	Token string
}

// Mention is a mention the member may see, with Orbit's own names for it.
type Mention struct {
	Kind string
	ID   string
	// Key is a task's identifier (ENG-12) or a project's key.
	Key   string
	Name  string
	Token string
}

// parseMentions is the mentions of a run's context value (a JSON array, or a string that holds one), checked for shape
// only: known kinds, id-like ids, once each, at most maxMentions.
func parseMentions(raw json.RawMessage, text string) []MentionRequest {
	var list []map[string]any
	var encoded string
	if json.Unmarshal(raw, &encoded) == nil {
		raw = json.RawMessage(encoded)
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := []MentionRequest{}
	for _, item := range list {
		kind, _ := item["kind"].(string)
		mentionID, _ := item["id"].(string)
		if !mentionKinds[kind] || !isPathID(mentionID) {
			continue
		}
		duplicate := false
		for _, other := range out {
			duplicate = duplicate || (other.Kind == kind && other.ID == mentionID)
		}
		if duplicate {
			continue
		}
		token, _ := item["token"].(string)
		if token == "" || utf8.RuneCountInString(token) > maxMentionToken || strings.IndexFunc(token, unicode.IsControl) >= 0 ||
			!namesMention(text, token) {
			token = ""
		}
		out = append(out, MentionRequest{Kind: kind, ID: mentionID, Token: token})
		if len(out) == maxMentions {
			break
		}
	}
	return out
}

// namesMention reports whether text holds "@token" as a whole mention (after the start or a space; before a space, the
// end or a punctuation mark), as the panel finds it: "@ENG-1" is not in "@ENG-12".
func namesMention(text, token string) bool {
	needle := "@" + token
	for from := 0; ; {
		at := strings.Index(text[from:], needle)
		if at < 0 {
			return false
		}
		at += from
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, _ := utf8.DecodeRuneInString(text[at+len(needle):])
		startOK := at == 0 || unicode.IsSpace(before)
		endOK := at+len(needle) == len(text) || unicode.IsSpace(after) || strings.ContainsRune(".,!?;:)]}\"'", after)
		if startOK && endOK {
			return true
		}
		from = at + 1
	}
}

// resolveMentions reads every mention again as the member: the server's own reads (Lookup), not steps of the
// conversation. One that fails (not found, not visible, a tool error) is left out, and counted in dropped, so the
// member and the model are told. Stop ends the reads, and after mentionResolveTime the message goes without the rest.
func (e *Engine) resolveMentions(ctx context.Context, requested []MentionRequest) (resolved []Mention, dropped int) {
	if len(requested) == 0 {
		return nil, 0
	}
	ctx, cancel := context.WithTimeout(ctx, mentionResolveTime)
	defer cancel()
	out := []Mention{}
	for _, mention := range requested {
		if ctx.Err() != nil {
			return nil, len(requested)
		}
		var key, name string
		found := false
		switch mention.Kind {
		case "task":
			// the id the member sent must be the task's own (an identifier would also resolve)
			if task, ok := e.lookup(ctx, "get_task", map[string]any{"task_id": mention.ID}).(map[string]any); ok &&
				task["id"] == mention.ID {
				key, name, found = cardText(task["identifier"]), cardText(task["title"]), true
			}
		case "doc":
			if doc, ok := e.lookup(ctx, "get_doc", map[string]any{"page_id": mention.ID}).(map[string]any); ok &&
				doc["id"] == mention.ID {
				name, found = cardText(doc["title"]), true
			}
		case "project":
			e.loadProjects(ctx)
			if project, ok := e.names.projects[mention.ID]; ok {
				key, name, found = project.key, project.name, true
			}
		case "person":
			e.loadMembers(ctx)
			if member, ok := e.names.members[mention.ID]; ok {
				name, found = member, true
			}
		}
		if !found {
			dropped++
			continue
		}
		if name == "" {
			name = "Untitled"
		}
		out = append(out, Mention{Kind: mention.Kind, ID: mention.ID, Key: key, Name: name, Token: mention.Token})
	}
	if ctx.Err() != nil {
		return nil, len(requested)
	}
	return out, dropped
}

// mentionsDroppedText tells the model that some of the message's mentions were left out, without naming them.
func mentionsDroppedText(dropped int) string {
	what, it, was := "1 item the user named with @ was", "it", "it was"
	if dropped > 1 {
		what, it, was = fmt.Sprintf("%d items the user named with @ were", dropped), "them", "they were"
	}
	return fmt.Sprintf("<mentions-dropped>%s not accessible with the user's access (missing, or not visible to "+
		"them), so Orbit left %s out. Do not guess what %s; if it matters, say you could not open %s."+
		"</mentions-dropped>", what, it, was, it)
}

// jsonString is text as a JSON string: quotes and line breaks stay inside it.
func jsonString(text string) string {
	encoded, _ := json.Marshal(text)
	return string(encoded)
}

// mentionsText is what the model reads before the message: one line per mention, as untrusted data; "" for none.
func mentionsText(nonce string, mentions []Mention) string {
	if len(mentions) == 0 {
		return ""
	}
	lines := make([]string, 0, len(mentions))
	for _, mention := range mentions {
		// names and keys as JSON strings: quotes and line breaks stay inside them
		name := jsonString(mention.Name)
		switch {
		case mention.Kind == "task" && mention.Key != "":
			lines = append(lines, fmt.Sprintf("- task %s %s (task id %s)", jsonString(mention.Key), name, mention.ID))
		case mention.Kind == "project" && mention.Key != "":
			lines = append(lines, fmt.Sprintf("- project %s, key %s (project id %s)", name, jsonString(mention.Key), mention.ID))
		case mention.Kind == "person":
			lines = append(lines, fmt.Sprintf("- person %s (user id %s)", name, mention.ID))
		default:
			lines = append(lines, fmt.Sprintf("- %s %s (%s id %s)", mention.Kind, name, mention.Kind, mention.ID))
		}
	}
	return "<mentions>The user's message names these items with @. Orbit looked them up with the user's access; use " +
		"the ids with the tools to read more.\n" + wrapUntrusted(nonce, "mentions", strings.Join(lines, "\n")) +
		"</mentions>"
}

// mentionsDisplay is what the stored message keeps for the panel: the kind and the "@label" text of each mention that
// is in the message.
func mentionsDisplay(mentions []Mention) []any {
	out := []any{}
	for _, mention := range mentions {
		if mention.Token != "" {
			out = append(out, map[string]any{"kind": mention.Kind, "token": mention.Token})
		}
	}
	return out
}
