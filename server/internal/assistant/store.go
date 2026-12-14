package assistant

// Ask AI conversations, kept server-side for their member only: one active conversation per user and workspace (the
// one the panel shows) and the archived ones of the history. Each holds its transcript (what the model sees), its
// AG-UI messages (what a reload or the history shows), the approval waiting for the user (with the exact arguments,
// which are never taken back from the client) and the tools the user allowed for the conversation. A lease makes sure
// a conversation has one run at a time, over every server of the database. Only the active conversation runs:
// switching away retires its waiting approval (retire in engine.go), so an old approval can never be applied later.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coollabsio/orbit/server/internal/audit"
	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/jsonx"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
)

const (
	// conversationTTL is how long a conversation is kept after its last use (the history's retention).
	conversationTTL = 30 * 24 * 60 * 60 * 1000
	// idleWindow: the panel opens the active conversation only while it was used within this time; after that a new
	// chat starts and the old one stays in the history.
	idleWindow = 6 * 60 * 60 * 1000
	// maxConversations is the most conversations kept per member and workspace; a new chat prunes the oldest.
	maxConversations = 100
	// titleRunes: a derived title is the first message cut to this many characters.
	titleRunes = 80
	// maxTitleRunes is the longest title a member may give a conversation.
	maxTitleRunes = 120
	// maxStateBytes: a conversation whose state grows past this takes no new messages ("start a new chat").
	maxStateBytes = 2 * 1024 * 1024
)

// ConversationState is everything a conversation keeps.
type ConversationState struct {
	// Transcript is what the model sees, in its provider-neutral form.
	Transcript []Message `json:"transcript"`
	// Display is the AG-UI messages, as the client showed them.
	Display []map[string]any `json:"display"`
	// AllowedTools are the change tools the user allowed for the rest of the conversation.
	AllowedTools map[string]bool `json:"allowed_tools"`
	// LoadedTools are the tools the model loaded with load_tools.
	LoadedTools map[string]bool `json:"loaded_tools"`
	Pending     *Pending        `json:"pending"`
	// Turn holds the counters of the current user message (they reset with each new message).
	Turn TurnState `json:"turn"`
	// Applying is the approved change being made right now (its tool_use id), saved before the effect.
	Applying string `json:"applying,omitempty"`
	// Nonce tags the untrusted content of this conversation (prompt.go).
	Nonce string `json:"nonce"`
	// Undo is what the user can undo of the changes Ask AI made in this conversation (undo.go), oldest first.
	Undo []UndoRecord `json:"undo,omitempty"`
	// Notes are Orbit's own notes for the model, sent with the next user message (the changes the user undid).
	Notes []string `json:"notes,omitempty"`
}

func (s *ConversationState) normalize() {
	if s.Transcript == nil {
		s.Transcript = []Message{}
	}
	if s.Display == nil {
		s.Display = []map[string]any{}
	}
	if s.AllowedTools == nil {
		s.AllowedTools = map[string]bool{}
	}
	if s.LoadedTools == nil {
		s.LoadedTools = map[string]bool{}
	}
}

// TurnState is the counters of one user message.
type TurnState struct {
	ModelTurns int `json:"model_turns"`
	ToolCalls  int `json:"tool_calls"`
	// Nudged: the honesty correction was sent for this message.
	Nudged bool `json:"nudged"`
	// Wrote: a change was made for this message.
	Wrote bool `json:"wrote"`
	// NoFollow: a change ran without an approval card in this message, so no page opens until the next message.
	NoFollow bool `json:"no_follow"`
	// Changes are the changes made for this message (changeEntry), for the summary card at its end.
	Changes []map[string]any `json:"changes,omitempty"`
}

// Pending is a tool call waiting for the user's approval, and the rest of its model turn.
type Pending struct {
	InterruptID string          `json:"interrupt_id"`
	ToolUseID   string          `json:"tool_use_id"`
	Name        string          `json:"name"`
	Input       json.RawMessage `json:"input"`
	Risk        Risk            `json:"risk"`
	ExpiresAt   int64           `json:"expires_at"`
	// MessageID is the AG-UI assistant message the call belongs to.
	MessageID string `json:"message_id"`
	// Interrupt is the interrupt as sent, so a reload shows the same approval card.
	Interrupt map[string]any `json:"interrupt"`
	// Queue is the tool calls of the same model turn after this one, not run yet.
	Queue []Block `json:"queue"`
	// Results are the results already made for this model turn.
	Results []Block `json:"results"`
	// Batch is a batch of changes (propose_changes) waiting as one approval: each item with the exact arguments the
	// server stored when it was proposed. Nil for a single change.
	Batch []BatchItem `json:"batch,omitempty"`
}

// BatchItem is one change of a waiting batch. Its id is made by the server; the client only names ids it approves.
type BatchItem struct {
	ID    string          `json:"id"`
	Tool  string          `json:"tool"`
	Input json.RawMessage `json:"input"`
	Risk  Risk            `json:"risk"`
	// Subject is the task it is about, from the server's preview ({key, title}), for the summary of a change that was
	// not made.
	Subject map[string]any `json:"subject,omitempty"`
}

// UndoState is where an undo record stands.
type UndoState string

const (
	UndoAvailable UndoState = "available"
	// UndoUndoing is saved before the undo's effect: an undo cut off by a crash is never run twice.
	UndoUndoing UndoState = "undoing"
	UndoUndone  UndoState = "undone"
	// UndoConflict: the task changed after Ask AI's change (or is gone), so it can no longer be undone.
	UndoConflict UndoState = "conflict"
)

// UndoRecord is a change Ask AI made that the user may undo (undo.go), recorded by the server when the change ran.
type UndoRecord struct {
	ID string `json:"id"`
	// Tool is create_task or update_task.
	Tool   string `json:"tool"`
	TaskID string `json:"task_id"`
	// Key is the task's key (GEN-12) when known, for messages.
	Key string `json:"key,omitempty"`
	// BeforeVersion is the task's version before the change (none for a create).
	BeforeVersion *int64 `json:"before_version,omitempty"`
	// AfterVersion is the task's version right after the change: the undo runs only while the task still has it.
	AfterVersion int64 `json:"after_version"`
	// Restore is, for an update, the previous values of the fields it changed, as update_task arguments.
	Restore   map[string]any `json:"restore,omitempty"`
	CreatedAt int64          `json:"created_at"`
	ExpiresAt int64          `json:"expires_at"`
	State     UndoState      `json:"state"`
	// UndoneVersion is the task's version right after this change was undone (an update's undo; none for a create,
	// whose task went to the trash). An earlier change to the same task may be undone next, in this request or a
	// later one, while the task still has it.
	UndoneVersion *int64 `json:"undone_version,omitempty"`
}

// Conversation is one stored conversation.
type Conversation struct {
	ID          id.ID
	WorkspaceID id.ID
	UserID      id.ID
	State       ConversationState
	ExpiresAt   int64
	// BusyUntil: a run holds the conversation until this time.
	BusyUntil *int64
	// Model is the model the member picked for this chat (nil: the workspace's model). Each run checks it against the
	// workspace's allowed models again (RunModel).
	Model *string
	// Title is the first message, cut short, or the member's own name for the chat; nil before the first message.
	Title        *string
	MessageCount int64
	// Active: the member's current conversation in the workspace (the others are history).
	Active    bool
	CreatedAt int64
	UpdatedAt int64
}

// Summary is a conversation as the history lists it (no transcript).
type Summary struct {
	ID           id.ID
	Title        *string
	MessageCount int64
	Active       bool
	CreatedAt    int64
	UpdatedAt    int64
}

// Cursor is the position after the last row of a history page.
type Cursor struct {
	UpdatedAt int64
	ID        id.ID
}

// String is the cursor as the API gives it: "<updated_at>.<id>".
func (c Cursor) String() string { return strconv.FormatInt(c.UpdatedAt, 10) + "." + c.ID.String() }

// ParseCursor reads a cursor of String; false when it is not one.
func ParseCursor(raw string) (Cursor, bool) {
	at, rawID, ok := strings.Cut(raw, ".")
	if !ok {
		return Cursor{}, false
	}
	updatedAt, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return Cursor{}, false
	}
	conversationID, err := id.Parse(rawID)
	if err != nil {
		return Cursor{}, false
	}
	return Cursor{UpdatedAt: updatedAt, ID: conversationID}, true
}

// SwitchResult is what switching to a conversation (a new one, or one of the history) did.
type SwitchResult int

const (
	Switched SwitchResult = iota
	// SwitchBusy: a run holds one of the member's conversations: stop it first.
	SwitchBusy
	// SwitchNotFound: no such conversation for this member (or it expired).
	SwitchNotFound
)

// deriveTitle is the title a conversation gets from its first message: line breaks and tabs become spaces, the text
// is trimmed and cut at titleRunes (the migration that made the history uses the same rule). nil when it is empty.
func deriveTitle(text string) *string {
	flat := strings.Trim(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(text), " ")
	if flat == "" {
		return nil
	}
	if utf8.RuneCountInString(flat) <= titleRunes {
		return &flat
	}
	cut := strings.TrimRight(string([]rune(flat)[:titleRunes-1]), " ") + "…"
	return &cut
}

// CleanTitle is a title the member typed: runs of whitespace become one space. false when it is empty, too long, or
// holds a control or bidi character.
func CleanTitle(text string) (string, bool) {
	for _, r := range text {
		if (unicode.IsControl(r) && !unicode.IsSpace(r)) || unicode.Is(unicode.Bidi_Control, r) {
			return "", false
		}
	}
	title := strings.Join(strings.Fields(text), " ")
	if title == "" || utf8.RuneCountInString(title) > maxTitleRunes {
		return "", false
	}
	return title, true
}

// firstMessageTitle is the title of a conversation's first user message, as the panel shows it.
func firstMessageTitle(state *ConversationState) *string {
	for _, message := range state.Display {
		if message["role"] != "user" {
			continue
		}
		text, _ := message["content"].(string)
		return deriveTitle(text)
	}
	return nil
}

// messageCount is the user and assistant messages the panel shows.
func messageCount(state *ConversationState) int64 {
	var count int64
	for _, message := range state.Display {
		if role := message["role"]; role == "user" || role == "assistant" {
			count++
		}
	}
	return count
}

// retiredJSON is the state as retire leaves it, encoded; not valid when retiring changes nothing.
func retiredJSON(state ConversationState) (sql.NullString, error) {
	if !retire(&state) {
		return sql.NullString{}, nil
	}
	encoded, err := encodeState(&state)
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: string(encoded), Valid: true}, nil
}

// Store keeps the conversations.
type Store struct {
	db *db.Database
}

func NewStore(database *db.Database) *Store { return &Store{db: database} }

const conversationColumns = "id, workspace_id, user_id, state_json, expires_at, run_until, model, title, " +
	"message_count, active, created_at, updated_at"

const summaryColumns = "id, title, message_count, active, created_at, updated_at"

func scanConversation(row interface{ Scan(...any) error }) (*Conversation, error) {
	var c Conversation
	var state string
	var busy sql.NullInt64
	var model, title sql.NullString
	var active int64
	if err := row.Scan(&c.ID, &c.WorkspaceID, &c.UserID, &state, &c.ExpiresAt, &busy, &model, &title, &c.MessageCount,
		&active, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	if model.Valid {
		c.Model = &model.String
	}
	if title.Valid {
		c.Title = &title.String
	}
	c.Active = active == 1
	decoded, err := decodeState([]byte(state))
	if err != nil {
		return nil, err
	}
	c.State = decoded
	if busy.Valid {
		c.BusyUntil = &busy.Int64
	}
	return &c, nil
}

func decodeState(data []byte) (ConversationState, error) {
	var state ConversationState
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&state); err != nil {
		return state, err
	}
	state.normalize()
	return state, nil
}

func encodeState(state *ConversationState) ([]byte, error) {
	state.normalize()
	return jsonx.Marshal(state)
}

func optional(c *Conversation, err error) (*Conversation, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func scanSummary(row interface{ Scan(...any) error }) (Summary, error) {
	var summary Summary
	var title sql.NullString
	var active int64
	if err := row.Scan(&summary.ID, &title, &summary.MessageCount, &active, &summary.CreatedAt,
		&summary.UpdatedAt); err != nil {
		return summary, err
	}
	if title.Valid {
		summary.Title = &title.String
	}
	summary.Active = active == 1
	return summary, nil
}

// Current is the conversation the panel opens: the user's active one in the workspace, while it was used within
// idleWindow (after that the panel starts a new chat; the old one stays in the history).
func (s *Store) Current(ctx context.Context, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, error) {
	return optional(scanConversation(s.db.Pool().QueryRowContext(ctx, "SELECT "+conversationColumns+
		" FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2 AND active = 1 AND expires_at > $3 "+
		"AND updated_at > $4", workspaceID, userID, now, now.Int64()-idleWindow)))
}

// Get is the conversation, only for its own user and workspace, while it is kept (active or not).
func (s *Store) Get(ctx context.Context, conversationID, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, error) {
	return optional(scanConversation(s.db.Pool().QueryRowContext(ctx, "SELECT "+conversationColumns+
		" FROM assistant_conversations WHERE id = $1 AND workspace_id = $2 AND user_id = $3 AND expires_at > $4",
		conversationID, workspaceID, userID, now)))
}

// GetActive is the conversation only while it is the user's active one: the only one a run may use.
func (s *Store) GetActive(ctx context.Context, conversationID, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, error) {
	c, err := s.Get(ctx, conversationID, workspaceID, userID, now)
	if err != nil || c == nil || !c.Active {
		return nil, err
	}
	return c, nil
}

// List is the user's own conversations in the workspace that have messages, newest use first, after the before
// cursor. It asks for one more than limit, so the caller knows whether another page follows.
func (s *Store) List(ctx context.Context, workspaceID, userID id.ID, before *Cursor, limit int64, now timestamp.Millis) ([]Summary, error) {
	query := db.NewSqlBuilder("SELECT " + summaryColumns + " FROM assistant_conversations WHERE workspace_id = ")
	query.PushBind(workspaceID).Push(" AND user_id = ").PushBind(userID).
		Push(" AND message_count > 0 AND expires_at > ").PushBind(now)
	if before != nil {
		query.Push(" AND (updated_at < ").PushBind(before.UpdatedAt).Push(" OR (updated_at = ").
			PushBind(before.UpdatedAt).Push(" AND id < ").PushBind(before.ID).Push("))")
	}
	query.Push(" ORDER BY updated_at DESC, id DESC LIMIT ").PushBind(limit + 1)
	rows, err := s.db.Pool().QueryContext(ctx, query.SQL(), query.Args()...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []Summary{}
	for rows.Next() {
		summary, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

// Create starts a new conversation. The user's active one is archived (deleted when it has no messages) and its
// waiting approval expires; expired conversations of the workspace go, and the user's oldest ones beyond
// maxConversations. It returns nil while a run holds one of the user's conversations.
func (s *Store) Create(ctx context.Context, workspaceID, userID id.ID, nonce string, now timestamp.Millis) (*Conversation, error) {
	c, result, err := s.switchTo(ctx, workspaceID, userID, nil, nonce, now)
	if err != nil || result != Switched {
		return nil, err
	}
	return c, nil
}

// Resume makes one of the user's earlier conversations the active one again (it moves to the top of the history).
// The conversation that was active is archived as by Create.
func (s *Store) Resume(ctx context.Context, conversationID, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, SwitchResult, error) {
	return s.switchTo(ctx, workspaceID, userID, &conversationID, "", now)
}

// switchTo makes target (nil: a new conversation) the user's active conversation. The states are read and retired
// before the write transaction (they can be large); inside it, the versions read are checked again. A run that saved
// in between, or another switch (another tab), makes the check fail: the switch starts over.
func (s *Store) switchTo(ctx context.Context, workspaceID, userID id.ID, target *id.ID, nonce string,
	now timestamp.Millis) (*Conversation, SwitchResult, error) {
	for attempt := 0; attempt < 3; attempt++ {
		active, err := optional(scanConversation(s.db.Pool().QueryRowContext(ctx, "SELECT "+conversationColumns+
			" FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2 AND active = 1",
			workspaceID, userID)))
		if err != nil {
			return nil, 0, err
		}
		// what continuing starts from: the conversation retired as well (an approval that still waits in it
		// expires; "Allow in this chat" ends)
		var resumed *Conversation
		var resumedJSON sql.NullString
		if target != nil {
			if resumed, err = s.Get(ctx, *target, workspaceID, userID, now); err != nil {
				return nil, 0, err
			}
			if resumed == nil {
				return nil, SwitchNotFound, nil
			}
			if resumedJSON, err = retiredJSON(resumed.State); err != nil {
				return nil, 0, err
			}
		}
		var retiring *Conversation
		var retiringJSON sql.NullString
		if active != nil && (target == nil || active.ID != *target) {
			retiring = active
			if retiringJSON, err = retiredJSON(active.State); err != nil {
				return nil, 0, err
			}
		}
		c, result, retry, err := s.switchIn(ctx, workspaceID, userID, retiring, retiringJSON, resumed, resumedJSON,
			nonce, now)
		if err != nil || !retry {
			return c, result, err
		}
	}
	return nil, SwitchBusy, nil
}

// switchIn is the write transaction of switchTo; retry when what was read changed meanwhile.
func (s *Store) switchIn(ctx context.Context, workspaceID, userID id.ID, retiring *Conversation, retiringJSON sql.NullString,
	resumed *Conversation, resumedJSON sql.NullString, nonce string, now timestamp.Millis) (*Conversation, SwitchResult, bool, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()
	var busy db.Flag
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM assistant_conversations WHERE workspace_id = $1 "+
		"AND user_id = $2 AND run_until IS NOT NULL AND run_until > $3)", workspaceID, userID, now).Scan(&busy); err != nil {
		return nil, 0, false, err
	}
	if busy {
		return nil, SwitchBusy, false, nil
	}
	// the active conversation must still be the one read (none, or the same version)
	var nowActive struct {
		id        id.ID
		updatedAt int64
	}
	err = tx.QueryRowContext(ctx, "SELECT id, updated_at FROM assistant_conversations WHERE workspace_id = $1 "+
		"AND user_id = $2 AND active = 1", workspaceID, userID).Scan(&nowActive.id, &nowActive.updatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, err
	}
	found := err == nil
	expected := retiring
	if expected == nil && resumed != nil && resumed.Active {
		expected = resumed
	}
	if found != (expected != nil) || (found && (nowActive.id != expected.ID || nowActive.updatedAt != expected.UpdatedAt)) {
		return nil, 0, true, nil
	}
	// what the retired chats' approvals dropped unanswered counts as declined
	for _, switched := range []struct {
		c       *Conversation
		retired sql.NullString
	}{{retiring, retiringJSON}, {resumed, resumedJSON}} {
		if switched.c != nil && switched.retired.Valid {
			if err := auditDropped(ctx, tx, switched.c, pendingChanges(&switched.c.State), now); err != nil {
				return nil, 0, false, err
			}
		}
	}
	if retiring != nil {
		// archived: no run holds it any more, and none may (only the active one runs)
		if retiring.MessageCount == 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM assistant_conversations WHERE id = $1", retiring.ID); err != nil {
				return nil, 0, false, err
			}
		} else if _, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET active = 0, run_id = NULL, "+
			"run_until = NULL, stop_run_id = NULL, state_json = COALESCE($1, state_json) WHERE id = $2",
			retiringJSON, retiring.ID); err != nil {
			return nil, 0, false, err
		}
	}
	if resumed == nil {
		c, err := s.insert(ctx, tx, workspaceID, userID, nonce, now)
		if err != nil {
			return nil, 0, false, err
		}
		return c, Switched, false, tx.Commit()
	}
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET active = 1, updated_at = $1, "+
		"expires_at = $2, run_id = NULL, run_until = NULL, stop_run_id = NULL, state_json = COALESCE($3, state_json) "+
		"WHERE id = $4 AND updated_at = $5 AND expires_at > $1",
		now, now.Int64()+conversationTTL, resumedJSON, resumed.ID, resumed.UpdatedAt)
	if err != nil {
		return nil, 0, false, err
	}
	if updated, err := result.RowsAffected(); err != nil {
		return nil, 0, false, err
	} else if updated != 1 {
		// changed (or deleted) since it was read
		return nil, 0, true, nil
	}
	c, err := scanConversation(tx.QueryRowContext(ctx, "SELECT "+conversationColumns+
		" FROM assistant_conversations WHERE id = $1", resumed.ID))
	if err != nil {
		return nil, 0, false, err
	}
	return c, Switched, false, tx.Commit()
}

// insert adds a new active conversation, drops the workspace's expired ones and keeps the user's newest
// maxConversations.
func (s *Store) insert(ctx context.Context, tx *sql.Tx, workspaceID, userID id.ID, nonce string, now timestamp.Millis) (*Conversation, error) {
	state := ConversationState{Nonce: nonce}
	encoded, err := encodeState(&state)
	if err != nil {
		return nil, err
	}
	conversationID := id.New()
	expiresAt := now.Int64() + conversationTTL
	if _, err := tx.ExecContext(ctx, "DELETE FROM assistant_conversations WHERE workspace_id = $1 AND expires_at <= $2 "+
		"AND (run_until IS NULL OR run_until <= $2)", workspaceID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, "+
		"created_at, updated_at, expires_at, message_count, active) VALUES ($1, $2, $3, $4, $5, $5, $6, 0, 1)",
		conversationID, workspaceID, userID, string(encoded), now, expiresAt); err != nil {
		return nil, err
	}
	// the cap: the newest maxConversations stay (the new one among them)
	if _, err := tx.ExecContext(ctx, "DELETE FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2 "+
		"AND active = 0 AND id NOT IN (SELECT id FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2 "+
		"ORDER BY updated_at DESC, id DESC LIMIT $3)", workspaceID, userID, int64(maxConversations)); err != nil {
		return nil, err
	}
	return &Conversation{ID: conversationID, WorkspaceID: workspaceID, UserID: userID, State: state,
		ExpiresAt: expiresAt, Active: true, CreatedAt: now.Int64(), UpdatedAt: now.Int64()}, nil
}

// Rename gives one of the user's conversations a title of their own. nil when there is no such conversation for them.
func (s *Store) Rename(ctx context.Context, conversationID, workspaceID, userID id.ID, title string, now timestamp.Millis) (*Summary, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET title = $1 WHERE id = $2 AND workspace_id = $3 "+
		"AND user_id = $4 AND expires_at > $5", title, conversationID, workspaceID, userID, now)
	if err != nil {
		return nil, err
	}
	if renamed, err := result.RowsAffected(); err != nil || renamed != 1 {
		return nil, err
	}
	summary, err := scanSummary(tx.QueryRowContext(ctx, "SELECT "+summaryColumns+
		" FROM assistant_conversations WHERE id = $1", conversationID))
	if err != nil {
		return nil, err
	}
	return &summary, tx.Commit()
}

// SetModel sets the chat's model (nil: the workspace's model), only on the user's own active conversation; false when
// there is none. The caller checks the model against the workspace's allowed models first. It is a column of its own,
// so a run that saves its state at the end does not undo it.
func (s *Store) SetModel(ctx context.Context, conversationID, workspaceID, userID id.ID, model *string,
	now timestamp.Millis) (bool, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET model = $1 WHERE id = $2 AND workspace_id = $3 "+
		"AND user_id = $4 AND active = 1 AND expires_at > $5", model, conversationID, workspaceID, userID, now)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return changed == 1, tx.Commit()
}

// ClearModel clears the chat's model when it is still model (an admin took it off the allowed list); true when this
// call cleared it, so the member is told once.
func (s *Store) ClearModel(ctx context.Context, c *Conversation, model string) (bool, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, c.WorkspaceID.String())
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET model = NULL WHERE id = $1 AND model = $2",
		c.ID, model)
	if err != nil {
		return false, err
	}
	cleared, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return cleared == 1, tx.Commit()
}

// Delete deletes one of the user's conversations for good (the active one too), unless a run holds it. It returns
// SwitchNotFound when there is no such conversation for them, SwitchBusy while a run holds it.
func (s *Store) Delete(ctx context.Context, conversationID, workspaceID, userID id.ID, now timestamp.Millis) (SwitchResult, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var until sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT run_until FROM assistant_conversations WHERE id = $1 AND workspace_id = $2 "+
		"AND user_id = $3 AND expires_at > $4", conversationID, workspaceID, userID, now).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return SwitchNotFound, nil
	}
	if err != nil {
		return 0, err
	}
	if until.Valid && until.Int64 > now.Int64() {
		return SwitchBusy, nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM assistant_conversations WHERE id = $1", conversationID); err != nil {
		return 0, err
	}
	return Switched, tx.Commit()
}

// Lease takes the conversation for one run until until; false when another run holds it or it is no longer the
// user's active conversation.
func (s *Store) Lease(ctx context.Context, c *Conversation, runID string, until int64, now timestamp.Millis) (bool, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, c.WorkspaceID.String())
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET run_id = $1, run_until = $2, "+
		"stop_run_id = NULL WHERE id = $3 AND active = 1 AND (run_until IS NULL OR run_until <= $4)", runID, until, c.ID, now)
	if err != nil {
		return false, err
	}
	taken, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return taken == 1, tx.Commit()
}

// Save saves the state (it slides the expiry, sets the title from the first message unless there is one, and the
// message count); with release, it also ends the run's lease, else it renews the lease
// until renewUntil (a run that is still saving is still alive). It returns false when this run no longer holds the
// conversation, so nothing was saved.
func (s *Store) Save(ctx context.Context, c *Conversation, state *ConversationState, runID string, release bool,
	renewUntil int64, now timestamp.Millis) (bool, error) {
	return s.SaveAuditing(ctx, c, state, runID, release, renewUntil, nil, now)
}

// SaveAuditing is Save, with an assistant.change audit row (declined) for each change of dropped written in the same
// transaction, only when the state is saved: a retired approval is audited exactly once.
func (s *Store) SaveAuditing(ctx context.Context, c *Conversation, state *ConversationState, runID string,
	release bool, renewUntil int64, dropped []string, now timestamp.Millis) (bool, error) {
	encoded, err := encodeState(state)
	if err != nil {
		return false, err
	}
	var releaseFlag int64
	if release {
		releaseFlag = 1
	}
	tx, err := s.db.WorkspaceTransaction(ctx, c.WorkspaceID.String())
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET state_json = $1, updated_at = $2, "+
		"expires_at = $3, run_id = CASE WHEN CAST($4 AS BIGINT) = 1 THEN NULL ELSE run_id END, "+
		"run_until = CASE WHEN CAST($4 AS BIGINT) = 1 THEN NULL ELSE CAST($7 AS BIGINT) END, "+
		"title = COALESCE(title, $8), message_count = $9 WHERE id = $5 AND run_id = $6 AND active = 1",
		string(encoded), now, now.Int64()+conversationTTL, releaseFlag, c.ID, runID, renewUntil,
		titleArg(firstMessageTitle(state)), messageCount(state))
	if err != nil {
		return false, err
	}
	saved, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if saved == 1 {
		if err := auditDropped(ctx, tx, c, dropped, now); err != nil {
			return false, err
		}
	}
	return saved == 1, tx.Commit()
}

// Release ends a lease without saving anything (the state stays as the last save left it).
func (s *Store) Release(ctx context.Context, c *Conversation, runID string) error {
	tx, err := s.db.WorkspaceTransaction(ctx, c.WorkspaceID.String())
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET run_id = NULL, run_until = NULL "+
		"WHERE id = $1 AND run_id = $2", c.ID, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// auditDropped writes an assistant.change audit row (declined) for each change a retired chat's approval dropped
// unanswered.
func auditDropped(ctx context.Context, tx *sql.Tx, c *Conversation, tools []string, now timestamp.Millis) error {
	for _, tool := range tools {
		if err := audit.Record(ctx, tx, c.WorkspaceID, audit.Entry{ActorID: &c.UserID, Action: "assistant.change",
			Outcome: audit.Success, ResourceType: "assistant_conversation", ResourceID: &c.ID, RequestID: requestID,
			Metadata: map[string]any{"tool": tool, "outcome": "declined", "reason": "chat_retired", "via": "assistant"},
			Now:      now}); err != nil {
			return err
		}
	}
	return nil
}

func titleArg(title *string) sql.NullString {
	if title == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *title, Valid: true}
}

// RequestStop asks the run that holds the conversation to stop, on whichever server runs it (it polls
// StopRequested).
func (s *Store) RequestStop(ctx context.Context, workspaceID, conversationID id.ID) error {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET stop_run_id = run_id WHERE id = $1 "+
		"AND workspace_id = $2 AND run_id IS NOT NULL", conversationID, workspaceID); err != nil {
		return err
	}
	return tx.Commit()
}

// StopRequested reports whether Stop asked runID to stop.
func (s *Store) StopRequested(ctx context.Context, conversationID id.ID, runID string) (bool, error) {
	var stop db.Flag
	err := s.db.Pool().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM assistant_conversations WHERE id = $1 "+
		"AND stop_run_id = $2)", conversationID, runID).Scan(&stop)
	return bool(stop), err
}

// purgeBatch is how many conversations one purge transaction deletes.
const purgeBatch = 200

// purgeable is the condition of a conversation that PurgeExpired deletes: no run holds it, and it expired or its
// user is no longer a member of the workspace. $1 is now.
const purgeable = "(run_until IS NULL OR run_until <= $1) AND (expires_at <= $1 OR NOT EXISTS (SELECT 1 FROM " +
	"memberships m WHERE m.workspace_id = assistant_conversations.workspace_id AND " +
	"m.user_id = assistant_conversations.user_id))"

// PurgeExpired deletes the conversations that expired and those of users who left the workspace: their transcripts
// hold workspace content (tool results), so they are not kept past the conversation's life. It deletes in batches of
// purgeBatch, one workspace transaction each, and returns how many it deleted; it is safe to run again after a stop.
func (s *Store) PurgeExpired(ctx context.Context, now timestamp.Millis) (int64, error) {
	var total int64
	for {
		rows, err := s.db.Pool().QueryContext(ctx, "SELECT workspace_id, id FROM assistant_conversations WHERE "+
			purgeable+" ORDER BY workspace_id, id LIMIT $2", now, purgeBatch)
		if err != nil {
			return total, err
		}
		byWorkspace := map[id.ID][]id.ID{}
		order := []id.ID{}
		for rows.Next() {
			var workspaceID, conversationID id.ID
			if err := rows.Scan(&workspaceID, &conversationID); err != nil {
				rows.Close()
				return total, err
			}
			if _, seen := byWorkspace[workspaceID]; !seen {
				order = append(order, workspaceID)
			}
			byWorkspace[workspaceID] = append(byWorkspace[workspaceID], conversationID)
		}
		if err := rows.Close(); err != nil {
			return total, err
		}
		if len(order) == 0 {
			return total, nil
		}
		var round int64
		for _, workspaceID := range order {
			deleted, err := s.purgeIn(ctx, workspaceID, byWorkspace[workspaceID], now)
			if err != nil {
				return total, err
			}
			round += deleted
		}
		total += round
		// a round that deleted nothing (each row was taken by a run meanwhile) ends the purge: the next one retries
		if round == 0 {
			return total, nil
		}
	}
}

func (s *Store) purgeIn(ctx context.Context, workspaceID id.ID, conversationIDs []id.ID, now timestamp.Millis) (int64, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// the condition again, inside the transaction: a run may have taken a conversation since the select
	query := db.NewSqlBuilder("DELETE FROM assistant_conversations WHERE (run_until IS NULL OR run_until <= ")
	query.PushBind(now).Push(") AND (expires_at <= ").PushBind(now).
		Push(" OR NOT EXISTS (SELECT 1 FROM memberships m WHERE m.workspace_id = assistant_conversations.workspace_id " +
			"AND m.user_id = assistant_conversations.user_id)) AND workspace_id = ").PushBind(workspaceID).
		Push(" AND id IN (")
	list := query.Separated(", ")
	for _, conversationID := range conversationIDs {
		list.PushBind(conversationID)
	}
	query.Push(")")
	result, err := tx.ExecContext(ctx, query.SQL(), query.Args()...)
	if err != nil {
		return 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return deleted, tx.Commit()
}

// usageRetention is how long token usage rows are kept: Settings → AI shows the last 30 days.
const usageRetention = 31 * 24 * time.Hour

// PurgeUsage deletes the token usage rows older than usageRetention before now, in batches of purgeBatch with one
// workspace transaction each, and returns how many it deleted; it is safe to run again after a stop.
func (s *Store) PurgeUsage(ctx context.Context, now timestamp.Millis) (int64, error) {
	before := now.Int64() - usageRetention.Milliseconds()
	var total int64
	for {
		rows, err := s.db.Pool().QueryContext(ctx, "SELECT workspace_id, id FROM assistant_usage WHERE created_at < $1 "+
			"ORDER BY workspace_id, id LIMIT $2", before, purgeBatch)
		if err != nil {
			return total, err
		}
		byWorkspace := map[id.ID][]id.ID{}
		order := []id.ID{}
		for rows.Next() {
			var workspaceID, usageID id.ID
			if err := rows.Scan(&workspaceID, &usageID); err != nil {
				rows.Close()
				return total, err
			}
			if _, seen := byWorkspace[workspaceID]; !seen {
				order = append(order, workspaceID)
			}
			byWorkspace[workspaceID] = append(byWorkspace[workspaceID], usageID)
		}
		if err := rows.Close(); err != nil {
			return total, err
		}
		if len(order) == 0 {
			return total, nil
		}
		var round int64
		for _, workspaceID := range order {
			deleted, err := s.purgeUsageIn(ctx, workspaceID, byWorkspace[workspaceID], before)
			if err != nil {
				return total, err
			}
			round += deleted
		}
		total += round
		if round == 0 {
			return total, nil
		}
	}
}

func (s *Store) purgeUsageIn(ctx context.Context, workspaceID id.ID, usageIDs []id.ID, before int64) (int64, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	query := db.NewSqlBuilder("DELETE FROM assistant_usage WHERE workspace_id = ")
	query.PushBind(workspaceID).Push(" AND created_at < ").PushBind(before).Push(" AND id IN (")
	list := query.Separated(", ")
	for _, usageID := range usageIDs {
		list.PushBind(usageID)
	}
	query.Push(")")
	result, err := tx.ExecContext(ctx, query.SQL(), query.Args()...)
	if err != nil {
		return 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return deleted, tx.Commit()
}
