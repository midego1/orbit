package assistant

// A workspace's Ask AI settings (bring your own key), the token usage of its model requests, and the per-user request
// limit.
//
// The API key is sealed with the app key (secretbox.Seal, AAD ai-key:<workspace id>), so a sealed key copied to
// another workspace's row does not open. It is opened only to make a model request and is never returned to a client
// or logged: the settings page sees whether a key is set and its last four characters.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/coollabsio/orbit/server/internal/access"
	"github.com/coollabsio/orbit/server/internal/audit"
	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/secretbox"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
	"github.com/coollabsio/orbit/server/internal/policy"
)

const (
	ProviderAnthropic = "anthropic"
	DefaultModel      = "claude-sonnet-5-5"
	// RequestsPerMinute is the model requests per user and minute, over every server of the database.
	RequestsPerMinute = 20
	// DefaultDailyTokenCap is the tokens a workspace may use per UTC day unless an admin sets another limit (cache
	// reads count a tenth).
	DefaultDailyTokenCap int64 = 2_000_000
	MaxDailyTokenCap     int64 = 1_000_000_000
	// haikuLongPrompt: a prompt longer than this (input + cache reads + cache writes) is billed at Haiku 5.5's
	// long-prompt rates.
	haikuLongPrompt int64 = 100_000
	dayMillis             = 86_400_000
)

// OfferedModels are the models the settings page offers, best value first. Behind the gateway these are also the
// model names LiteLLM serves, so they stay exactly these strings: a chat's pick and the allow-list hold only them.
var OfferedModels = []string{"claude-sonnet-5-5", "claude-opus-5-5", "claude-haiku-5-5"}

// AISettings is a workspace's stored settings.
type AISettings struct {
	Provider string
	Model    string
	Key      *SealedKey
	// DailyTokenCap nil: DefaultDailyTokenCap.
	DailyTokenCap *int64
	// AllowedModels are the other models members may pick per chat (offered models only, in the offered order; the
	// workspace's model is always allowed).
	AllowedModels []string
}

// ChatModels is the models a chat may use in a workspace: its model first, then the others an admin allowed (offered
// models only, in the offered order).
func ChatModels(settings *AISettings) []string {
	workspaceModel := modelOf(settings)
	models := []string{workspaceModel}
	if settings == nil {
		return models
	}
	for _, offered := range OfferedModels {
		if offered != workspaceModel && contains(settings.AllowedModels, offered) {
			models = append(models, offered)
		}
	}
	return models
}

// RunModel is the model a run uses: the chat's pick while it is allowed, else the workspace's model. dropped is the
// pick that is no longer allowed, if any.
func RunModel(settings *AISettings, picked *string) (model string, dropped string) {
	allowed := ChatModels(settings)
	switch {
	case picked == nil:
		return allowed[0], ""
	case contains(allowed, *picked):
		return *picked, ""
	default:
		return allowed[0], *picked
	}
}

// parseAllowed is the stored list: offered models only, each once, in the offered order (anything else in the column
// is ignored).
func parseAllowed(raw sql.NullString) []string {
	var parsed []string
	if raw.Valid {
		_ = json.Unmarshal([]byte(raw.String), &parsed)
	}
	allowed := []string{}
	for _, offered := range OfferedModels {
		if contains(parsed, offered) {
			allowed = append(allowed, offered)
		}
	}
	return allowed
}

// SealedKey is an API key sealed with the app key.
type SealedKey struct {
	Sealed []byte
	Last4  string
}

// String never shows the key.
func (k SealedKey) String() string { return "SealedKey{…" + k.Last4 + "}" }

// Gate is whether a model request may go out.
type Gate int

const (
	GateOpen Gate = iota
	// GateRateLimited: the user's per-minute limit.
	GateRateLimited
	// GateDailyCap: the workspace's daily token limit.
	GateDailyCap
	// GateUnavailable: the limits could not be checked, so the request does not go out (fail closed).
	GateUnavailable
)

var (
	ErrSettingsNotFound = errors.New("workspace not found")
	ErrNotManager       = errors.New("the role cannot manage the workspace's AI settings")
	ErrNoAppKey         = errors.New("the server has no app key to seal the API key with")
	ErrSealing          = errors.New("the API key could not be sealed or opened")
	ErrUnknownModel     = errors.New("unknown model")
	ErrInvalidCap       = errors.New("the daily token limit is out of range")
)

// AboveServerMaxError: with the server's key the daily token limit is at most Max.
type AboveServerMaxError struct{ Max int64 }

func (e *AboveServerMaxError) Error() string {
	return fmt.Sprintf("with the server's key the daily token limit is at most %d", e.Max)
}

// UsageTotals is the token usage of some requests.
type UsageTotals struct {
	Requests         int64 `json:"requests"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// ModelUsage is the usage of one model, with long prompts apart (Haiku 5.5 bills those at higher rates).
type ModelUsage struct {
	Model      string `json:"model"`
	LongPrompt bool   `json:"longPrompt"`
	UsageTotals
}

func keyAAD(workspaceID id.ID) []byte { return []byte("ai-key:" + workspaceID.String()) }

// SealKey seals an API key for one workspace.
func SealKey(appKey *[32]byte, workspaceID id.ID, key string) (*SealedKey, error) {
	sealed, err := secretbox.Seal(appKey, keyAAD(workspaceID), []byte(key))
	if err != nil {
		return nil, ErrSealing
	}
	runes := []rune(key)
	last4 := string(runes[max(0, len(runes)-4):])
	return &SealedKey{Sealed: sealed, Last4: last4}, nil
}

// OpenKey opens a workspace's sealed key.
func OpenKey(appKey *[32]byte, workspaceID id.ID, key *SealedKey) (string, error) {
	plain, err := secretbox.Open(appKey, keyAAD(workspaceID), key.Sealed)
	if err != nil {
		return "", ErrSealing
	}
	return string(plain), nil
}

// Settings reads and writes the settings and the usage.
type Settings struct {
	db *db.Database
	// serverKeyMax is the highest daily limit of a workspace that runs on the server's key (ORBIT_AI_MAX_DAILY_TOKENS).
	serverKeyMax int64
}

func NewSettings(database *db.Database, serverKeyMax int64) *Settings {
	return &Settings{db: database, serverKeyMax: min(max(serverKeyMax, 1), MaxDailyTokenCap)}
}

func (s *Settings) ServerKeyMax() int64 { return s.serverKeyMax }

// EffectiveCap is the daily limit that applies: the workspace's own setting (or the default), and with the server's
// key no more than the server allows.
func (s *Settings) EffectiveCap(settings *AISettings) int64 {
	limit := DefaultDailyTokenCap
	if settings != nil && settings.DailyTokenCap != nil {
		limit = *settings.DailyTokenCap
	}
	if settings != nil && settings.Key != nil {
		return limit
	}
	return min(limit, s.serverKeyMax)
}

// CanManage reports whether the user may change the settings (owners and admins: integrations.manage).
func (s *Settings) CanManage(ctx context.Context, workspaceID, userID id.ID) (bool, error) {
	actor, err := access.Actor(ctx, s.db.Pool(), workspaceID, userID)
	if err != nil {
		return false, err
	}
	if actor == nil {
		return false, ErrSettingsNotFound
	}
	return actor.Can(policy.IntegrationsManage), nil
}

// Get is the settings a run uses (any member may run Ask AI; the key stays sealed); nil when none are stored.
func (s *Settings) Get(ctx context.Context, workspaceID id.ID) (*AISettings, error) {
	var settings AISettings
	var sealed []byte
	var last4 sql.NullString
	var dailyCap sql.NullInt64
	var allowed sql.NullString
	err := s.db.Pool().QueryRowContext(ctx, "SELECT provider, model, api_key_sealed, api_key_last4, daily_token_cap, "+
		"allowed_models FROM workspace_ai_settings WHERE workspace_id = $1", workspaceID).
		Scan(&settings.Provider, &settings.Model, &sealed, &last4, &dailyCap, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sealed != nil && last4.Valid {
		settings.Key = &SealedKey{Sealed: sealed, Last4: last4.String}
	}
	if dailyCap.Valid {
		settings.DailyTokenCap = &dailyCap.Int64
	}
	settings.AllowedModels = parseAllowed(allowed)
	return &settings, nil
}

// KeyChange is what Save does with the key: keep it, replace it (Key set) or remove it.
type KeyChange struct {
	Set    bool
	Key    *SealedKey
	Remove bool
}

// Save saves the model, the key change, when dailyTokenCap is set the daily limit, and when allowedModels is set the
// other models members may pick per chat (offered models only; the workspace's model is dropped from it, as it is
// always allowed).
func (s *Settings) Save(ctx context.Context, workspaceID, userID id.ID, model string, key KeyChange,
	dailyTokenCap *int64, allowedModels *[]string, now timestamp.Millis) error {
	if !contains(OfferedModels, model) {
		return ErrUnknownModel
	}
	if allowedModels != nil {
		if len(*allowedModels) > len(OfferedModels) {
			return ErrUnknownModel
		}
		for _, allowed := range *allowedModels {
			if !contains(OfferedModels, allowed) {
				return ErrUnknownModel
			}
		}
	}
	if dailyTokenCap != nil && (*dailyTokenCap < 1 || *dailyTokenCap > MaxDailyTokenCap) {
		return ErrInvalidCap
	}
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// a workspace on the server's key cannot raise its limit above what the server allows
	if dailyTokenCap != nil && *dailyTokenCap > s.serverKeyMax {
		ownKey := key.Set
		if !key.Set && !key.Remove {
			var stored db.Flag
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM workspace_ai_settings WHERE workspace_id = $1 "+
				"AND api_key_sealed IS NOT NULL)", workspaceID).Scan(&stored); err != nil {
				return err
			}
			ownKey = bool(stored)
		}
		if !ownKey {
			return &AboveServerMaxError{Max: s.serverKeyMax}
		}
	}
	actor, err := access.Actor(ctx, tx, workspaceID, userID)
	if err != nil {
		return err
	}
	if actor == nil {
		return ErrSettingsNotFound
	}
	if !actor.Can(policy.IntegrationsManage) {
		return ErrNotManager
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO workspace_ai_settings (workspace_id, provider, model, updated_by, "+
		"updated_at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (workspace_id) DO UPDATE SET provider = excluded.provider, "+
		"model = excluded.model, updated_by = excluded.updated_by, updated_at = excluded.updated_at",
		workspaceID, ProviderAnthropic, model, userID, now); err != nil {
		return err
	}
	metadata := map[string]any{"provider": ProviderAnthropic, "model": model}
	if key.Set || key.Remove {
		var sealed []byte
		var last4 *string
		if key.Set {
			sealed, last4 = key.Key.Sealed, &key.Key.Last4
			metadata["api_key"] = "replaced"
		} else {
			metadata["api_key"] = "removed"
		}
		if _, err := tx.ExecContext(ctx, "UPDATE workspace_ai_settings SET api_key_sealed = $1, api_key_last4 = $2 "+
			"WHERE workspace_id = $3", sealed, last4, workspaceID); err != nil {
			return err
		}
	}
	if dailyTokenCap != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE workspace_ai_settings SET daily_token_cap = $1 WHERE workspace_id = $2",
			*dailyTokenCap, workspaceID); err != nil {
			return err
		}
		metadata["daily_token_cap"] = *dailyTokenCap
	}
	if allowedModels != nil {
		others := []string{}
		for _, offered := range OfferedModels {
			if offered != model && contains(*allowedModels, offered) {
				others = append(others, offered)
			}
		}
		var stored *string
		if len(others) > 0 {
			encoded, err := json.Marshal(others)
			if err != nil {
				return err
			}
			text := string(encoded)
			stored = &text
		}
		if _, err := tx.ExecContext(ctx, "UPDATE workspace_ai_settings SET allowed_models = $1 WHERE workspace_id = $2",
			stored, workspaceID); err != nil {
			return err
		}
		metadata["allowed_models"] = others
	}
	if err := audit.Record(ctx, tx, workspaceID, audit.Entry{ActorID: &userID, Action: "workspace.ai_settings_updated",
		Outcome: audit.Success, ResourceType: "workspace", ResourceID: &workspaceID, RequestID: requestID,
		Metadata: metadata, Now: now}); err != nil {
		return err
	}
	return tx.Commit()
}

// ReserveUsage stores a reservation of estimate (the request's input and its whole output budget) before one model
// request and returns its id, settled afterwards with SettleUsage. It refuses (false, nothing stored) when the
// workspace's tokens of today and the estimate together would pass limit. The sum and the insert run in one workspace
// transaction, so concurrent requests of a workspace (several members, several servers) cannot all pass the limit.
func (s *Settings) ReserveUsage(ctx context.Context, workspaceID, userID, conversationID id.ID, model string,
	estimate Usage, limit int64, now timestamp.Millis) (id.ID, bool, error) {
	usageID := id.New()
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return id.ID{}, false, err
	}
	defer tx.Rollback()
	used, err := tokensToday(ctx, tx, workspaceID, now)
	if err != nil {
		return id.ID{}, false, err
	}
	if used+estimate.counted() > limit {
		return id.ID{}, false, nil
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO assistant_usage (id, workspace_id, user_id, conversation_id, provider, "+
		"model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, created_at) "+
		"VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)", usageID, workspaceID, userID, conversationID,
		ProviderAnthropic, model, estimate.InputTokens, estimate.OutputTokens, estimate.CacheReadTokens,
		estimate.CacheWriteTokens, now); err != nil {
		return id.ID{}, false, err
	}
	return usageID, true, tx.Commit()
}

// counted is the usage as the daily limit counts it: cache reads count a tenth.
func (u Usage) counted() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheWriteTokens + u.CacheReadTokens/10
}

// SettleUsage replaces a reservation (a row made by ReserveUsage before the request) with what the request used.
func (s *Settings) SettleUsage(ctx context.Context, workspaceID, usageID id.ID, model string, usage Usage) error {
	tx, err := s.db.WorkspaceTransaction(ctx, workspaceID.String())
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE assistant_usage SET model = $1, input_tokens = $2, output_tokens = $3, "+
		"cache_read_tokens = $4, cache_write_tokens = $5 WHERE id = $6 AND workspace_id = $7", model,
		usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens, usageID,
		workspaceID); err != nil {
		return err
	}
	return tx.Commit()
}

// UsageSince is the token usage per model since since.
func (s *Settings) UsageSince(ctx context.Context, workspaceID id.ID, since timestamp.Millis) ([]ModelUsage, error) {
	rows, err := s.db.Pool().QueryContext(ctx, "SELECT model, CAST(CASE WHEN input_tokens + cache_read_tokens + "+
		"cache_write_tokens > $3 THEN 1 ELSE 0 END AS BIGINT) AS long_prompt, CAST(COUNT(*) AS BIGINT) AS requests, "+
		"CAST(SUM(input_tokens) AS BIGINT), CAST(SUM(output_tokens) AS BIGINT), CAST(SUM(cache_read_tokens) AS BIGINT), "+
		"CAST(SUM(cache_write_tokens) AS BIGINT) FROM assistant_usage WHERE workspace_id = $1 AND created_at >= $2 "+
		"GROUP BY model, long_prompt ORDER BY model, long_prompt", workspaceID, since, haikuLongPrompt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelUsage{}
	for rows.Next() {
		var usage ModelUsage
		var long int64
		var input, output, read, write sql.NullInt64
		if err := rows.Scan(&usage.Model, &long, &usage.Requests, &input, &output, &read, &write); err != nil {
			return nil, err
		}
		usage.LongPrompt = long == 1
		usage.InputTokens, usage.OutputTokens = input.Int64, output.Int64
		usage.CacheReadTokens, usage.CacheWriteTokens = read.Int64, write.Int64
		out = append(out, usage)
	}
	return out, rows.Err()
}

func dayStart(now timestamp.Millis) int64 {
	ms := now.Int64()
	return ms - ((ms%dayMillis)+dayMillis)%dayMillis
}

// TokensToday is the workspace's tokens of this UTC day, as the daily limit counts them: cache reads count a tenth.
func (s *Settings) TokensToday(ctx context.Context, workspaceID id.ID, now timestamp.Millis) (int64, error) {
	return tokensToday(ctx, s.db.Pool(), workspaceID, now)
}

func tokensToday(ctx context.Context, q db.Querier, workspaceID id.ID, now timestamp.Millis) (int64, error) {
	var full, read sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT CAST(SUM(input_tokens + output_tokens + cache_write_tokens) "+
		"AS BIGINT), CAST(SUM(cache_read_tokens) AS BIGINT) FROM assistant_usage WHERE workspace_id = $1 "+
		"AND created_at >= $2", workspaceID, dayStart(now)).Scan(&full, &read); err != nil {
		return 0, err
	}
	return full.Int64 + read.Int64/10, nil
}

// Gate reports whether userID may make one more model request now: the workspace's daily token limit, then the
// user's per-minute limit (which this counts). Any database error closes the gate. The limit check here is the early
// one; ReserveUsage makes the binding check, together with the reservation.
func (s *Settings) Gate(ctx context.Context, workspaceID, userID id.ID, now timestamp.Millis) Gate {
	settings, err := s.Get(ctx, workspaceID)
	if err == nil {
		var used int64
		if used, err = s.TokensToday(ctx, workspaceID, now); err == nil {
			if used >= s.EffectiveCap(settings) {
				return GateDailyCap
			}
			var open bool
			if open, err = s.TakeRequest(ctx, userID, now); err == nil {
				if open {
					return GateOpen
				}
				return GateRateLimited
			}
		}
	}
	slog.Warn("assistant limits could not be checked; the request is refused", "error", err)
	return GateUnavailable
}

// TakeRequest counts one model request of userID in this minute's window (rate_limit_windows, shared by every
// server); false when the user is over the limit.
func (s *Settings) TakeRequest(ctx context.Context, userID id.ID, now timestamp.Millis) (bool, error) {
	minute := now.Int64() / 60_000
	var hits int64
	if err := s.db.Pool().QueryRowContext(ctx, "INSERT INTO rate_limit_windows (bucket, window_minute, hits) "+
		"VALUES ($1, $2, 1) ON CONFLICT (bucket, window_minute) DO UPDATE SET hits = rate_limit_windows.hits + 1 "+
		"RETURNING hits", "assistant:user:"+userID.String(), minute).Scan(&hits); err != nil {
		return false, err
	}
	return hits <= RequestsPerMinute, nil
}

// Rates are Anthropic's list prices in US dollars per million tokens (Claude API, checked November 2026). Input is
// uncached input; Anthropic reports cache reads and cache writes separately (input_tokens excludes both), so each
// kind is priced on its own. Thinking is billed as output.
type Rates struct {
	Input     float64
	Output    float64
	CacheRead float64
	// CacheWrite is the price of 5-minute cache writes (the only kind Ask AI makes): 1.25 times input.
	CacheWrite float64
}

// RatesOf is the rates of a model (longPrompt: the request's prompt was over 100K tokens); false for a model without
// known prices.
func RatesOf(model string, longPrompt bool) (Rates, bool) {
	var input, output, cacheRead float64
	switch {
	case strings.HasPrefix(model, "claude-sonnet-5-5"):
		input, output, cacheRead = 2.0, 10.0, 0.10
	case strings.HasPrefix(model, "claude-opus-5-5"):
		input, output, cacheRead = 4.0, 20.0, 0.20
	case strings.HasPrefix(model, "claude-haiku-5-5") && longPrompt:
		input, output, cacheRead = 0.50, 2.50, 0.05
	case strings.HasPrefix(model, "claude-haiku-5-5"):
		input, output, cacheRead = 0.10, 0.50, 0.01
	// models a refusal fallback can answer with
	case strings.HasPrefix(model, "claude-sonnet-5"):
		input, output, cacheRead = 2.0, 10.0, 0.20
	case strings.HasPrefix(model, "claude-opus-5"), strings.HasPrefix(model, "claude-opus-4-8"):
		input, output, cacheRead = 5.0, 25.0, 0.50
	default:
		return Rates{}, false
	}
	return Rates{Input: input, Output: output, CacheRead: cacheRead, CacheWrite: input * 1.25}, true
}

// EstimatedCost is the estimated cost in US dollars of a model's usage at list prices; false without known prices.
func EstimatedCost(model string, longPrompt bool, totals UsageTotals) (float64, bool) {
	rates, ok := RatesOf(model, longPrompt)
	if !ok {
		return 0, false
	}
	million := func(tokens int64) float64 { return float64(tokens) / 1_000_000 }
	return million(totals.InputTokens)*rates.Input + million(totals.OutputTokens)*rates.Output +
		million(totals.CacheReadTokens)*rates.CacheRead + million(totals.CacheWriteTokens)*rates.CacheWrite, true
}
