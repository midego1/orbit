package assistant

// Cards: what the panel draws for a tool call, built here from the tool's own result (never from the model's text).
//
//   - A task, a list of tasks (with exact totals per project and per status), docs and projects get a card on their
//     step; a waiting change gets a preview on its approval card (the current values, read by the server when the
//     approval is made, next to the new ones); a message that made changes ends with a summary of them.
//   - Names (project, status, assignees) are looked up here, as the member, through the same in-process tools
//     (Engine.lookup), and kept for the run.
//   - Every text in a card (titles, names) is plain text: the panel never renders it as Markdown or HTML. Every link is
//     a same-origin path built here from an id (/tasks/<id>?workspace=<id>); ids that are not ids give no link.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/coollabsio/orbit/server/internal/platform/id"
)

const (
	// summaryTool is the step that carries the summary card at the end of a message with changes; not a tool the
	// model can call.
	summaryTool = "orbit_summary"
	// countTasksLookup is the server's own count of the tasks a list_tasks call matches (TaskCounter); a lookup only,
	// never a tool of the model.
	countTasksLookup = "count_tasks"
	// maxListItems is the most tasks a list card carries (a list call returns at most 100); its totals still count
	// every task.
	maxListItems = 50
	maxCardText  = 300
	// maxMemberPages bounds the member lookup (500 people): anyone beyond shows as "Unknown member".
	maxMemberPages = 5
	totalsNote     = "`totals` holds exact counts worked out by Orbit: quote them and never count the items yourself. " +
		"When `complete` is true they cover every task that matches, also those not listed here (`shown` were listed; " +
		"`items_omitted` were left out of this text for length). When `complete` is false they cover the listed tasks " +
		"only: say so. `open` and `done` are null when a status could not be read: then do not give those numbers."
)

// doneCategories are the status categories of a finished task.
var doneCategories = []string{"completed", "cancelled", "duplicate"}

// TaskCounter is a ToolRunner that can count the tasks a list_tasks call matches over every page. Without it a list
// card counts the listed tasks only.
type TaskCounter interface {
	CountTasks(ctx context.Context, input json.RawMessage) (json.RawMessage, error)
}

// Lookuper is a ToolRunner whose reads for the server itself (names and current values for the cards) are not counted
// as steps; without it they go through Call.
type Lookuper interface {
	Lookup(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error)
}

type cardProject struct{ name, key string }

type cardStatus struct{ name, category, color string }

// cardNames are the names of projects, statuses and members, looked up once per run as the member. A run is one
// goroutine, so no lock.
type cardNames struct {
	projects       map[string]cardProject
	statuses       map[string]cardStatus
	statusProjects map[string]bool
	members        map[string]string
}

func newCardNames() *cardNames {
	return &cardNames{statuses: map[string]cardStatus{}, statusProjects: map[string]bool{}}
}

// lookup reads for the cards as the member; nil when it failed. It is not a step of the conversation.
func (e *Engine) lookup(ctx context.Context, name string, input any) any {
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var value json.RawMessage
	switch runner := e.Tools.(type) {
	case Lookuper:
		value, err = runner.Lookup(ctx, name, encoded)
	default:
		if name == countTasksLookup {
			return nil
		}
		value, err = e.Tools.Call(ctx, name, encoded)
	}
	if err != nil {
		return nil
	}
	decoded, err := decodeAny(value)
	if err != nil {
		return nil
	}
	return decoded
}

func (e *Engine) loadProjects(ctx context.Context) {
	if e.names.projects != nil {
		return
	}
	projects := map[string]cardProject{}
	for _, item := range cardItems(e.lookup(ctx, "list_projects", map[string]any{})) {
		if projectID, ok := item["id"].(string); ok {
			projects[projectID] = cardProject{name: cardText(item["name"]), key: cardText(item["key"])}
		}
	}
	e.names.projects = projects
}

func (e *Engine) loadStatuses(ctx context.Context, projectID string) {
	if projectID == "" || e.names.statusProjects[projectID] {
		return
	}
	e.names.statusProjects[projectID] = true
	for _, item := range cardItems(e.lookup(ctx, "list_task_statuses", map[string]any{"project_id": projectID,
		"limit": 100})) {
		if statusID, ok := item["id"].(string); ok {
			e.names.statuses[statusID] = cardStatus{name: cardText(item["name"]), category: cardText(item["category"]),
				color: cardText(item["color"])}
		}
	}
}

func (e *Engine) loadMembers(ctx context.Context) {
	if e.names.members != nil {
		return
	}
	members := map[string]string{}
	input := map[string]any{"limit": 100}
	for range maxMemberPages {
		value := e.lookup(ctx, "list_members", input)
		if value == nil {
			break
		}
		for _, item := range cardItems(value) {
			if userID, ok := item["user_id"].(string); ok {
				members[userID] = cardText(item["display_name"])
			}
		}
		object, _ := value.(map[string]any)
		cursor, _ := object["next_cursor"].(string)
		if cursor == "" {
			break
		}
		input = map[string]any{"limit": 100, "cursor": cursor}
	}
	e.names.members = members
}

// prepareNames looks up every name the given tasks (or a change's arguments) need.
func (e *Engine) prepareNames(ctx context.Context, tasks ...map[string]any) {
	projects := []string{}
	assigned := false
	for _, task := range tasks {
		if projectID, ok := task["project_id"].(string); ok && !slices.Contains(projects, projectID) {
			projects = append(projects, projectID)
		}
		if ids, _ := task["assignee_ids"].([]any); len(ids) > 0 {
			assigned = true
		}
	}
	if len(projects) > 0 {
		e.loadProjects(ctx)
	}
	for _, projectID := range projects {
		e.loadStatuses(ctx, projectID)
	}
	if assigned {
		e.loadMembers(ctx)
	}
}

func (n *cardNames) project(projectID string) (cardProject, bool) {
	project, ok := n.projects[projectID]
	return project, ok
}

func (n *cardNames) status(statusID string) (cardStatus, bool) {
	status, ok := n.statuses[statusID]
	return status, ok
}

// cardItems is the items of a list result ({"items": [...]}, or a list).
func cardItems(value any) []map[string]any {
	var list []any
	switch v := value.(type) {
	case []any:
		list = v
	case map[string]any:
		list, _ = v["items"].([]any)
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if object, ok := item.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}

// cardText is a string field as plain text, cut to a sane length: no control characters, and no bidi overrides or
// isolates that could reorder what the user reads. Never Markdown: the panel shows it as text.
func cardText(value any) string {
	text, _ := value.(string)
	var out strings.Builder
	kept := 0
	for _, r := range text {
		if kept == maxCardText {
			break
		}
		if unicode.IsControl(r) || (r >= '‪' && r <= '‮') || (r >= '⁦' && r <= '⁩') {
			continue
		}
		out.WriteRune(r)
		kept++
	}
	return out.String()
}

// cardPathID is an id that may go in a path: 1 to 64 letters, digits, - and _.
func cardPathID(value any) (string, bool) {
	text, _ := value.(string)
	if text == "" || len(text) > 64 {
		return "", false
	}
	for _, r := range text {
		if !(r < utf8.RuneSelf && (r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' ||
			r >= 'A' && r <= 'Z')) {
			return "", false
		}
	}
	return text, true
}

func taskHref(value any, workspaceID id.ID) any {
	if taskID, ok := cardPathID(value); ok {
		return "/tasks/" + taskID + "?workspace=" + workspaceID.String()
	}
	return nil
}

func docHref(value any, workspaceID id.ID) any {
	if docID, ok := cardPathID(value); ok {
		return "/docs/" + docID + "?workspace=" + workspaceID.String()
	}
	return nil
}

func projectHref(value any, workspaceID id.ID) any {
	if projectID, ok := cardPathID(value); ok {
		return "/tasks?project=" + projectID + "&workspace=" + workspaceID.String()
	}
	return nil
}

// cardDay is 2026-11-30T00:00:00.000Z as 2026-11-30; anything else is nil.
func cardDay(value any) any {
	text, _ := value.(string)
	if len(text) < 10 {
		return nil
	}
	date := text[:10]
	for i, r := range date {
		if (i == 4 || i == 7) != (r == '-') || (r != '-' && (r < '0' || r > '9')) {
			return nil
		}
	}
	return date
}

func cardPriority(value any) string {
	switch text, _ := value.(string); text {
	case "none", "low", "medium", "high", "urgent":
		return text
	}
	return "none"
}

func cardColor(value string) any {
	hex, ok := strings.CutPrefix(value, "#")
	if !ok || (len(hex) != 3 && len(hex) != 6 && len(hex) != 8) {
		return nil
	}
	for _, r := range hex {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return nil
		}
	}
	return value
}

func statusView(status cardStatus, ok bool) any {
	if !ok {
		return nil
	}
	return map[string]any{"name": status.name, "category": status.category, "color": cardColor(status.color)}
}

func (n *cardNames) assignees(ids any) []any {
	list, _ := ids.([]any)
	out := []any{}
	for _, item := range list {
		userID, ok := item.(string)
		if !ok {
			continue
		}
		if len(out) == 10 {
			break
		}
		name, known := n.members[userID]
		if !known {
			name = "Unknown member"
		}
		out = append(out, map[string]any{"name": name})
	}
	return out
}

// allKnown reports whether the card shows every one of these member ids by name (at most 10, each known).
func (n *cardNames) allKnown(ids []any) bool {
	if len(ids) > 10 {
		return false
	}
	for _, item := range ids {
		userID, ok := item.(string)
		if _, known := n.members[userID]; !ok || !known {
			return false
		}
	}
	return true
}

// isTaskKey: a project key (1 to 20 letters, digits or _) and a number without a leading zero, as GEN-12.
func isTaskKey(key string) bool {
	project, number, ok := strings.Cut(key, "-")
	if !ok || len(project) < 1 || len(project) > 20 || number == "" || len(number) > 15 || number[0] == '0' {
		return false
	}
	for _, r := range project {
		if !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	for _, r := range number {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (n *cardNames) projectView(projectID string) any {
	if project, ok := n.project(projectID); ok {
		return map[string]any{"name": project.name, "key": project.key}
	}
	return nil
}

// taskCard is the card of one task (a tool's task record); nil when the record has no usable id.
func (n *cardNames) taskCard(task map[string]any, workspaceID id.ID) map[string]any {
	href := taskHref(task["id"], workspaceID)
	if href == nil {
		return nil
	}
	projectID, _ := task["project_id"].(string)
	var key any
	identifier, _ := task["identifier"].(string)
	if identifier == "" {
		if project, ok := n.project(projectID); ok {
			if number, ok := cardInt(task["number"]); ok {
				identifier = fmt.Sprintf("%s-%d", project.key, number)
			}
		}
	}
	if isTaskKey(identifier) {
		key = identifier
	}
	statusID, _ := task["status_id"].(string)
	return map[string]any{
		"kind":      "task",
		"id":        task["id"],
		"key":       key,
		"title":     cardText(task["title"]),
		"href":      href,
		"status":    statusView(n.status(statusID)),
		"priority":  cardPriority(task["priority"]),
		"assignees": n.assignees(task["assignee_ids"]),
		"due":       cardDay(task["due_at"]),
		"project":   n.projectView(projectID),
	}
}

type tallyRow struct {
	project      cardProject
	knownProject bool
	status       cardStatus
	knownStatus  bool
	count        int64
}

type countEntry struct {
	name, other string
	count       int64
}

// tally is the exact counts of rows: all, open and done, per project and per status (in first-seen order). complete:
// the counts cover every task that matches, not only the ones listed (shown). A task whose status could not be read
// leaves open and done unknown (nil) rather than counting it as open.
func tally(rows []tallyRow, complete bool, shown int) map[string]any {
	byProject, byStatus := []countEntry{}, []countEntry{}
	add := func(entries []countEntry, name, other string, count int64) []countEntry {
		for i := range entries {
			if entries[i].name == name && entries[i].other == other {
				entries[i].count += count
				return entries
			}
		}
		return append(entries, countEntry{name: name, other: other, count: count})
	}
	var all, done int64
	unknown := false
	for _, row := range rows {
		all += row.count
		name, key := "No project", ""
		if row.knownProject {
			name, key = row.project.name, row.project.key
		}
		byProject = add(byProject, name, key, row.count)
		name, category := "Unknown status", ""
		if row.knownStatus {
			name, category = row.status.name, row.status.category
			if slices.Contains(doneCategories, category) {
				done += row.count
			}
		} else {
			unknown = true
		}
		byStatus = add(byStatus, name, category, row.count)
	}
	known := func(n int64) any {
		if unknown {
			return nil
		}
		return n
	}
	projects := make([]any, 0, len(byProject))
	for _, entry := range byProject {
		projects = append(projects, map[string]any{"name": entry.name, "key": entry.other, "count": entry.count})
	}
	statuses := make([]any, 0, len(byStatus))
	for _, entry := range byStatus {
		statuses = append(statuses, map[string]any{"name": entry.name, "category": entry.other, "count": entry.count})
	}
	return map[string]any{"tasks": all, "open": known(all - done), "done": known(done), "byProject": projects,
		"byStatus": statuses, "complete": complete, "shown": shown}
}

// pageTotals counts the listed tasks only (when the server's own count failed); complete when no page follows.
func (n *cardNames) pageTotals(tasks []map[string]any, more bool) map[string]any {
	rows := make([]tallyRow, 0, len(tasks))
	for _, task := range tasks {
		projectID, _ := task["project_id"].(string)
		statusID, _ := task["status_id"].(string)
		project, knownProject := n.project(projectID)
		status, knownStatus := n.status(statusID)
		rows = append(rows, tallyRow{project: project, knownProject: knownProject, status: status,
			knownStatus: knownStatus, count: 1})
	}
	return tally(rows, !more, len(tasks))
}

// queryTotals counts every task a list_tasks call matches, from the server's grouped count with the same arguments;
// nil when the count failed.
func (e *Engine) queryTotals(ctx context.Context, input json.RawMessage, shown int) map[string]any {
	arguments := objectOf(input)
	counted := e.lookup(ctx, countTasksLookup, arguments)
	if counted == nil {
		return nil
	}
	type row struct {
		project, status string
		count           int64
	}
	rows := []row{}
	for _, item := range cardItems(counted) {
		projectID, okProject := item["project_id"].(string)
		statusID, okStatus := item["status_id"].(string)
		count, okCount := cardInt(item["count"])
		if !okProject || !okStatus || !okCount || count < 0 {
			return nil
		}
		rows = append(rows, row{project: projectID, status: statusID, count: count})
	}
	if len(rows) > 0 {
		e.loadProjects(ctx)
	}
	for _, r := range rows {
		e.loadStatuses(ctx, r.project)
	}
	tallied := make([]tallyRow, 0, len(rows))
	for _, r := range rows {
		project, knownProject := e.names.project(r.project)
		status, knownStatus := e.names.status(r.status)
		tallied = append(tallied, tallyRow{project: project, knownProject: knownProject, status: status,
			knownStatus: knownStatus, count: r.count})
	}
	return tally(tallied, true, shown)
}

// totalsForModel is what the model is told with a list of tasks: the exact counts, so it never has to count.
func totalsForModel(totals map[string]any) map[string]any {
	byProject := map[string]any{}
	projects, _ := totals["byProject"].([]any)
	for _, item := range projects {
		entry, _ := item.(map[string]any)
		name := cardText(entry["name"])
		if key := cardText(entry["key"]); key != "" {
			name += " (" + key + ")"
		}
		byProject[name] = entry["count"]
	}
	// statuses of different projects can share a name: their counts add up
	byStatus := map[string]int64{}
	statuses, _ := totals["byStatus"].([]any)
	for _, item := range statuses {
		entry, _ := item.(map[string]any)
		count, _ := entry["count"].(int64)
		byStatus[cardText(entry["name"])] += count
	}
	return map[string]any{"tasks": totals["tasks"], "open": totals["open"], "done": totals["done"],
		"by_project": byProject, "by_status": byStatus, "complete": totals["complete"], "shown": totals["shown"]}
}

// listModelText is the text the model gets of a list_tasks result: totals and next_cursor first, then as many whole
// tasks as fit in limit bytes (with items_omitted when some did not), so the counts are never cut off.
func listModelText(value map[string]any, limit int) string {
	all, _ := value["items"].([]any)
	var text strings.Builder
	text.WriteString(`{"totals":` + jsonText(value["totals"]) + `,"next_cursor":` + jsonText(value["next_cursor"]))
	var list strings.Builder
	shown := 0
	for _, item := range all {
		encoded := jsonText(item)
		// room for the closing text and the omitted count
		if text.Len()+list.Len()+len(encoded)+64 > limit {
			break
		}
		if shown > 0 {
			list.WriteByte(',')
		}
		list.WriteString(encoded)
		shown++
	}
	if shown < len(all) {
		fmt.Fprintf(&text, `,"items_omitted":%d`, len(all)-shown)
	}
	text.WriteString(`,"items":[` + list.String() + `]}`)
	return text.String()
}

// readCard is the card of a read tool's result, if it has one. For list_tasks the result the model sees also gets
// totals (value is changed).
func (e *Engine) readCard(ctx context.Context, tool string, input json.RawMessage, value any) map[string]any {
	switch tool {
	case "get_task":
		task, _ := value.(map[string]any)
		if task == nil {
			return nil
		}
		e.prepareNames(ctx, task)
		return e.names.taskCard(task, e.WorkspaceID)
	case "list_tasks":
		object, _ := value.(map[string]any)
		if object == nil {
			return nil
		}
		tasks := cardItems(object)
		e.prepareNames(ctx, tasks...)
		cursor, _ := object["next_cursor"].(string)
		totals := e.queryTotals(ctx, input, len(tasks))
		if totals == nil {
			totals = e.names.pageTotals(tasks, cursor != "")
		}
		// the card keeps the first tasks only (the display log stays small); its totals count them all
		cards := []any{}
		for _, task := range tasks {
			if len(cards) == maxListItems {
				break
			}
			if card := e.names.taskCard(task, e.WorkspaceID); card != nil {
				cards = append(cards, card)
			}
		}
		object["totals"] = totalsForModel(totals)
		return map[string]any{"kind": "tasks", "totals": totals, "items": cards}
	case "list_projects":
		list := []any{}
		for _, project := range cardItems(value) {
			if len(list) == maxListItems {
				break
			}
			if href := projectHref(project["id"], e.WorkspaceID); href != nil {
				list = append(list, map[string]any{"name": cardText(project["name"]), "key": cardText(project["key"]),
					"href": href})
			}
		}
		if len(list) == 0 {
			return nil
		}
		return map[string]any{"kind": "projects", "items": list}
	case "list_docs", "search_docs", "get_doc":
		docs := cardItems(value)
		if tool == "get_doc" {
			doc, _ := value.(map[string]any)
			docs = []map[string]any{doc}
		}
		list := []any{}
		for _, doc := range docs {
			if len(list) == maxListItems {
				break
			}
			if href := docHref(doc["id"], e.WorkspaceID); href != nil {
				var updated any
				if at, ok := doc["updated_at"].(string); ok {
					updated = at
				}
				list = append(list, map[string]any{"title": cardText(doc["title"]), "updatedAt": updated, "href": href})
			}
		}
		if len(list) == 0 {
			return nil
		}
		return map[string]any{"kind": "docs", "items": list}
	}
	return nil
}

// changeCard is the card of a change's result (the task it created or updated).
func (e *Engine) changeCard(ctx context.Context, tool string, value any) map[string]any {
	if tool != "create_task" && tool != "update_task" {
		return nil
	}
	task, _ := value.(map[string]any)
	if task == nil {
		return nil
	}
	e.prepareNames(ctx, task)
	return e.names.taskCard(task, e.WorkspaceID)
}

var pastTense = map[string]string{"create": "Created", "update": "Updated", "delete": "Deleted",
	"restore": "Restored", "move": "Moved", "duplicate": "Duplicated", "trash": "Trashed", "add": "Added",
	"remove": "Removed", "mark": "Marked", "set": "Set"}

func capitalize(text string) string {
	r, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + text[size:]
}

// changeEntry is one line of the summary of a message's changes: what was done (past tense) to what, and its page.
// The name comes from the change's result, else from its (approved) arguments.
func changeEntry(tool string, input json.RawMessage, value any, card map[string]any, href string) map[string]any {
	verb, object, _ := strings.Cut(tool, "_")
	past, ok := pastTense[verb]
	if !ok {
		past = capitalize(verb)
	}
	arguments := objectOf(input)
	result, _ := value.(map[string]any)
	var link any
	if href != "" {
		link = href
	}
	if card != nil {
		// a task card names the task by its key
		if cardLink, ok := card["href"].(string); ok {
			link = cardLink
		}
		return map[string]any{"verb": past, "key": card["key"], "title": cardText(card["title"]), "href": link,
			"outcome": "applied"}
	}
	title := ""
	for _, candidate := range []any{result["title"], result["name"], arguments["title"], arguments["name"]} {
		if title = cardText(candidate); title != "" {
			break
		}
	}
	return map[string]any{"verb": strings.TrimSpace(past + " " + strings.ReplaceAll(object, "_", " ")), "key": nil,
		"title": title, "href": link, "outcome": "applied"}
}

// outcomeEntry is a line of the summary for a change of a batch that was not made: failed (with the error) or
// skipped (with the reason). It is named from its approved arguments; it has no link, since nothing was made.
func outcomeEntry(item BatchItem, outcome, note string) map[string]any {
	arguments := objectOf(item.Input)
	title := ""
	for _, candidate := range []any{arguments["title"], item.Subject["title"], arguments["name"]} {
		if title = cardText(candidate); title != "" {
			break
		}
	}
	var key any
	if text, _ := item.Subject["key"].(string); isTaskKey(text) {
		key = text
	}
	return map[string]any{"verb": capitalize(strings.ReplaceAll(item.Tool, "_", " ")), "key": key, "title": title,
		"href": nil, "outcome": outcome, "note": cardText(note)}
}

func summaryCard(changes []map[string]any) map[string]any {
	list := make([]any, len(changes))
	for i, change := range changes {
		list[i] = change
	}
	return map[string]any{"kind": "summary", "changes": list}
}

var priorityLabels = map[string]string{"low": "Low", "medium": "Medium", "high": "High", "urgent": "Urgent"}

func priorityLabel(value any) string {
	if label, ok := priorityLabels[cardPriority(value)]; ok {
		return label
	}
	return "No priority"
}

// approvalPreview is the preview on an approval card, from the server's own reading of the item (never the client's
// or the model's): for update_task the current task and each changed field before → after; for create_task the new
// task as a card. Other changes show their arguments (and targets) only. The "before" values are read when the card
// is made; the change carries the task's version (expected_version), so it fails if the task changed meanwhile.
//
// covered names the arguments the preview shows in full: the client folds only those under Details and keeps every
// other argument visible on the card. An argument is covered when it changes nothing or has its own line; a change
// the preview cannot show exactly (an unknown status, a due time within the same day) leaves it uncovered.
func (e *Engine) approvalPreview(ctx context.Context, tool string, input json.RawMessage) map[string]any {
	arguments := objectOf(input)
	switch tool {
	case "create_task":
		e.prepareNames(ctx, arguments)
		projectID, _ := arguments["project_id"].(string)
		statusID, _ := arguments["status_id"].(string)
		status := statusView(e.names.status(statusID))
		project := e.names.projectView(projectID)
		assignees := e.names.assignees(arguments["assignee_ids"])
		covered := []string{}
		if title, ok := arguments["title"].(string); ok && cardText(title) == title {
			covered = append(covered, "title")
		}
		if status != nil {
			covered = append(covered, "status_id")
		}
		if project != nil {
			covered = append(covered, "project_id")
		}
		if ids, ok := arguments["assignee_ids"].([]any); ok && e.names.allKnown(ids) {
			covered = append(covered, "assignee_ids")
		}
		if priority, ok := arguments["priority"].(string); ok && cardPriority(priority) == priority {
			covered = append(covered, "priority")
		}
		if due, ok := arguments["due_at"].(string); ok && cardDay(due) == due {
			covered = append(covered, "due_at")
		}
		return map[string]any{"kind": "create", "covered": covered, "task": map[string]any{
			"kind": "task", "id": nil, "key": nil, "title": cardText(arguments["title"]), "href": nil,
			"status":    status,
			"priority":  cardPriority(arguments["priority"]),
			"assignees": assignees,
			"due":       cardDay(arguments["due_at"]),
			"project":   project,
		}}
	case "update_task":
		taskRef, _ := arguments["task_id"].(string)
		if taskRef == "" {
			return nil
		}
		current, _ := e.lookup(ctx, "get_task", map[string]any{"task_id": taskRef}).(map[string]any)
		if current == nil {
			return nil
		}
		// assignee_ids of an update replaces the list
		wanted := map[string]any{"assignee_ids": current["assignee_ids"], "project_id": current["project_id"]}
		if ids, ok := arguments["assignee_ids"]; ok {
			wanted["assignee_ids"] = ids
		}
		e.prepareNames(ctx, current, wanted)
		card := e.names.taskCard(current, e.WorkspaceID)
		if card == nil {
			return nil
		}
		changes := []any{}
		covered := []string{"task_id", "expected_version"}
		// cover adds the line of an argument: changed compares the stored values; when the shown before and after are
		// the same text although the values differ, note says why (else the argument stays uncovered and visible)
		cover := func(argument, field string, changed bool, before, after, note string) {
			switch {
			case !changed:
			case before != after:
				changes = append(changes, map[string]any{"field": field, "before": before, "after": after})
			case note != "":
				changes = append(changes, map[string]any{"field": field, "before": before, "after": after + " " + note})
			default:
				return
			}
			covered = append(covered, argument)
		}
		if statusID, ok := arguments["status_id"].(string); ok {
			name := func(value any) string {
				text, _ := value.(string)
				if status, ok := e.names.status(text); ok {
					return status.name
				}
				return "Unknown status"
			}
			currentID, _ := current["status_id"].(string)
			if _, known := e.names.status(statusID); known || statusID == currentID {
				cover("status_id", "Status", statusID != currentID, name(currentID), name(statusID), "(another status of that name)")
			}
		}
		if title, ok := arguments["title"].(string); ok {
			before, _ := current["title"].(string)
			cover("title", "Title", title != before, cardText(before), cardText(title), "(changed in characters not shown)")
		}
		if priority, ok := arguments["priority"].(string); ok && cardPriority(priority) == priority {
			cover("priority", "Priority", cardPriority(current["priority"]) != priority, priorityLabel(current["priority"]),
				priorityLabel(priority), "")
		}
		if ids, ok := arguments["assignee_ids"]; ok {
			people := func(ids any) string {
				names := []string{}
				for _, person := range e.names.assignees(ids) {
					names = append(names, cardText(person.(map[string]any)["name"]))
				}
				if len(names) == 0 {
					return "Nobody"
				}
				return strings.Join(names, ", ")
			}
			if list, isList := ids.([]any); isList && e.names.allKnown(list) {
				cover("assignee_ids", "Assignees", !sameIDs(current["assignee_ids"], list), people(current["assignee_ids"]),
					people(list), "(other people of the same name)")
			}
		}
		if due, ok := arguments["due_at"]; ok {
			label := func(value any) string {
				if day, ok := cardDay(value).(string); ok {
					return day
				}
				return "No due date"
			}
			// a due date given as a day; a time within the day is shown as it is sent
			if day, isDay := due.(string); due == nil || (isDay && cardDay(day) == day) {
				cover("due_at", "Due", label(current["due_at"]) != label(due), label(current["due_at"]), label(due), "")
			}
		}
		if description, ok := arguments["description"].(string); ok {
			before, _ := current["description"].(string)
			clip := func(text string) string {
				if utf8.RuneCountInString(text) <= 200 {
					return text
				}
				return truncateChars(text, 199) + "…"
			}
			cover("description", "Description", description != before, clip(before), clip(description),
				"(changed after the first 200 characters)")
		}
		return map[string]any{"kind": "change", "task": card, "changes": changes, "covered": covered}
	}
	return nil
}

// sameIDs reports whether two lists of ids hold the same ids, in any order.
func sameIDs(left, right any) bool {
	set := func(value any) map[string]bool {
		out := map[string]bool{}
		list, _ := value.([]any)
		for _, item := range list {
			if text, ok := item.(string); ok {
				out[text] = true
			}
		}
		return out
	}
	a, b := set(left), set(right)
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

// withCard sets the panel's view of a result: the server's card when it has one (replacing any card field of the
// tool's own), else the view without a card field.
func withCard(result callResult, card map[string]any) callResult {
	view, err := decodeAny(json.RawMessage(result.client))
	object, isObject := view.(map[string]any)
	switch {
	case card != nil && err == nil && isObject:
		object["card"] = card
	case card != nil:
		object = map[string]any{"card": card}
		if list, ok := view.([]any); ok {
			object["summary"] = fmt.Sprintf("%d results", len(list))
		}
	case err == nil && isObject:
		if _, has := object["card"]; !has {
			return result
		}
		delete(object, "card")
	default:
		return result
	}
	result.client = jsonText(object)
	return result
}

// cardInt is a whole JSON number (decoded as json.Number or float64).
func cardInt(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case float64:
		if v == float64(int64(v)) {
			return int64(v), true
		}
	case int64:
		return v, true
	}
	return 0, false
}
