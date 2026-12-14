package assistant

// The tool registry: every MCP tool (mcp.Definitions, the same definitions external clients get) with the labels Ask
// AI needs: its risk, whether the assistant may use it, the page that shows its result, and whether following along
// opens that page after a read.
//
// Ask AI acts as the signed-in member with a narrower set than MCP: no delete, trash or purge tools, no removal of
// members, and nothing that sends anything outside the workspace (every mail tool stays hidden).

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/coollabsio/orbit/server/internal/mcp"
	"github.com/coollabsio/orbit/server/internal/platform/id"
)

// Risk is how a tool call is gated.
type Risk string

const (
	// RiskRead runs at once.
	RiskRead Risk = "read"
	// RiskWrite waits for the user's approval; the user may allow it for the rest of the conversation.
	RiskWrite Risk = "write"
	// RiskDangerous overwrites, replaces or moves content: it always waits for approval.
	RiskDangerous Risk = "dangerous"
)

// Exposure is whether and when the model gets a tool.
type Exposure int

const (
	// Core tools are in every request.
	Core Exposure = iota + 1
	// Loadable tools are listed by load_tools and in the requests after the model loads them.
	Loadable
	// Hidden tools are not available to the assistant.
	Hidden
)

// PageKind is the page that shows a tool's result. Ids come from the result (its url, then its id) or the arguments.
type PageKind int

const (
	// PageNone: the tool's result has no page of its own.
	PageNone PageKind = iota
	PageFixed
	PageTask
	PageTrashedTask
	PageDoc
	PageDatabase
	// PageProjectSettings is /tasks/projects/:id/settings/<section>.
	PageProjectSettings
	PageChat
)

// Page is a PageKind with its path (PageFixed) or section (PageProjectSettings).
type Page struct {
	Kind PageKind
	Path string
}

// Label is what Ask AI knows about a tool beyond its MCP definition.
type Label struct {
	Risk     Risk
	Exposure Exposure
	Page     Page
	// Shows: a read that shows one thing (a task, a doc). Following along opens its page.
	Shows bool
	// FreeText: a change with free text that Orbit shows as Markdown or HTML somewhere (a comment, a description, a
	// doc, a database cell, a file). It always gets an approval card, never "Allow in this chat". Derived from the
	// schema.
	FreeText bool
}

// richTextArgs are arguments whose text Orbit renders as Markdown or HTML (comments, descriptions, docs, database
// cells, files): content the assistant writes there could load something from outside wherever it is shown later.
var richTextArgs = []string{
	"description", "markdown", "body", "text", "content", "values", "message", "quote",
	// a database property's config: a button can hold an open_url action
	"config",
	// a file's bytes (an HTML or SVG file can load from outside once opened)
	"content_base64",
	// a saved view's state, a formula: structured, but free enough to hold an address
	"state", "formula",
}

// plainArgs are string arguments shown as plain text or structured (ids, names, titles, enums, dates, colors,
// filters). A string argument of a change tool must be in one of the two lists (a registry test checks it).
var plainArgs = []string{
	// ids
	"after_row_id", "assignee_ids", "comment_id", "cycle_id", "database_id", "duplicate_of_id", "entry_id", "field_id",
	"field_ids", "from_row_id", "from_view_id", "host_page_id", "id", "label_id", "label_ids", "link_id",
	"mentioned_user_ids", "milestone_id", "notification_id", "other_task_id", "page_id", "parent_id", "parent_task_id",
	"project_id", "row_id", "status_id", "task_id", "teamspace_id", "template_id", "thread_id", "user_id",
	"version_id", "view_id", "view_ids",
	// names, enums and dates
	"base", "category", "color", "due_at", "due_start_at", "ends_at", "filename", "frequency", "icon", "key", "kind",
	"name", "note", "priority", "property", "starts_at", "target_at", "title", "type", "visibility", "weekdays",
	"worked_on",
	// structured: a view's columns, filter, grouping and sorts, a task field's value
	"columns", "filter", "group_by", "sorts", "value",
}

// The page kinds, short.
var (
	noPage        = Page{Kind: PageNone}
	taskPage      = Page{Kind: PageTask}
	trashedTask   = Page{Kind: PageTrashedTask}
	docPage       = Page{Kind: PageDoc}
	databasePage  = Page{Kind: PageDatabase}
	chatPage      = Page{Kind: PageChat}
	tasksPage     = fixed("/tasks")
	docsPage      = fixed("/docs")
	tasksTrash    = fixed("/tasks-trash")
	docsTrash     = fixed("/docs/trash")
	viewsPage     = fixed("/views")
	activityPage  = fixed("/activity")
	membersPage   = fixed("/settings/members")
	taskFieldPage = fixed("/settings/task-fields")
)

func fixed(path string) Page              { return Page{Kind: PageFixed, Path: path} }
func projectSettings(section string) Page { return Page{Kind: PageProjectSettings, Path: section} }

func label(risk Risk, exposure Exposure, page Page, shows bool) Label {
	return Label{Risk: risk, Exposure: exposure, Page: page, Shows: shows}
}

// labelOf is the labels of an MCP tool, or false for a tool this table does not know yet (a test keeps the table
// complete). There is deliberately no catch-all.
func labelOf(name string) (Label, bool) {
	r, w, d := RiskRead, RiskWrite, RiskDangerous
	switch name {
	// reads in every request
	case "get_me":
		return label(r, Core, noPage, false), true
	case "list_projects", "list_tasks":
		return label(r, Core, tasksPage, false), true
	case "get_task":
		return label(r, Core, taskPage, true), true
	case "list_task_statuses":
		return label(r, Core, projectSettings("statuses"), false), true
	case "list_members":
		return label(r, Core, membersPage, false), true
	case "list_docs", "search_docs":
		return label(r, Core, docsPage, false), true
	case "get_doc":
		return label(r, Core, docPage, true), true
	case "search_messages":
		return label(r, Core, fixed("/chat"), false), true

	// reads to load
	case "list_labels":
		return label(r, Loadable, projectSettings("labels"), false), true
	case "list_milestones":
		return label(r, Loadable, projectSettings("milestones"), false), true
	case "list_cycles":
		return label(r, Loadable, projectSettings("cycles"), false), true
	case "list_project_members":
		return label(r, Loadable, projectSettings("access"), false), true
	case "list_comments", "list_task_relations", "list_task_activity", "list_time_entries", "list_task_github_links",
		"list_task_attachments", "download_task_attachment", "get_task_field_values":
		return label(r, Loadable, taskPage, false), true
	case "list_task_fields":
		return label(r, Loadable, taskFieldPage, false), true
	case "list_task_trash", "list_project_trash":
		return label(r, Loadable, tasksTrash, false), true
	case "get_trashed_task":
		return label(r, Loadable, trashedTask, true), true
	case "get_trashed_project":
		return label(r, Loadable, tasksTrash, false), true
	case "list_teamspaces", "list_recent_docs", "list_favorite_docs":
		return label(r, Loadable, docsPage, false), true
	case "list_doc_versions", "get_doc_version", "list_doc_comments", "list_doc_descendants", "download_doc_file":
		return label(r, Loadable, docPage, false), true
	case "list_doc_trash":
		return label(r, Loadable, docsTrash, false), true
	case "get_database":
		return label(r, Loadable, databasePage, true), true
	case "query_database", "list_database_views", "get_database_view", "preview_database_formula":
		return label(r, Loadable, databasePage, false), true
	case "list_conversations":
		return label(r, Loadable, fixed("/chat"), false), true
	case "list_messages", "get_thread":
		return label(r, Loadable, chatPage, true), true
	case "list_notifications":
		return label(r, Loadable, activityPage, false), true
	case "list_views", "get_view":
		return label(r, Loadable, viewsPage, false), true
	// search over tasks, people, docs and chat; the member's principal has no mail scope, so mail is never searched
	case "search":
		return label(r, Loadable, noPage, false), true

	// reads whose result is MCP image content: Ask AI passes only structured content to the model, so the image
	// would arrive empty
	case "read_task_attachment":
		return label(r, Hidden, taskPage, false), true
	case "read_doc_file":
		return label(r, Hidden, docPage, false), true

	// changes in every request
	case "create_task", "update_task", "create_comment":
		return label(w, Core, taskPage, false), true
	case "create_doc":
		return label(w, Core, docPage, false), true

	// changes to load
	case "restore_task", "update_comment", "create_task_relation", "log_time", "update_time_entry",
		"set_task_field_value", "upload_task_attachment":
		return label(w, Loadable, taskPage, false), true
	case "create_project", "restore_project", "reorder_tasks":
		return label(w, Loadable, tasksPage, false), true
	case "update_project":
		return label(w, Loadable, projectSettings("general"), false), true
	case "create_task_status", "update_task_status", "reorder_task_statuses":
		return label(w, Loadable, projectSettings("statuses"), false), true
	case "create_label", "update_label":
		return label(w, Loadable, projectSettings("labels"), false), true
	case "create_milestone", "update_milestone", "reorder_milestones":
		return label(w, Loadable, projectSettings("milestones"), false), true
	case "create_cycle", "update_cycle":
		return label(w, Loadable, projectSettings("cycles"), false), true
	case "create_task_field":
		return label(w, Loadable, taskFieldPage, false), true
	case "restore_doc", "create_doc_comment", "update_doc_comment", "resolve_doc_thread", "reopen_doc_thread",
		"duplicate_doc", "set_doc_lock", "add_favorite_doc", "remove_favorite_doc", "move_favorite_doc",
		"upload_doc_file":
		return label(w, Loadable, docPage, false), true
	case "create_teamspace", "move_teamspace":
		return label(w, Loadable, docsPage, false), true
	case "create_database", "create_database_row", "update_database_row", "create_database_view",
		"update_database_view", "create_database_property", "create_database_link", "move_database_row",
		"create_database_template", "update_database_template":
		return label(w, Loadable, databasePage, false), true
	case "mark_notification_read":
		return label(w, Loadable, activityPage, false), true
	case "create_view", "update_view", "set_view_favorite", "reorder_view_favorites":
		return label(w, Loadable, viewsPage, false), true

	// overwrite, replace, move, grant access or change many at once: always asked
	case "update_doc", "move_doc", "restore_doc_version":
		return label(d, Loadable, docPage, false), true
	case "update_database_property":
		return label(d, Loadable, databasePage, false), true
	case "bulk_update_tasks":
		return label(d, Loadable, tasksPage, false), true
	case "add_project_member":
		return label(d, Loadable, projectSettings("access"), false), true
	case "update_task_field":
		return label(d, Loadable, taskFieldPage, false), true
	case "set_project_task_fields":
		return label(d, Loadable, projectSettings("fields"), false), true
	case "move_unfinished_cycle_tasks":
		return label(d, Loadable, projectSettings("cycles"), false), true
	// its project_id links the teamspace (and its docs) to another project's access
	case "update_teamspace":
		return label(d, Loadable, docsPage, false), true
	case "mark_all_notifications_read":
		return label(d, Loadable, activityPage, false), true

	// deletes, trash, purges and removals: not for the assistant
	case "delete_task", "delete_comment", "delete_task_relation", "delete_time_entry", "delete_task_attachment":
		return label(d, Hidden, taskPage, false), true
	case "delete_task_status":
		return label(d, Hidden, projectSettings("statuses"), false), true
	case "delete_label":
		return label(d, Hidden, projectSettings("labels"), false), true
	case "delete_milestone":
		return label(d, Hidden, projectSettings("milestones"), false), true
	case "delete_cycle":
		return label(d, Hidden, projectSettings("cycles"), false), true
	case "remove_project_member":
		return label(d, Hidden, projectSettings("access"), false), true
	case "delete_project", "purge_project", "empty_task_trash":
		return label(d, Hidden, tasksTrash, false), true
	case "delete_doc", "purge_doc", "empty_doc_trash":
		return label(d, Hidden, docsTrash, false), true
	case "delete_doc_comment", "delete_doc_thread":
		return label(d, Hidden, docPage, false), true
	case "delete_teamspace":
		return label(d, Hidden, docsPage, false), true
	case "delete_database_property", "delete_database_view", "delete_database_link", "trash_database_rows",
		"delete_database_template":
		return label(d, Hidden, databasePage, false), true
	case "delete_view":
		return label(d, Hidden, viewsPage, false), true
	case "delete_task_field":
		return label(d, Hidden, taskFieldPage, false), true
	}
	// Mail: hidden as a whole. Sending goes outside the workspace, and the rest is a mailbox's private matter.
	if isMailTool(name) {
		risk := w
		if strings.HasPrefix(name, "list_") || strings.HasPrefix(name, "get_") || strings.HasPrefix(name, "search_") ||
			strings.HasPrefix(name, "check_") {
			risk = r
		}
		return label(risk, Hidden, fixed("/mail"), false), true
	}
	return Label{}, false
}

func isMailTool(name string) bool {
	return strings.Contains(name, "mail") || strings.Contains(name, "draft") || strings.HasSuffix(name, "_signature") ||
		strings.HasSuffix(name, "_snippet") || strings.HasSuffix(name, "_snippets")
}

// Ask AI's own tools, which MCP does not have.
const (
	openPageTool  = "open_page"
	loadToolsTool = "load_tools"
)

// openPagePrefixes are the pages open_page may open: the app's own areas ("/" is the home page).
var openPagePrefixes = []string{"/tasks", "/tasks-trash", "/views", "/docs", "/chat", "/mail", "/activity", "/settings",
	"/profile"}

// toolDef is one MCP tool with its labels.
type toolDef struct {
	Name        string
	Description string
	Schema      json.RawMessage
	ReadOnly    bool
	Destructive bool
	Label       Label
}

// Registry is the tools Ask AI knows.
type Registry struct {
	tools []toolDef
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnlyHint    bool `json:"readOnlyHint"`
		DestructiveHint bool `json:"destructiveHint"`
	} `json:"annotations"`
}

func parseTool(def mcp.Definition) toolDef {
	var tool mcpTool
	if err := json.Unmarshal(def.Tool, &tool); err != nil {
		panic("assistant: MCP tool " + def.Name + ": " + err.Error())
	}
	return toolDef{Name: def.Name, Description: tool.Description, Schema: tool.InputSchema,
		ReadOnly: tool.Annotations.ReadOnlyHint, Destructive: tool.Annotations.DestructiveHint}
}

// NewRegistry labels every MCP tool. A tool without a label is left out (a test keeps the table complete).
func NewRegistry() *Registry {
	r := &Registry{}
	for _, def := range mcp.Definitions() {
		tool := parseTool(def)
		labels, ok := labelOf(tool.Name)
		if !ok {
			continue
		}
		// A tool MCP marks destructive (it overwrites, replaces or removes) always asks: the flag decides, so the
		// table cannot drift from it.
		if labels.Risk == RiskWrite && tool.Destructive {
			labels.Risk = RiskDangerous
		}
		// A read label on a tool MCP does not mark read-only counts as a change (a test keeps the table right; this
		// keeps a drift safe until it is fixed).
		if labels.Risk == RiskRead && !tool.ReadOnly {
			labels.Risk = RiskWrite
			if tool.Destructive {
				labels.Risk = RiskDangerous
			}
		}
		labels.FreeText = labels.Risk != RiskRead && takesFreeText(tool.Schema)
		tool.Label = labels
		r.tools = append(r.tools, tool)
	}
	return r
}

func (r *Registry) get(name string) *toolDef {
	for i := range r.tools {
		if r.tools[i].Name == name {
			return &r.tools[i]
		}
	}
	return nil
}

// risk is the risk of a tool the assistant may call (an MCP tool that is not hidden, or one of its own); false for
// any other name.
func (r *Registry) risk(name string) (Risk, bool) {
	if name == openPageTool || name == loadToolsTool {
		return RiskRead, true
	}
	tool := r.get(name)
	if tool == nil || tool.Label.Exposure == Hidden {
		return "", false
	}
	return tool.Label.Risk, true
}

// freeText reports whether a change's text is rendered as Markdown or HTML: always a card. An unknown tool counts as
// free text.
func (r *Registry) freeText(name string) bool {
	tool := r.get(name)
	return tool == nil || tool.Label.FreeText
}

func (r *Registry) loadable() []*toolDef {
	out := []*toolDef{}
	for i := range r.tools {
		if r.tools[i].Label.Exposure == Loadable {
			out = append(out, &r.tools[i])
		}
	}
	return out
}

// specs are the tools of a request: the core set, the loaded ones and Ask AI's own, in a fixed order (so the
// request prefix stays cacheable until the model loads more).
func (r *Registry) specs(loaded map[string]bool) []ToolSpec {
	specs := []ToolSpec{}
	for _, tool := range r.tools {
		if tool.Label.Exposure == Core || (tool.Label.Exposure == Loadable && loaded[tool.Name]) {
			specs = append(specs, ToolSpec{Name: tool.Name, Description: describe(tool.Description, tool.Label.Risk),
				InputSchema: tool.Schema})
		}
	}
	specs = append(specs, ToolSpec{
		Name: proposeChangesTool,
		Description: fmt.Sprintf("Propose several changes at once when one request needs more than one change (for "+
			"example, create five tasks, or move three tasks to another status). The user sees one approval with a card "+
			"per change, can untick any of them, and approves the rest together; Orbit then runs the approved ones in "+
			"this order with the same checks as single calls, stops at the first failure, and tells you what happened "+
			"to each. Each change is {tool, input}: a change tool you could call directly now (loaded ones included) "+
			"and its exact arguments, at most %d changes. Use a single tool call for a single change. Reads do not go "+
			"in a batch.", maxBatch),
		InputSchema: json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"changes":{"type":"array","minItems":1,`+
			`"maxItems":%d,"items":{"type":"object","properties":{"tool":{"type":"string","description":"The change `+
			`tool, e.g. create_task or update_task."},"input":{"type":"object","description":"Its arguments, exactly `+
			`as for a direct call."}},"required":["tool","input"],"additionalProperties":false}}},"required":`+
			`["changes"],"additionalProperties":false}`, maxBatch)),
	})
	specs = append(specs, ToolSpec{
		Name: openPageTool,
		Description: fmt.Sprintf("Open a page of Orbit for the user, when they ask to see or go somewhere. path is an app "+
			"path: / (home) or one that starts with one of %s, e.g. /tasks/<task id> or /docs/<doc id>. /docs opens the "+
			"Docs area: on a wide screen Orbit shows the first doc there, with every doc listed in the sidebar (there is "+
			"no separate list page). Do not use it after a tool that already shows its result.",
			strings.Join(openPagePrefixes, ", ")),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"The app path, without the workspace."}},"required":["path"],"additionalProperties":false}`),
	})
	catalog := []string{}
	for _, tool := range r.loadable() {
		summary, _, _ := strings.Cut(tool.Description, ". ")
		summary = strings.TrimRight(summary, ".")
		catalog = append(catalog, fmt.Sprintf("%s (%s): %s", tool.Name, riskWord(tool.Label.Risk), summary))
	}
	specs = append(specs, ToolSpec{
		Name: loadToolsTool,
		Description: "Load more tools by name; they can be called from your next step on. Load only what the task " +
			"needs. Available:\n" + strings.Join(catalog, "\n"),
		InputSchema: json.RawMessage(`{"type":"object","properties":{"names":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":20}},"required":["names"],"additionalProperties":false}`),
	})
	return specs
}

func riskWord(risk Risk) string {
	switch risk {
	case RiskRead:
		return "read"
	case RiskWrite:
		return "change, asks the user"
	default:
		return "overwrites, always asks the user"
	}
}

func describe(base string, risk Risk) string {
	switch risk {
	case RiskWrite:
		return base + " The user approves this change before it runs."
	case RiskDangerous:
		return base + " This overwrites, moves or changes much; the user always approves it before it runs."
	default:
		return base
	}
}

// stringArgs are the string-valued argument names of a schema (nested objects and $defs included). A free map or an
// untyped value (any JSON) counts as a string argument too.
func stringArgs(schema json.RawMessage) []string {
	var root map[string]any
	if json.Unmarshal(schema, &root) != nil {
		return nil
	}
	defs, _ := root["$defs"].(map[string]any)
	if defs == nil {
		defs, _ = root["definitions"].(map[string]any)
	}
	found := map[string]bool{}
	var walk func(node map[string]any, name string, depth int)
	walk = func(node map[string]any, name string, depth int) {
		if depth > 8 || node == nil {
			return
		}
		if reference, ok := node["$ref"].(string); ok {
			key := reference[strings.LastIndex(reference, "/")+1:]
			child, _ := defs[key].(map[string]any)
			walk(child, name, depth+1)
			return
		}
		for _, union := range []string{"anyOf", "oneOf", "allOf"} {
			if options, ok := node[union].([]any); ok {
				for _, option := range options {
					child, _ := option.(map[string]any)
					walk(child, name, depth+1)
				}
			}
		}
		var types []string
		switch kind := node["type"].(type) {
		case string:
			types = []string{kind}
		case []any:
			for _, k := range kind {
				if s, ok := k.(string); ok {
					types = append(types, s)
				}
			}
		}
		has := func(kind string) bool {
			for _, t := range types {
				if t == kind {
					return true
				}
			}
			return false
		}
		untyped := len(types) == 0
		for _, key := range []string{"$ref", "anyOf", "oneOf", "allOf", "enum", "const"} {
			if _, ok := node[key]; ok {
				untyped = false
			}
		}
		_, hasProperties := node["properties"]
		if name != "" && (has("string") || untyped || (has("object") && !hasProperties)) {
			found[name] = true
		}
		if properties, ok := node["properties"].(map[string]any); ok {
			for child, schema := range properties {
				childSchema, _ := schema.(map[string]any)
				walk(childSchema, child, depth+1)
			}
		}
		if items, ok := node["items"].(map[string]any); ok {
			walk(items, name, depth+1)
		}
	}
	walk(root, "", 0)
	out := make([]string, 0, len(found))
	for name := range found {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// takesFreeText reports whether a tool takes text that Orbit renders as Markdown or HTML (see richTextArgs).
func takesFreeText(schema json.RawMessage) bool {
	for _, name := range stringArgs(schema) {
		if contains(richTextArgs, name) {
			return true
		}
	}
	return false
}

// openPagePath is the app path for open_page, or false when it is not one of the app's pages.
func openPagePath(path string, workspaceID id.ID) (string, bool) {
	path = strings.TrimSpace(path)
	route := path
	if at := strings.IndexAny(route, "?#"); at >= 0 {
		route = route[:at]
	}
	if !strings.HasPrefix(route, "/") || strings.HasPrefix(route, "//") || strings.Contains(route, "..") ||
		strings.Contains(route, "\\") || len(route) > 300 {
		return "", false
	}
	for _, c := range route {
		if !(c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') || c == '/' || c == '-' ||
			c == '_') {
			return "", false
		}
	}
	allowed := route == "/"
	for _, prefix := range openPagePrefixes {
		if route == prefix || strings.HasPrefix(route, prefix+"/") {
			allowed = true
		}
	}
	if !allowed {
		return "", false
	}
	return withWorkspace(route, workspaceID), true
}

func withWorkspace(path string, workspaceID id.ID) string {
	if strings.Contains(path, "workspace=") {
		return path
	}
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "workspace=" + workspaceID.String()
}

// idIn is the first of keys in value that holds an id-like string.
func idIn(value map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if text, ok := value[key].(string); ok && text != "" && isPathID(text) {
			return text, true
		}
	}
	return "", false
}

func objectOf(raw json.RawMessage) map[string]any {
	var object map[string]any
	_ = json.Unmarshal(raw, &object)
	if object == nil {
		object = map[string]any{}
	}
	return object
}

// resultIsPage are the tools whose result is the task, doc or database they show, so its own id and link name the
// page. Any other tool's result (a comment, a time entry, a file) has an id of its own: its page comes from the
// arguments, or from the task_id or page_id the result names.
var resultIsPage = map[string]bool{
	"get_task": true, "create_task": true, "update_task": true, "restore_task": true, "get_trashed_task": true,
	"get_doc": true, "create_doc": true, "duplicate_doc": true, "restore_doc": true, "update_doc": true,
	"move_doc": true, "get_database": true, "create_database": true,
}

// pageURL is the page that shows a tool call's result (a same-origin path with the workspace), if any.
func pageURL(page Page, tool string, args, result json.RawMessage, workspaceID id.ID) (string, bool) {
	if page.Kind == PageNone {
		return "", false
	}
	arguments, value := objectOf(args), objectOf(result)
	isPage := resultIsPage[tool]
	// The tool API's own link (tasks and databases carry one): its path.
	if link, ok := value["url"].(string); ok && isPage {
		if parsed, err := url.Parse(link); err == nil && parsed.IsAbs() {
			path := parsed.EscapedPath()
			if parsed.RawQuery != "" {
				path += "?" + parsed.RawQuery
			}
			if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
				return withWorkspace(path, workspaceID), true
			}
		}
	}
	either := func(first map[string]any, firstKeys []string, second map[string]any, secondKeys ...string) (string, bool) {
		if found, ok := idIn(first, firstKeys...); ok {
			return found, true
		}
		return idIn(second, secondKeys...)
	}
	// the item itself: the result's id when the result is that item, else the arguments' or the result's reference
	item := func(argument string) (string, bool) {
		if isPage {
			return either(value, []string{"id", argument}, arguments, argument)
		}
		return either(arguments, []string{argument}, value, argument)
	}
	var path string
	switch page.Kind {
	case PageFixed:
		path = page.Path
	case PageTask:
		found, ok := item("task_id")
		if !ok {
			return "", false
		}
		path = "/tasks/" + found
	case PageTrashedTask:
		found, ok := item("task_id")
		if !ok {
			return "", false
		}
		path = "/tasks-trash/task/" + found
	case PageDoc:
		found, ok := item("page_id")
		if !ok {
			return "", false
		}
		path = "/docs/" + found
	case PageDatabase:
		found, ok := either(arguments, []string{"database_id"}, value, "database_id", "id")
		if !ok {
			return "", false
		}
		path = "/docs/" + found
	case PageProjectSettings:
		found, ok := either(arguments, []string{"project_id"}, value, "project_id", "id")
		if !ok {
			return "", false
		}
		path = "/tasks/projects/" + found + "/settings/" + page.Path
	case PageChat:
		found, ok := either(arguments, []string{"conversation_id"}, value, "conversation_id")
		if !ok {
			return "", false
		}
		path = "/chat/" + found
	default:
		return "", false
	}
	return withWorkspace(path, workspaceID), true
}
