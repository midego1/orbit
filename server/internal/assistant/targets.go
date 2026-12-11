package assistant

// Approval targets: what an approval card names before the user decides. A change's arguments are often only ids (the
// task, doc, version or member it acts on), and a UUID tells the user nothing: a prompt-injected "add <someone> to the
// project" would look like any other. When a run pauses for an approval, the server looks each target up as the member
// (through the same tools, so the member sees only what they may see) and the card shows "LCH-12 Ship it" or
// "Ana <ana@example.com>" first. The arguments that run stay the stored ones; the targets only describe them.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
)

// Target is one thing a change acts on, named for the user.
type Target struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// maxTargetLookups bounds the lookups of one approval card.
const maxTargetLookups = 20

type targetKind int

const (
	targetTask targetKind = iota + 1
	targetDoc
	targetMember
	targetProject
	targetTeamspace
	targetDatabase
	targetVersion
	targetComment
)

type targetArg struct {
	key   string
	label string
	kind  targetKind
	list  bool
}

// targetArgs are the arguments of tool that name what it acts on, in the order the card shows them.
func targetArgs(tool string) []targetArg {
	args := []targetArg{
		{key: "task_id", label: "Task", kind: targetTask},
		{key: "comment_id", label: "Comment", kind: targetComment},
		{key: "other_task_id", label: "Other task", kind: targetTask},
		{key: "parent_task_id", label: "Parent task", kind: targetTask},
		{key: "duplicate_of_id", label: "Duplicate of", kind: targetTask},
		{key: "page_id", label: "Doc", kind: targetDoc},
		{key: "version_id", label: "Version", kind: targetVersion},
		{key: "user_id", label: "Member", kind: targetMember},
		{key: "assignee_ids", label: "Assignees", kind: targetMember, list: true},
		{key: "project_id", label: "Project", kind: targetProject},
		{key: "teamspace_id", label: "Teamspace", kind: targetTeamspace},
		{key: "database_id", label: "Database", kind: targetDatabase},
	}
	// a doc's parent is a doc
	if strings.Contains(tool, "doc") {
		args = append(args, targetArg{key: "parent_id", label: "New parent", kind: targetDoc})
	}
	return args
}

// targetResolver looks up the targets of one run's approvals as its member.
type targetResolver struct {
	tools       ToolRunner
	database    *db.Database
	workspaceID id.ID
	// lists read once per card
	projects, teamspaces map[string]string
	lookups              int
}

func newTargetResolver(tools ToolRunner, database *db.Database, workspaceID id.ID) func(context.Context, string,
	json.RawMessage) []Target {
	return func(ctx context.Context, tool string, input json.RawMessage) []Target {
		r := &targetResolver{tools: tools, database: database, workspaceID: workspaceID}
		return r.targets(ctx, tool, input)
	}
}

func (r *targetResolver) targets(ctx context.Context, tool string, input json.RawMessage) []Target {
	args := objectOf(input)
	out := []Target{}
	for _, arg := range targetArgs(tool) {
		value, present := args[arg.key]
		if !present || value == nil {
			continue
		}
		var ids []string
		if arg.list {
			list, _ := value.([]any)
			for _, item := range list {
				if text, ok := item.(string); ok {
					ids = append(ids, text)
				}
			}
			if len(ids) == 0 {
				continue
			}
		} else if text, ok := value.(string); ok && text != "" {
			ids = []string{text}
		} else {
			continue
		}
		names := make([]string, 0, len(ids))
		for _, target := range ids {
			names = append(names, r.name(ctx, arg.kind, target, args, tool))
		}
		out = append(out, Target{Label: arg.label, Value: strings.Join(names, ", ")})
	}
	// bulk_update_tasks: every task it changes
	if updates, ok := args["updates"].([]any); ok {
		names := []string{}
		for _, update := range updates {
			item, _ := update.(map[string]any)
			if taskID, ok := item["task_id"].(string); ok {
				names = append(names, r.name(ctx, targetTask, taskID, args, tool))
			}
		}
		if len(names) > 0 {
			out = append(out, Target{Label: fmt.Sprintf("Tasks (%d)", len(names)), Value: strings.Join(names, "\n")})
		}
	}
	return out
}

// name is the target's name, or a note that says it could not be found (with its id, so nothing is hidden).
func (r *targetResolver) name(ctx context.Context, kind targetKind, target string, args map[string]any,
	tool string) string {
	if r.lookups >= maxTargetLookups {
		return target
	}
	r.lookups++
	notFound := "Not found or not visible to you: " + target
	switch kind {
	case targetTask:
		for _, read := range []string{"get_task", "get_trashed_task"} {
			if task := r.read(ctx, read, map[string]any{"task_id": target}); task != nil {
				return joinNonEmpty(" ", stringOf(task, "identifier"), quoted(stringOf(task, "title")))
			}
		}
	case targetDoc:
		if doc := r.read(ctx, "get_doc", map[string]any{"page_id": target}); doc != nil {
			return quoted(titleOf(doc))
		}
		if trash := r.read(ctx, "list_doc_trash", map[string]any{}); trash != nil {
			if item := findItem(trash, target); item != nil {
				return quoted(titleOf(item)) + " (in the trash)"
			}
		}
	case targetVersion:
		page, _ := args["page_id"].(string)
		if version := r.read(ctx, "get_doc_version", map[string]any{"page_id": page, "version_id": target}); version != nil {
			saved := stringOf(version, "created_at")
			if at, err := time.Parse(time.RFC3339Nano, saved); err == nil {
				saved = at.UTC().Format("2006-01-02 15:04") + " UTC"
			}
			return joinNonEmpty(" ", "Saved "+saved, quoted(stringOf(version, "title")))
		}
	case targetMember:
		if member, ok := r.member(ctx, target); ok {
			return member
		}
		return "Not a member of this workspace: " + target
	case targetComment:
		// a doc comment: found in its doc's threads
		if pageID, _ := args["page_id"].(string); pageID != "" {
			if comment := findDocComment(r.read(ctx, "list_doc_comments", map[string]any{"page_id": pageID}),
				target); comment != nil {
				author, _ := comment["author"].(map[string]any)
				return joinNonEmpty(": ", stringOf(author, "name"),
					quoted(truncateChars(strings.TrimSpace(stringOf(comment, "body")), 120)))
			}
			break
		}
		taskID, _ := args["task_id"].(string)
		if comments := r.read(ctx, "list_comments", map[string]any{"task_id": taskID}); comments != nil {
			if comment := findItem(comments, target); comment != nil {
				author, _ := r.member(ctx, stringOf(comment, "author_id"))
				return joinNonEmpty(": ", author, quoted(truncateChars(strings.TrimSpace(stringOf(comment, "body")), 120)))
			}
		}
	case targetProject:
		if r.projects == nil {
			r.projects = namesOf(r.read(ctx, "list_projects", map[string]any{}), "name")
		}
		if name, ok := r.projects[target]; ok {
			return quoted(name)
		}
		if strings.HasPrefix(tool, "restore_") {
			if project := r.read(ctx, "get_trashed_project", map[string]any{"project_id": target}); project != nil {
				return quoted(stringOf(project, "name")) + " (in the trash)"
			}
		}
	case targetTeamspace:
		if r.teamspaces == nil {
			r.teamspaces = namesOf(r.read(ctx, "list_teamspaces", map[string]any{}), "name")
		}
		if name, ok := r.teamspaces[target]; ok {
			return quoted(name)
		}
	case targetDatabase:
		if database := r.read(ctx, "get_database", map[string]any{"database_id": target}); database != nil {
			return quoted(titleOf(database))
		}
	}
	return notFound
}

// read calls a read tool as the member; nil when it failed (not found, not visible).
func (r *targetResolver) read(ctx context.Context, tool string, args map[string]any) map[string]any {
	encoded, err := json.Marshal(args)
	if err != nil {
		return nil
	}
	value, err := r.tools.Call(ctx, tool, encoded)
	if err != nil {
		return nil
	}
	var object map[string]any
	if json.Unmarshal(value, &object) != nil {
		return nil
	}
	return object
}

// member is a member of the run's workspace as "Name <email>" (members see each other's email on the members page);
// false for anyone else.
func (r *targetResolver) member(ctx context.Context, userID string) (string, bool) {
	parsed, err := id.Parse(userID)
	if err != nil {
		return "", false
	}
	var name, email string
	if err := r.database.Pool().QueryRowContext(ctx, "SELECT u.display_name, u.email FROM memberships m JOIN users u "+
		"ON u.id = m.user_id WHERE m.workspace_id = $1 AND m.user_id = $2", r.workspaceID, parsed).Scan(&name,
		&email); err != nil {
		return "", false
	}
	if name == "" || name == email {
		return email, true
	}
	return name + " <" + email + ">", true
}

func stringOf(object map[string]any, key string) string {
	text, _ := object[key].(string)
	return text
}

func titleOf(object map[string]any) string {
	if title := stringOf(object, "title"); title != "" {
		return title
	}
	return "Untitled"
}

func quoted(text string) string {
	if text == "" {
		return ""
	}
	return "“" + truncateChars(text, 120) + "”"
}

func joinNonEmpty(separator string, parts ...string) string {
	kept := []string{}
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, separator)
}

// findItem is the item of a list result ({"items": [...]}) with the id.
func findItem(list map[string]any, target string) map[string]any {
	items, _ := list["items"].([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if object != nil && stringOf(object, "id") == target {
			return object
		}
	}
	return nil
}

// findDocComment is the comment target in list_doc_comments' threads; nil when absent or deleted.
func findDocComment(list map[string]any, target string) map[string]any {
	threads, _ := list["threads"].([]any)
	for _, thread := range threads {
		object, _ := thread.(map[string]any)
		comments, _ := object["comments"].([]any)
		for _, comment := range comments {
			found, _ := comment.(map[string]any)
			if found != nil && stringOf(found, "id") == target && found["deleted"] != true {
				return found
			}
		}
	}
	return nil
}

// namesOf is a list result's items by id: their key field.
func namesOf(list map[string]any, key string) map[string]string {
	out := map[string]string{}
	items, _ := list["items"].([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if object != nil {
			out[stringOf(object, "id")] = stringOf(object, key)
		}
	}
	return out
}
