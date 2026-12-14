package assistant

// Undo for the changes Ask AI made: a user action in the panel, never a tool of the model.
//
//   - When a create_task or update_task of Ask AI runs, the server records what undoes it (UndoRecord, in the
//     conversation): the task, its version right after the change and, for an update, the previous values of the
//     fields it changed, read by the server right before the change.
//   - POST …/conversations/{id}/undo (the member's own active conversation only) undoes records of that conversation
//     with the member's own permissions: a created task goes to the trash (delete_task, restorable for 30 days), an
//     update gets its previous values back (update_task). Only while the task still has the version Ask AI's change
//     left (nobody changed it since), only within 24 hours, and only once. A created task that has sub-issues or
//     comments by then is kept: they would go to the trash with it.
//   - A change the server cannot put back exactly gets no undo, and its summary line says why (noUndo).

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/coollabsio/orbit/server/internal/platform/id"
)

const (
	// undoTTL is how long a change can be undone, in milliseconds (the conversation itself must also still live).
	undoTTL = 24 * 60 * 60 * 1000
	// maxUndoRecords is the most undo records a conversation keeps (the oldest go first).
	maxUndoRecords = 200
	// maxUndoIDs is the most ids one undo request may name.
	maxUndoIDs = 50
	// maxNotes is the most notes for the model a conversation keeps until the next message.
	maxNotes = 20
)

// restorableFields are the update_task fields an undo can set back. An update that touched anything else gets no undo:
// the parent, the recurrence or a duplicate mark have side effects an undo could not reverse, and the description is
// stored as blocks (colours, alignment, toggles, block ids) while get_task and update_task carry only its Markdown
// copy, so putting it back would lose what Markdown cannot hold.
var restorableFields = []string{"title", "status_id", "priority", "assignee_ids", "label_ids", "due_at",
	"due_start_at", "milestone_id", "cycle_id", "estimate"}

// noUndoReason is what the summary says of an applied update_task that got no undo record.
func noUndoReason(input json.RawMessage) string {
	if _, ok := objectOf(input)["description"]; ok {
		return "Ask AI cannot undo a description change: putting the old text back would lose its formatting. " +
			"Edit the task to change it back."
	}
	return "Ask AI cannot undo this change. Edit the task to change it back."
}

// versionOf reads a task version from a decoded JSON value.
func versionOf(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		version, err := number.Int64()
		return version, err == nil
	case float64:
		return int64(number), number == float64(int64(number))
	}
	return 0, false
}

// taskIDOf is the id of a task object, when it looks like an id.
func taskIDOf(task map[string]any) string {
	taskID, _ := task["id"].(string)
	if !isPathID(taskID) {
		return ""
	}
	return taskID
}

func undoKey(key any) string {
	text, _ := key.(string)
	if !isTaskKey(text) {
		return ""
	}
	return text
}

// recordCreate is the undo of a task Ask AI created: the new task and its version, from the create's own result.
func recordCreate(created map[string]any, key any, now int64) *UndoRecord {
	taskID := taskIDOf(created)
	version, ok := versionOf(created["version"])
	if taskID == "" || !ok {
		return nil
	}
	return &UndoRecord{ID: id.New().String(), Tool: "create_task", TaskID: taskID, Key: undoKey(key),
		AfterVersion: version, CreatedAt: now, ExpiresAt: now + undoTTL, State: UndoAvailable}
}

// recordUpdate is the undo of an update: before is the task as the server read it right before the update. It counts
// only when its version is the one the update was made against (expected_version), so it is exactly what the update
// replaced.
func recordUpdate(input json.RawMessage, before, after map[string]any, key any, now int64) *UndoRecord {
	arguments := objectOf(input)
	beforeVersion, ok := versionOf(before["version"])
	if !ok {
		return nil
	}
	if expected, ok := versionOf(arguments["expected_version"]); !ok || expected != beforeVersion {
		return nil
	}
	taskID := taskIDOf(after)
	if taskID == "" || taskIDOf(before) != taskID {
		return nil
	}
	// completing a recurring task makes its next occurrence, which an undo would leave behind
	if _, changesStatus := arguments["status_id"]; changesStatus && before["recurrence"] != nil {
		return nil
	}
	restore := map[string]any{}
	for name := range arguments {
		switch {
		case name == "task_id" || name == "expected_version":
		case slices.Contains(restorableFields, name):
			restore[name] = before[name]
		default:
			return nil
		}
	}
	afterVersion, ok := versionOf(after["version"])
	if len(restore) == 0 || !ok {
		return nil
	}
	return &UndoRecord{ID: id.New().String(), Tool: "update_task", TaskID: taskID, Key: undoKey(key),
		BeforeVersion: &beforeVersion, AfterVersion: afterVersion, Restore: restore, CreatedAt: now,
		ExpiresAt: now + undoTTL, State: UndoAvailable}
}

// remember adds a record and drops the oldest past maxUndoRecords.
func remember(state *ConversationState, record UndoRecord) {
	state.Undo = append(state.Undo, record)
	if extra := len(state.Undo) - maxUndoRecords; extra > 0 {
		state.Undo = slices.Clone(state.Undo[extra:])
	}
}

// undoStateWord is what the panel shows of a record now: available, undone, conflict, expired or undoing.
func undoStateWord(record UndoRecord, now int64) string {
	if record.State == UndoAvailable && now > record.ExpiresAt {
		return "expired"
	}
	return string(record.State)
}

// undoFailure is why one undo did not happen: final (the task changed or is gone), or worth another try.
type undoFailure struct {
	message string
	retry   bool
}

func (record UndoRecord) name() string {
	if record.Key != "" {
		return record.Key
	}
	return "The task"
}

func changedSince(record UndoRecord) string {
	return record.name() + " was changed after Ask AI's change (by you or someone else), so it was not undone."
}

func clipError(err error) string {
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, err.Error())
	if runes := []rune(text); len(runes) > 300 {
		text = string(runes[:300])
	}
	return text
}

func isVersionConflict(err error) bool {
	return strings.Contains(err.Error(), "version changed")
}

func isGone(err error) bool {
	lower := strings.ToLower(err.Error())
	// MCP says "Task resource is not available" for a task that is gone or out of reach
	return strings.Contains(lower, "resource is not available") || strings.Contains(lower, "not found")
}

func callObject(ctx context.Context, tools ToolRunner, name string, input map[string]any) (map[string]any, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	value, err := tools.Call(ctx, name, encoded)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeAny(value)
	if err != nil {
		return nil, err
	}
	object, _ := decoded.(map[string]any)
	return object, nil
}

// laterUndo is, when the next Ask AI change to the same task was undone already, the version that change was made
// against and the version its undo left: then this change may follow while the task still has the version that undo
// left.
type laterUndo struct{ madeAgainst, left int64 }

// undoOne undoes one record as the member. It returns the task's version after an update's undo (none for a create).
func undoOne(ctx context.Context, tools ToolRunner, record UndoRecord, after *laterUndo) (*int64, *undoFailure) {
	current, err := callObject(ctx, tools, "get_task", map[string]any{"task_id": record.TaskID})
	if err != nil {
		if isGone(err) {
			return nil, &undoFailure{message: record.name() + " is no longer there (it was deleted or moved to the " +
				"trash) or you can no longer open it, so there is nothing to undo."}
		}
		return nil, &undoFailure{message: record.name() + " could not be read: " + clipError(err), retry: true}
	}
	version, ok := versionOf(current["version"])
	if !ok {
		return nil, &undoFailure{message: record.name() + " could not be read.", retry: true}
	}
	unchanged := version == record.AfterVersion
	if after != nil {
		// the later change is undone: the task must be as that undo left it, and that change was made on top of
		// this one
		unchanged = after.madeAgainst == record.AfterVersion && version == after.left
	}
	if !unchanged {
		return nil, &undoFailure{message: changedSince(record)}
	}
	failed := func(err error) *undoFailure {
		switch {
		case isVersionConflict(err):
			return &undoFailure{message: changedSince(record)}
		case isGone(err):
			return &undoFailure{message: record.name() + " is no longer there, so there is nothing to undo."}
		}
		return &undoFailure{message: record.name() + " could not be undone: " + clipError(err), retry: true}
	}
	if record.Tool == "create_task" {
		// a sub-issue someone added since would go to the trash with it
		children, err := callObject(ctx, tools, "list_tasks", map[string]any{"parent_task_id": record.TaskID, "limit": 1})
		if err != nil {
			return nil, &undoFailure{message: record.name() + " could not be checked: " + clipError(err), retry: true}
		}
		if items, _ := children["items"].([]any); len(items) > 0 {
			return nil, &undoFailure{message: record.name() + " has sub-issues now, so it was not moved to the " +
				"trash. Delete it yourself if you want it gone."}
		}
		// comments (anyone's: a comment does not change the task's version) would go to the trash with it
		comments, err := callObject(ctx, tools, "list_comments", map[string]any{"task_id": record.TaskID, "limit": 1})
		if err != nil {
			return nil, &undoFailure{message: record.name() + " could not be checked: " + clipError(err), retry: true}
		}
		if items, _ := comments["items"].([]any); len(items) > 0 {
			return nil, &undoFailure{message: record.name() + " has comments now, so it was not moved to the " +
				"trash. Delete it yourself if you want it gone."}
		}
		if _, err := callObject(ctx, tools, "delete_task", map[string]any{"task_id": record.TaskID,
			"expected_version": version, "permanent": false}); err != nil {
			return nil, failed(err)
		}
		switch trashCheck(ctx, tools, record.TaskID) {
		case trashRestored:
			// a sub-issue was added between the check and the delete: it was all put back as it was
			return nil, &undoFailure{message: record.name() + " got sub-issues while it was being undone, so it was " +
				"put back from the trash. Delete it yourself if you want it gone."}
		case trashRestoreFailed:
			return nil, &undoFailure{message: record.name() + " got sub-issues while it was being undone and went " +
				"to the trash with them; Orbit could not put it back. Check the trash and restore it there if you " +
				"need them."}
		case trashUnknown:
			// in the trash, but whether sub-issues went with it is not known: never reported as a clean undo
			return nil, &undoFailure{message: record.name() + " was moved to the trash, but Orbit could not check " +
				"whether sub-issues went with it. Check the trash."}
		}
		return nil, nil
	}
	arguments := map[string]any{}
	for name, value := range record.Restore {
		arguments[name] = value
	}
	arguments["task_id"] = record.TaskID
	arguments["expected_version"] = version
	updated, err := callObject(ctx, tools, "update_task", arguments)
	if err != nil {
		return nil, failed(err)
	}
	if left, ok := versionOf(updated["version"]); ok {
		return &left, nil
	}
	return nil, nil
}

type trashOutcome int

const (
	// trashAlone: the task went to the trash alone.
	trashAlone trashOutcome = iota + 1
	// trashRestored: sub-issues went with it, and the task was restored with them.
	trashRestored
	// trashRestoreFailed: sub-issues went with it, and the restore failed.
	trashRestoreFailed
	// trashUnknown: the trash could not be read, or the task was not found in it (only its first 3 pages of 100,
	// newest first, are searched: a task trashed a moment ago is on the first one, so "not found" means something
	// else happened).
	trashUnknown
)

// trashCheck tells, after an undo moved a task to the trash, whether sub-issues went with it (one was added after the
// check). If so, the task is restored with them.
func trashCheck(ctx context.Context, tools ToolRunner, taskID string) trashOutcome {
	cursor := ""
	for range 3 {
		input := map[string]any{"limit": 100}
		if cursor != "" {
			input["cursor"] = cursor
		}
		page, err := callObject(ctx, tools, "list_task_trash", input)
		if err != nil {
			return trashUnknown
		}
		items, _ := page["items"].([]any)
		for _, raw := range items {
			item, _ := raw.(map[string]any)
			if item == nil || item["id"] != taskID {
				continue
			}
			if count, _ := versionOf(item["trashed_descendant_count"]); count == 0 {
				return trashAlone
			}
			if _, err := callObject(ctx, tools, "restore_task", map[string]any{"task_id": taskID,
				"expected_version": item["version"]}); err != nil {
				return trashRestoreFailed
			}
			return trashRestored
		}
		cursor, _ = page["next_cursor"].(string)
		if cursor == "" {
			return trashUnknown
		}
	}
	return trashUnknown
}

// UndoResult is what one id of an undo request came to.
type UndoResult struct {
	ID string `json:"id"`
	// Outcome is undone, conflict, expired, already_undone, not_found, uncertain or failed.
	Outcome string `json:"outcome"`
	Message string `json:"message"`
	// Attempted: the undo was tried on the task (not refused from its stored state); it gets an audit row, which
	// names the task and the change undone (Tool).
	Attempted bool   `json:"-"`
	TaskID    string `json:"-"`
	Tool      string `json:"-"`
}

const unsavedUndo = "Not undone: the conversation could not be saved. Try again."

// undo undoes the records ids names (newest first, so "Undo all" can take back two changes to the same task), with
// the member's tools. Each record is set to undoing and saved before its effect, so it never runs twice. It returns
// one result per id, in the order they were asked.
func undo(ctx context.Context, state *ConversationState, ids []string, tools ToolRunner,
	save func(*ConversationState) bool, now int64) []UndoResult {
	results := []UndoResult{}
	type position struct {
		at int
		id string
	}
	positions := []position{}
	seen := map[string]bool{}
	for _, requested := range ids {
		if seen[requested] {
			continue
		}
		seen[requested] = true
		at := slices.IndexFunc(state.Undo, func(record UndoRecord) bool { return record.ID == requested })
		if at < 0 {
			results = append(results, UndoResult{ID: requested, Outcome: "not_found",
				Message: "This change cannot be undone here."})
			continue
		}
		positions = append(positions, position{at, requested})
	}
	slices.SortFunc(positions, func(a, b position) int { return b.at - a.at })
	undone := []string{}
	broken := false
	for _, next := range positions {
		record := state.Undo[next.at]
		refuse := func(outcome, message string) {
			results = append(results, UndoResult{ID: next.id, Outcome: outcome, Message: message})
		}
		switch {
		case broken:
			refuse("failed", unsavedUndo)
			continue
		case record.State == UndoUndone:
			refuse("already_undone", "This change was already undone.")
			continue
		case record.State == UndoUndoing:
			refuse("uncertain", fmt.Sprintf("An earlier undo of this change was cut off. Check %s before you try "+
				"anything else.", record.name()))
			continue
		case record.State == UndoConflict:
			refuse("conflict", changedSince(record))
			continue
		case now > record.ExpiresAt:
			refuse("expired", "Changes can be undone for 24 hours only; this one is older.")
			continue
		}
		// a later change by Ask AI to the same task goes first; once it is undone, this one may follow
		var after *laterUndo
		laterAt := slices.IndexFunc(state.Undo[next.at+1:], func(other UndoRecord) bool {
			return other.TaskID == record.TaskID
		})
		if laterAt >= 0 {
			later := state.Undo[next.at+1+laterAt]
			switch {
			case later.State == UndoUndone && later.BeforeVersion != nil && later.UndoneVersion != nil:
				after = &laterUndo{madeAgainst: *later.BeforeVersion, left: *later.UndoneVersion}
			case later.State == UndoUndone:
				refuse("conflict", changedSince(record))
				continue
			case later.State == UndoAvailable && now <= later.ExpiresAt:
				refuse("conflict", record.name()+" was changed again by Ask AI after this change; undo that later "+
					"change first.")
				continue
			default:
				refuse("conflict", record.name()+" was changed again by Ask AI after this change, and that later "+
					"change can no longer be undone, so this one cannot either.")
				continue
			}
		}
		state.Undo[next.at].State = UndoUndoing
		if !save(state) {
			state.Undo[next.at].State = UndoAvailable
			broken = true
			refuse("failed", unsavedUndo)
			continue
		}
		left, failure := undoOne(ctx, tools, record, after)
		switch {
		case failure == nil:
			state.Undo[next.at].State = UndoUndone
			state.Undo[next.at].UndoneVersion = left
			message := record.name() + " has its previous values again."
			note := "update of " + record.name() + " (its previous values are back)"
			if record.Tool == "create_task" {
				message = record.name() + " was moved to the trash."
				note = "created task " + record.name() + " (now in the trash)"
			}
			undone = append(undone, note)
			results = append(results, UndoResult{ID: next.id, Outcome: "undone", Message: message, Attempted: true,
				TaskID: record.TaskID, Tool: record.Tool})
		case failure.retry:
			state.Undo[next.at].State = UndoAvailable
			results = append(results, UndoResult{ID: next.id, Outcome: "failed", Message: failure.message,
				Attempted: true, TaskID: record.TaskID, Tool: record.Tool})
		default:
			state.Undo[next.at].State = UndoConflict
			results = append(results, UndoResult{ID: next.id, Outcome: "conflict", Message: failure.message,
				Attempted: true, TaskID: record.TaskID, Tool: record.Tool})
		}
	}
	if len(undone) > 0 {
		state.Notes = append(state.Notes, "The user undid these changes you made earlier in this conversation: "+
			strings.Join(undone, "; ")+". Read the tasks again before you rely on them, and do not redo these "+
			"changes unless the user asks.")
		// a long chat does not pile up notes
		if extra := len(state.Notes) - maxNotes; extra > 0 {
			state.Notes = slices.Clone(state.Notes[extra:])
		}
	}
	order := func(result UndoResult) int { return slices.Index(ids, result.ID) }
	slices.SortStableFunc(results, func(a, b UndoResult) int { return order(a) - order(b) })
	return results
}
