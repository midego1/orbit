package assistant

// Ask AI conversations, kept server-side for a few hours: one current conversation per user and workspace, its
// transcript (what the model sees), its AG-UI messages (what a reload shows), the approval waiting for the user (with
// the exact arguments, which are never taken back from the client) and the tools the user allowed for the
// conversation. A lease makes sure a conversation has one run at a time, over every server of the database.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/jsonx"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
)

const (
	// conversationTTL is how long a conversation lives after its last activity.
	conversationTTL = 6 * 60 * 60 * 1000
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
}

// Store keeps the conversations.
type Store struct {
	db *db.Database
}

func NewStore(database *db.Database) *Store { return &Store{db: database} }

const conversationColumns = "id, workspace_id, user_id, state_json, expires_at, run_until"

func scanConversation(row interface{ Scan(...any) error }) (*Conversation, error) {
	var c Conversation
	var state string
	var busy sql.NullInt64
	if err := row.Scan(&c.ID, &c.WorkspaceID, &c.UserID, &state, &c.ExpiresAt, &busy); err != nil {
		return nil, err
	}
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

// Current is the user's current conversation in the workspace, if one is still alive.
func (s *Store) Current(ctx context.Context, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, error) {
	return optional(scanConversation(s.db.Pool().QueryRowContext(ctx, "SELECT "+conversationColumns+
		" FROM assistant_conversations WHERE workspace_id = $1 AND user_id = $2 AND expires_at > $3 "+
		"ORDER BY updated_at DESC, id DESC LIMIT 1", workspaceID, userID, now)))
}

// Get is the conversation, only for its own user and workspace, while it lives.
func (s *Store) Get(ctx context.Context, conversationID, workspaceID, userID id.ID, now timestamp.Millis) (*Conversation, error) {
	return optional(scanConversation(s.db.Pool().QueryRowContext(ctx, "SELECT "+conversationColumns+
		" FROM assistant_conversations WHERE id = $1 AND workspace_id = $2 AND user_id = $3 AND expires_at > $4",
		conversationID, workspaceID, userID, now)))
}

// Create starts a new conversation and drops the user's earlier ones in this workspace (and any conversation of the
// workspace that expired). It returns nil while a run holds the current one.
func (s *Store) Create(ctx context.Context, workspaceID, userID id.ID, nonce string, now timestamp.Millis) (*Conversation, error) {
	state := ConversationState{Nonce: nonce}
	encoded, err := encodeState(&state)
	if err != nil {
		return nil, err
	}
	conversationID := id.New()
	expiresAt := now.Int64() + conversationTTL
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var busy db.Flag
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM assistant_conversations WHERE workspace_id = $1 "+
		"AND user_id = $2 AND run_until IS NOT NULL AND run_until > $3)", workspaceID, userID, now).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM assistant_conversations WHERE workspace_id = $1 "+
		"AND (user_id = $2 OR expires_at <= $3)", workspaceID, userID, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO assistant_conversations (id, workspace_id, user_id, state_json, "+
		"created_at, updated_at, expires_at) VALUES ($1, $2, $3, $4, $5, $5, $6)",
		conversationID, workspaceID, userID, string(encoded), now, expiresAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &Conversation{ID: conversationID, WorkspaceID: workspaceID, UserID: userID, State: state,
		ExpiresAt: expiresAt}, nil
}

// Lease takes the conversation for one run until until; false when another run holds it.
func (s *Store) Lease(ctx context.Context, c *Conversation, runID string, until int64, now timestamp.Millis) (bool, error) {
	tx, err := s.db.WorkspaceTransaction(ctx, c.WorkspaceID.String())
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE assistant_conversations SET run_id = $1, run_until = $2, "+
		"stop_run_id = NULL WHERE id = $3 AND (run_until IS NULL OR run_until <= $4)", runID, until, c.ID, now)
	if err != nil {
		return false, err
	}
	taken, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return taken == 1, tx.Commit()
}

// Save saves the state (it slides the expiry); with release, it also ends the run's lease, else it renews the lease
// until renewUntil (a run that is still saving is still alive). It returns false when this run no longer holds the
// conversation, so nothing was saved.
func (s *Store) Save(ctx context.Context, c *Conversation, state *ConversationState, runID string, release bool,
	renewUntil int64, now timestamp.Millis) (bool, error) {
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
		"run_until = CASE WHEN CAST($4 AS BIGINT) = 1 THEN NULL ELSE CAST($7 AS BIGINT) END WHERE id = $5 AND run_id = $6",
		string(encoded), now, now.Int64()+conversationTTL, releaseFlag, c.ID, runID, renewUntil)
	if err != nil {
		return false, err
	}
	saved, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return saved == 1, tx.Commit()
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
