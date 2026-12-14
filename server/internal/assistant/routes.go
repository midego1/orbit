package assistant

// Routes (session cookie; members of the workspace only, never guests):
//
//	GET    /api/v1/workspaces/{workspace_id}/assistant/conversation   the current conversation and setup state
//	GET    /api/v1/workspaces/{workspace_id}/assistant/conversations  the member's history (newest first, ?before=)
//	POST   /api/v1/workspaces/{workspace_id}/assistant/conversations  a new conversation (the current one is archived)
//	GET|PATCH|DELETE /api/v1/workspaces/{workspace_id}/assistant/conversations/{conversation_id}  open, rename, delete
//	POST   /api/v1/workspaces/{workspace_id}/assistant/conversations/{conversation_id}/continue  make it the active one
//	POST   /api/v1/workspaces/{workspace_id}/assistant/run            one AG-UI run (SSE)
//	POST   /api/v1/workspaces/{workspace_id}/assistant/conversations/{conversation_id}/stop
//	POST   /api/v1/workspaces/{workspace_id}/assistant/conversations/{conversation_id}/undo  undo Ask AI's changes
//	GET    /api/v1/workspaces/{workspace_id}/assistant/settings       (owners and admins, as the next three)
//	PUT    /api/v1/workspaces/{workspace_id}/assistant/settings
//	DELETE /api/v1/workspaces/{workspace_id}/assistant/settings/key
//	POST   /api/v1/workspaces/{workspace_id}/assistant/settings/test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coollabsio/orbit/server/internal/access"
	"github.com/coollabsio/orbit/server/internal/apitokens"
	"github.com/coollabsio/orbit/server/internal/audit"
	"github.com/coollabsio/orbit/server/internal/httpx"
	"github.com/coollabsio/orbit/server/internal/mcp"
	"github.com/coollabsio/orbit/server/internal/platform/config"
	"github.com/coollabsio/orbit/server/internal/platform/db"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/jsonx"
	"github.com/coollabsio/orbit/server/internal/platform/timestamp"
	"github.com/coollabsio/orbit/server/internal/session"
	"github.com/coollabsio/orbit/server/internal/tokenapi"
)

// requestID is the audit request_id of everything Ask AI does, and of its tool writes.
const requestID = tokenapi.AssistantRequestID

const maxMessageChars = 8_000

// DevBaseURLEnv points Ask AI at a stand-in for the Anthropic API, in development only, on a loopback address. The
// config leaves ORBIT_DEV_* variables to the code that uses them.
const DevBaseURLEnv = "ORBIT_DEV_AI_ANTHROPIC_BASE_URL"

// Options configure the service.
type Options struct {
	// AppKey seals the workspaces' API keys; nil: no key can be stored.
	AppKey *[32]byte
	// ServerKey is ORBIT_AI_ANTHROPIC_KEY ("" for none).
	ServerKey config.Secret
	// ServerKeyMax is ORBIT_AI_MAX_DAILY_TOKENS (DefaultDailyTokenCap without it).
	ServerKeyMax int64
	// BaseURL is the Anthropic API (DefaultBaseURL, or a development stand-in), or the gateway when Gateway is set.
	BaseURL string
	// Gateway: BaseURL is an Anthropic-compatible gateway (ORBIT_AI_ANTHROPIC_BASE_URL); nil for Anthropic itself.
	Gateway *Gateway
	Limits  Limits
	// NewProvider makes the provider of a key; nil: the Anthropic API at BaseURL.
	NewProvider func(apiKey string) Provider
}

// OptionsFromConfig takes the server's Ask AI settings (config.AIConfig, ORBIT_AI_*). A gateway
// (ORBIT_AI_ANTHROPIC_BASE_URL, checked by the config) wins over the development base URL
// (ORBIT_DEV_AI_ANTHROPIC_BASE_URL), which counts only in development and when it is an http loopback address.
func OptionsFromConfig(appKey *[32]byte, ai config.AIConfig, development bool) Options {
	options := Options{AppKey: appKey, ServerKey: ai.AnthropicKey, ServerKeyMax: DefaultDailyTokenCap,
		BaseURL: DefaultBaseURL, Limits: DefaultLimits()}
	if ai.MaxDailyTokens > 0 {
		options.ServerKeyMax = int64(min(ai.MaxDailyTokens, uint64(MaxDailyTokenCap)))
	}
	switch raw := os.Getenv(DevBaseURLEnv); {
	case ai.BaseURL != "":
		options.BaseURL = ai.BaseURL
		options.Gateway = &Gateway{Headers: ai.GatewayHeaders, UserHeader: ai.GatewayUserHeader,
			UserKey: GatewayUserKey(appKey)}
	case raw != "" && development && isLoopbackURL(raw):
		options.BaseURL = raw
	}
	return options
}

// isLoopbackURL: a stand-in for the Anthropic API on this machine: http, a loopback host, no user info, query or
// path.
func isLoopbackURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.Opaque != "" {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// Service is Ask AI's routes and runs.
type Service struct {
	db       *db.Database
	auth     *session.Authenticator
	tools    *mcp.Tools
	settings *Settings
	store    *Store
	registry *Registry
	options  Options
	client   *http.Client

	mu sync.Mutex
	// runs are the runs on this server, for Stop.
	runs map[id.ID]*activeRun
}

func NewService(database *db.Database, auth *session.Authenticator, tools *mcp.Tools, options Options) *Service {
	if options.Limits == (Limits{}) {
		options.Limits = DefaultLimits()
	}
	if options.BaseURL == "" {
		options.BaseURL = DefaultBaseURL
	}
	if options.ServerKeyMax == 0 {
		options.ServerKeyMax = DefaultDailyTokenCap
	}
	return &Service{db: database, auth: auth, tools: tools, settings: NewSettings(database, options.ServerKeyMax),
		store: NewStore(database), registry: NewRegistry(), options: options, client: NewHTTPClient(),
		runs: map[id.ID]*activeRun{}}
}

// provider is the provider of a key, for the requests of userID (a gateway may get a hash of it).
func (s *Service) provider(apiKey string, userID id.ID) Provider {
	if s.options.NewProvider != nil {
		return s.options.NewProvider(apiKey)
	}
	return NewAnthropic(s.client, s.options.BaseURL, apiKey).WithGateway(s.options.Gateway, userID)
}

// Register adds the routes.
func Register(r *httpx.Router, s *Service) {
	const base = "/api/v1/workspaces/{workspace_id}/assistant"
	r.Handle("GET "+base+"/conversation", s.currentConversation)
	r.Handle("GET "+base+"/conversations", s.listConversations)
	r.Handle("POST "+base+"/conversations", s.newConversation)
	r.Handle("GET "+base+"/conversations/{conversation_id}", s.openConversation)
	r.Handle("PATCH "+base+"/conversations/{conversation_id}", s.renameConversation)
	r.Handle("DELETE "+base+"/conversations/{conversation_id}", s.deleteConversation)
	r.Handle("POST "+base+"/conversations/{conversation_id}/continue", s.continueConversation)
	r.Handle("POST "+base+"/conversations/{conversation_id}/stop", s.stop)
	r.Handle("POST "+base+"/conversations/{conversation_id}/undo", s.undoChanges)
	r.Handle("PUT "+base+"/conversations/{conversation_id}/model", s.setChatModel)
	r.Handle("POST "+base+"/run", s.run)
	r.Handle("GET "+base+"/settings", s.getSettings)
	r.Handle("PUT "+base+"/settings", s.saveSettings)
	r.Handle("DELETE "+base+"/settings/key", s.removeKey)
	r.Handle("POST "+base+"/settings/test", s.testKey)
}

func notFound(detail string) *httpx.Error {
	return httpx.NewError(http.StatusNotFound, "not_found", "Not found", detail)
}

func unavailable(err error) *httpx.Error {
	if err != nil {
		slog.Warn("assistant request failed", "error", err)
	}
	return httpx.NewError(http.StatusServiceUnavailable, "unavailable", "Service unavailable", "Try again.")
}

type member struct {
	userID      id.ID
	name        string
	email       string
	workspaceID id.ID
}

// member is the signed-in member of the workspace: 401 without a session, 404 for guests and strangers (like every
// workspace route).
func (s *Service) member(c *httpx.Ctx) (*member, error) {
	signedIn, err := s.auth.Require(c)
	if err != nil {
		return nil, err
	}
	workspaceID, err := httpx.ParseID(c.Path("workspace_id"), notFound("No such workspace."))
	if err != nil {
		return nil, err
	}
	actor, err := accessActor(c.Context(), s.db, workspaceID, signedIn.User.ID)
	if err != nil {
		return nil, unavailable(err)
	}
	if !actor {
		return nil, notFound("No such workspace.")
	}
	return &member{userID: signedIn.User.ID, name: signedIn.User.DisplayName, email: signedIn.User.Email,
		workspaceID: workspaceID}, nil
}

type keyState struct {
	ready bool
	key   string
	// word is the setup state the client shows: ready, no_key or no_app_key.
	word string
}

// resolveKey is the key a run uses: the workspace's own, else the server's.
func (s *Service) resolveKey(workspaceID id.ID, settings *AISettings) keyState {
	if settings != nil && settings.Key != nil {
		if s.options.AppKey == nil {
			return keyState{word: "no_app_key"}
		}
		key, err := OpenKey(s.options.AppKey, workspaceID, settings.Key)
		if err != nil {
			return keyState{word: "no_app_key"}
		}
		return keyState{ready: true, key: key, word: "ready"}
	}
	if s.options.ServerKey != "" {
		return keyState{ready: true, key: s.options.ServerKey.Expose(), word: "ready"}
	}
	return keyState{word: "no_key"}
}

// conversationView is the AG-UI messages of a conversation, with the approval card that waits, if any (only the active
// conversation can answer an approval: an archived one never shows its card), and the model its next run uses.
func conversationView(c *Conversation, settings *AISettings, now timestamp.Millis) map[string]any {
	model, _ := RunModel(settings, c.Model)
	messages := make([]map[string]any, 0, len(c.State.Display))
	for _, message := range c.State.Display {
		copied := make(map[string]any, len(message)+1)
		for key, value := range message {
			copied[key] = value
		}
		messages = append(messages, copied)
	}
	withUndoStates(messages, &c.State, now.Int64(), c.Active)
	if pending := c.State.Pending; pending != nil && c.Active {
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i]["id"] == pending.MessageID {
				messages[i]["metadata"] = map[string]any{"custom": map[string]any{"agui": map[string]any{
					"interrupts": []any{pending.Interrupt}}}}
				break
			}
		}
	}
	return map[string]any{
		"id":            c.ID,
		"title":         c.Title,
		"messages":      messages,
		"message_count": c.MessageCount,
		"active":        c.Active,
		"created_at":    timestamp.FromMillis(c.CreatedAt),
		"updated_at":    timestamp.FromMillis(c.UpdatedAt),
		"expires_at":    timestamp.FromMillis(c.ExpiresAt),
		"busy":          c.BusyUntil != nil && *c.BusyUntil > now.Int64(),
		"model":         model,
	}
}

// conversationResponse is {"conversation": …}, with the model its next run uses (the workspace's settings are read
// for it).
func (s *Service) conversationResponse(c *httpx.Ctx, conversation *Conversation, now timestamp.Millis) error {
	settings, err := s.settings.Get(c.Context(), conversation.WorkspaceID)
	if err != nil {
		return unavailable(err)
	}
	return c.OK(map[string]any{"conversation": conversationView(conversation, settings, now)})
}

// withUndoStates gives the summary cards of a conversation each change's undo state as it is now (the cards were
// stored as they were when the message ended). An earlier chat of the history is read-only: its cards lose Undo.
func withUndoStates(messages []map[string]any, state *ConversationState, now int64, active bool) {
	for _, message := range messages {
		content, _ := message["content"].(string)
		if message["role"] != "tool" || !strings.Contains(content, `"undo"`) {
			continue
		}
		var view map[string]any
		if json.Unmarshal([]byte(content), &view) != nil {
			continue
		}
		card, _ := view["card"].(map[string]any)
		changes, _ := card["changes"].([]any)
		if card == nil || card["kind"] != "summary" {
			continue
		}
		for _, raw := range changes {
			change, _ := raw.(map[string]any)
			undo, _ := change["undo"].(map[string]any)
			undoID, _ := undo["id"].(string)
			if undoID == "" {
				continue
			}
			if !active {
				delete(change, "undo")
				continue
			}
			word := "expired"
			for _, record := range state.Undo {
				if record.ID == undoID {
					word = undoStateWord(record, now)
					break
				}
			}
			change["undo"] = map[string]any{"id": undoID, "state": word}
		}
		message["content"] = jsonText(view)
	}
}

// summaryView is a conversation as the history lists it.
func summaryView(summary Summary) map[string]any {
	return map[string]any{
		"id":            summary.ID,
		"title":         summary.Title,
		"message_count": summary.MessageCount,
		"active":        summary.Active,
		"created_at":    timestamp.FromMillis(summary.CreatedAt),
		"updated_at":    timestamp.FromMillis(summary.UpdatedAt),
	}
}

const (
	historyPage    = 50
	maxHistoryPage = 100
)

func noConversation() *httpx.Error { return notFound("No such conversation.") }

func stillWorking() *httpx.Error {
	return httpx.NewError(http.StatusConflict, "busy", "Busy", "Ask AI is still working; stop it first.")
}

// listConversations is the member's own conversations in this workspace, newest use first. Nobody else's: not even a
// workspace owner or admin can list, open, rename or delete another member's conversations.
func (s *Service) listConversations(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	var query struct {
		Before *string `json:"before"`
		Limit  *int64  `json:"limit"`
	}
	if err := c.DecodeQuery(&query); err != nil {
		return err
	}
	var before *Cursor
	if query.Before != nil && *query.Before != "" {
		cursor, ok := ParseCursor(*query.Before)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, "invalid_cursor", "Invalid cursor", "Bad cursor.")
		}
		before = &cursor
	}
	limit := int64(historyPage)
	if query.Limit != nil {
		limit = min(max(*query.Limit, 1), maxHistoryPage)
	}
	rows, err := s.store.List(c.Context(), m.workspaceID, m.userID, before, limit, timestamp.Now())
	if err != nil {
		return unavailable(err)
	}
	var next any
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = Cursor{UpdatedAt: last.UpdatedAt, ID: last.ID}.String()
	}
	views := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		views = append(views, summaryView(row))
	}
	return c.OK(map[string]any{"conversations": views, "next_cursor": next})
}

// openConversation is one of the member's conversations with its messages, as the panel showed them.
func (s *Service) openConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	now := timestamp.Now()
	found, err := s.store.Get(c.Context(), conversationID, m.workspaceID, m.userID, now)
	if err != nil {
		return unavailable(err)
	}
	if found == nil {
		return noConversation()
	}
	return s.conversationResponse(c, found, now)
}

func (s *Service) renameConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	var body struct {
		Title string `json:"title"`
	}
	if err := c.DecodeJSON(&body); err != nil {
		return err
	}
	title, ok := CleanTitle(body.Title)
	if !ok {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_title", "Invalid title",
			fmt.Sprintf("Give the chat a name of at most %d characters.", maxTitleRunes))
	}
	renamed, err := s.store.Rename(c.Context(), conversationID, m.workspaceID, m.userID, title, timestamp.Now())
	if err != nil {
		return unavailable(err)
	}
	if renamed == nil {
		return noConversation()
	}
	return c.OK(map[string]any{"conversation": summaryView(*renamed)})
}

func (s *Service) deleteConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	result, err := s.store.Delete(c.Context(), conversationID, m.workspaceID, m.userID, timestamp.Now())
	if err != nil {
		return unavailable(err)
	}
	switch result {
	case SwitchBusy:
		return stillWorking()
	case SwitchNotFound:
		return noConversation()
	}
	return c.NoContent()
}

// continueConversation makes an earlier conversation the active one again. The conversation that was active is
// archived, and its waiting approval expires.
func (s *Service) continueConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	now := timestamp.Now()
	resumed, result, err := s.store.Resume(c.Context(), conversationID, m.workspaceID, m.userID, now)
	if err != nil {
		return unavailable(err)
	}
	switch result {
	case SwitchBusy:
		return stillWorking()
	case SwitchNotFound:
		return noConversation()
	}
	// a continued chat keeps its model pick; its next run checks it against the allowed models again
	return s.conversationResponse(c, resumed, now)
}

func modelOf(settings *AISettings) string {
	if settings == nil {
		return DefaultModel
	}
	return settings.Model
}

func (s *Service) currentConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	now := timestamp.Now()
	settings, err := s.settings.Get(c.Context(), m.workspaceID)
	if err != nil {
		return unavailable(err)
	}
	canManage, err := s.settings.CanManage(c.Context(), m.workspaceID, m.userID)
	if err != nil {
		return unavailable(err)
	}
	current, err := s.store.Current(c.Context(), m.workspaceID, m.userID, now)
	if err != nil {
		return unavailable(err)
	}
	var view any
	if current != nil {
		view = conversationView(current, settings, now)
	}
	return c.OK(map[string]any{
		"conversation": view,
		"setup":        s.resolveKey(m.workspaceID, settings).word,
		"can_manage":   canManage,
		"model":        modelOf(settings),
		"models":       ChatModels(settings),
	})
}

func (s *Service) newConversation(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	now := timestamp.Now()
	created, err := s.store.Create(c.Context(), m.workspaceID, m.userID, newNonce(), now)
	if err != nil {
		return unavailable(err)
	}
	if created == nil {
		return stillWorking()
	}
	return s.conversationResponse(c, created, now)
}

// setChatModel picks the model of the member's own open chat: only one of the workspace's allowed models (the server
// never takes a model name it did not offer). Each run checks the pick again, as an admin can take it off the list
// later.
func (s *Service) setChatModel(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	var body struct {
		// Model nil: the workspace's model.
		Model *string `json:"model"`
	}
	if err := c.DecodeJSON(&body); err != nil {
		return err
	}
	settings, err := s.settings.Get(c.Context(), m.workspaceID)
	if err != nil {
		return unavailable(err)
	}
	allowed := ChatModels(settings)
	var picked *string
	switch {
	// the workspace's own model is stored as no pick, so the chat follows a later change of that model
	case body.Model == nil || *body.Model == allowed[0]:
	case contains(allowed, *body.Model):
		picked = body.Model
	default:
		return httpx.NewError(http.StatusUnprocessableEntity, "model_not_allowed", "Model not allowed",
			"This workspace does not allow that model for chats.")
	}
	changed, err := s.store.SetModel(c.Context(), conversationID, m.workspaceID, m.userID, picked, timestamp.Now())
	if err != nil {
		return unavailable(err)
	}
	if !changed {
		return httpx.NewError(http.StatusNotFound, "conversation_gone", "Not found",
			"This chat is not the open one any more. Start a new chat, or continue it from the history.")
	}
	model, _ := RunModel(settings, picked)
	return c.OK(map[string]any{"model": model, "models": allowed})
}

func (s *Service) stop(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), notFound("No such conversation."))
	if err != nil {
		return err
	}
	// Only the owner's own conversation: checked before the run is touched.
	found, err := s.store.Get(c.Context(), conversationID, m.workspaceID, m.userID, timestamp.Now())
	if err != nil {
		return unavailable(err)
	}
	if found == nil {
		return notFound("No such conversation.")
	}
	s.mu.Lock()
	active := s.runs[conversationID]
	s.mu.Unlock()
	if active != nil {
		active.cancel()
	}
	// a run on another server of the database sees this within stopPollInterval
	if err := s.store.RequestStop(c.Context(), m.workspaceID, conversationID); err != nil {
		return unavailable(err)
	}
	return c.NoContent()
}

// undoChanges undoes changes Ask AI made in the member's own active conversation, with the member's own access
// (undo.go). It is not a tool: only the user asks for it, from the panel. It is refused while a run holds the
// conversation.
func (s *Service) undoChanges(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	conversationID, err := httpx.ParseID(c.Path("conversation_id"), noConversation())
	if err != nil {
		return err
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.DecodeJSON(&body); err != nil {
		return err
	}
	valid := len(body.IDs) > 0 && len(body.IDs) <= maxUndoIDs
	for _, undoID := range body.IDs {
		valid = valid && undoID != "" && len(undoID) <= 64
	}
	if !valid {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_ids", "Invalid ids",
			fmt.Sprintf("Name between 1 and %d changes to undo.", maxUndoIDs))
	}
	ctx := c.Context()
	keep := context.WithoutCancel(ctx)
	now := timestamp.Now()
	// only the owner's own conversation, and only the active one: an earlier chat of the history is read-only
	conversation, err := s.store.Get(ctx, conversationID, m.workspaceID, m.userID, now)
	switch {
	case err != nil:
		return unavailable(err)
	case conversation == nil:
		return noConversation()
	case !conversation.Active:
		return httpx.NewError(http.StatusConflict, "read_only", "Read only",
			"This is an earlier chat: continue it to undo its changes.")
	}
	// one writer at a time: never while a run holds the conversation
	lease := "undo-" + id.New().String()
	leased, err := s.store.Lease(ctx, conversation, lease, now.Int64()+undoLease, now)
	if err != nil {
		return unavailable(err)
	}
	if !leased {
		return httpx.NewError(http.StatusConflict, "busy", "Busy",
			"Ask AI is still working on this conversation; undo when it has finished.")
	}
	// the state as the last run saved it, still the active conversation
	fresh, err := s.store.GetActive(ctx, conversationID, m.workspaceID, m.userID, timestamp.Now())
	if err != nil || fresh == nil {
		if releaseErr := s.store.Release(keep, conversation, lease); releaseErr != nil {
			slog.Warn("assistant undo lease could not be released", "error", releaseErr)
		}
		if err == nil {
			return noConversation()
		}
		return unavailable(err)
	}
	tools := &sessionTools{tools: s.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
		return s.principal(ctx, m.workspaceID, fresh.ID, m.userID)
	}}
	state := fresh.State
	save := func(state *ConversationState) bool {
		at := timestamp.Now()
		saved, err := s.store.Save(keep, fresh, state, lease, false, at.Int64()+undoLease, at)
		if err != nil {
			slog.Warn("assistant conversation could not be saved during an undo", "error", err)
		}
		return err == nil && saved
	}
	results := undo(keep, &state, body.IDs, tools, save, timestamp.Now().Int64())
	if saved, err := s.store.Save(keep, fresh, &state, lease, true, 0, timestamp.Now()); err != nil || !saved {
		if err != nil {
			slog.Warn("assistant conversation could not be saved after an undo", "error", err)
		}
		// the conversation is not left held for the rest of the lease
		if err := s.store.Release(keep, fresh, lease); err != nil {
			slog.Warn("assistant undo lease could not be released", "error", err)
		}
	}
	s.auditUndo(keep, fresh, m.userID, results)
	return c.OK(map[string]any{"results": results})
}

// undoLease is how long an undo holds its conversation at most (each save renews it).
const undoLease = 60_000

// auditUndo writes an assistant.undo audit row for each undo that was tried on a task (not for one refused from its
// stored state), with the task and the change undone.
func (s *Service) auditUndo(ctx context.Context, conversation *Conversation, userID id.ID, results []UndoResult) {
	err := func() error {
		tx, err := s.db.WorkspaceTransaction(ctx, conversation.WorkspaceID.String())
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, result := range results {
			if !result.Attempted {
				continue
			}
			outcome := audit.Failure
			if result.Outcome == "undone" {
				outcome = audit.Success
			}
			if err := audit.Record(ctx, tx, conversation.WorkspaceID, audit.Entry{ActorID: &userID,
				Action: "assistant.undo", Outcome: outcome, ResourceType: "assistant_conversation",
				ResourceID: &conversation.ID, RequestID: requestID,
				Metadata: map[string]any{"outcome": result.Outcome, "via": "assistant", "task_id": result.TaskID,
					"tool": result.Tool}, Now: timestamp.Now()}); err != nil {
				return err
			}
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("assistant undo audit rows could not be written", "error", err)
	}
}

// runInput is the AG-UI RunAgentInput. Fields the run does not read (state, tools, forwardedProps) are ignored.
type runInput struct {
	ThreadID string            `json:"threadId"`
	RunID    string            `json:"runId"`
	Messages []json.RawMessage `json:"messages"`
	Resume   []struct {
		InterruptID string `json:"interruptId"`
		Status      string `json:"status"`
		Payload     struct {
			Approved bool   `json:"approved"`
			Reason   string `json:"reason"`
			// Items are the ids of a batch's changes the user approves (absent for a single change).
			Items json.RawMessage `json:"items"`
		} `json:"payload"`
	} `json:"resume"`
	Context []struct {
		Description string          `json:"description"`
		Value       json.RawMessage `json:"value"`
	} `json:"context"`
}

func (in *runInput) contextValue(description string) (string, bool) {
	for _, entry := range in.Context {
		if entry.Description == description {
			var value string
			if json.Unmarshal(entry.Value, &value) == nil {
				return value, true
			}
			return "", false
		}
	}
	return "", false
}

// followAlong is the client's Follow along switch, sent with every run (default on, as in the client).
func (in *runInput) followAlong() bool {
	value, ok := in.contextValue("followAlong")
	return !ok || value != "off"
}

func messageText(raw json.RawMessage) (string, string) {
	var message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &message) != nil {
		return "", ""
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return message.Role, text
	}
	var parts []struct {
		Text *string `json:"text"`
	}
	if json.Unmarshal(message.Content, &parts) == nil {
		texts := []string{}
		for _, part := range parts {
			if part.Text != nil {
				texts = append(texts, *part.Text)
			}
		}
		return message.Role, strings.Join(texts, "\n")
	}
	return message.Role, ""
}

// parseItems reads the ids a batch answer approves: an array of at most maxUndoIDs ids, each 1 to 64 characters. The
// engine checks them against the batch it stored.
func parseItems(raw json.RawMessage) ([]string, bool) {
	if string(raw) == "null" {
		return nil, true
	}
	var items []string
	if json.Unmarshal(raw, &items) != nil || len(items) > maxUndoIDs {
		return nil, false
	}
	for _, item := range items {
		if item == "" || len(item) > 64 {
			return nil, false
		}
	}
	if items == nil {
		items = []string{}
	}
	return items, true
}

// parseInput is what the run is asked to do. The client's transcript is never trusted: only its last user message
// (a new question) or its answer to the pending approval is read.
func parseInput(in *runInput) (Input, string) {
	if len(in.Resume) > 0 {
		entry := in.Resume[0]
		resolved := entry.Status == "resolved"
		input := Input{Resume: true, InterruptID: entry.InterruptID, Approved: resolved && entry.Payload.Approved,
			AllowForConversation: resolved && entry.Payload.Reason == "allow_for_conversation"}
		if resolved && entry.Payload.Items != nil {
			items, ok := parseItems(entry.Payload.Items)
			if !ok {
				return Input{}, "The changes to make are not valid."
			}
			input.Items = items
		}
		return input, ""
	}
	if len(in.Messages) == 0 {
		return Input{}, "Send a message."
	}
	role, text := messageText(in.Messages[len(in.Messages)-1])
	text = strings.TrimSpace(text)
	if role != "user" || text == "" {
		return Input{}, "Send a message."
	}
	if utf8.RuneCountInString(text) > maxMessageChars {
		return Input{}, "That message is too long; keep it under 8,000 characters."
	}
	page, _ := in.contextValue("page")
	input := Input{Text: text, Page: page}
	for _, entry := range in.Context {
		if entry.Description == "mentions" {
			input.Mentions = parseMentions(entry.Value, text)
			break
		}
	}
	return input, ""
}

// sse is an open text/event-stream response. Writes are serialized; the keep-alive comments share the lock.
type sse struct {
	mu sync.Mutex
	c  *httpx.Ctx
}

func startSSE(c *httpx.Ctx) *sse {
	header := c.W.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	c.W.WriteHeader(http.StatusOK)
	return &sse{c: c}
}

func (s *sse) write(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := io.WriteString(s.c.W, text); err != nil {
		return
	}
	_ = http.NewResponseController(s.c.W).Flush()
}

func (s *sse) send(event Event) {
	encoded, err := jsonx.Marshal(event)
	if err != nil {
		slog.Error("assistant event does not encode", "error", err)
		return
	}
	s.write("data: " + string(encoded) + "\n\n")
}

// notice is an SSE response that only carries a short message (no run happens).
func notice(c *httpx.Ctx, threadID, runID, text, errorMessage, errorCode string) error {
	stream := startSSE(c)
	out := &Emitter{Send: stream.send}
	out.runStarted(threadID, runID)
	if text != "" {
		messageID := newMessageID("msg")
		out.textStart(messageID)
		out.textContent(messageID, text)
		out.textEnd(messageID)
	}
	if errorCode != "" {
		out.runError(errorMessage, errorCode)
	} else {
		out.runFinished(threadID, runID, nil)
	}
	return nil
}

func (s *Service) run(c *httpx.Ctx) error {
	m, err := s.member(c)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(c.R.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return httpx.NewError(http.StatusRequestEntityTooLarge, "payload_too_large", "Payload too large",
				"The request body is too large.")
		}
		return httpx.NewError(http.StatusBadRequest, "invalid_request", "Invalid request", "The body is not readable.")
	}
	var in runInput
	if err := json.Unmarshal(body, &in); err != nil {
		return httpx.NewError(http.StatusBadRequest, "invalid_request", "Invalid request", "The body is not JSON.")
	}
	ctx := c.Context()
	now := timestamp.Now()
	// only the member's active conversation runs (an archived one must be continued first)
	var current *Conversation
	if conversationID, err := id.Parse(in.ThreadID); err == nil {
		if current, err = s.store.GetActive(ctx, conversationID, m.workspaceID, m.userID, now); err != nil {
			return unavailable(err)
		}
	}
	if current == nil {
		return notice(c, in.ThreadID, in.RunID, "", "This conversation has ended (another chat is open now). Start a "+
			"new chat, or continue it from the history.", "conversation_gone")
	}
	input, refusal := parseInput(&in)
	if refusal != "" {
		return notice(c, in.ThreadID, in.RunID, "", refusal, "invalid_input")
	}
	settings, err := s.settings.Get(ctx, m.workspaceID)
	if err != nil {
		return unavailable(err)
	}
	key := s.resolveKey(m.workspaceID, settings)
	switch key.word {
	case "no_key":
		return notice(c, in.ThreadID, in.RunID, "Ask AI needs an Anthropic API key first. A workspace owner or admin "+
			"can add one in Settings → AI.", "", "")
	case "no_app_key":
		return notice(c, in.ThreadID, in.RunID, "The server cannot open this workspace's API key (ORBIT_APP_KEY is "+
			"missing or changed). A workspace admin can enter the key again in Settings → AI.", "", "")
	}
	if !input.Resume {
		if encoded, err := encodeState(&current.State); err == nil && len(encoded) > maxStateBytes {
			return notice(c, in.ThreadID, in.RunID, "This conversation is full. Start a new chat.", "", "")
		}
	}
	leaseEnd := leaseUntil(now, s.options.Limits)
	// The previous run saves right before its response ends: wait a moment for its lease before refusing.
	leased := false
	for attempt := 0; attempt < 10 && !leased; attempt++ {
		if attempt > 0 && !sleepCtx(ctx, 300*time.Millisecond) {
			return nil
		}
		if leased, err = s.store.Lease(ctx, current, in.RunID, leaseEnd, timestamp.Now()); err != nil {
			return unavailable(err)
		}
	}
	if !leased {
		return notice(c, in.ThreadID, in.RunID, "", "Ask AI is still working on this conversation.", "busy")
	}
	keep := context.WithoutCancel(ctx)
	release := func(state *ConversationState) {
		if _, err := s.store.Save(keep, current, state, in.RunID, true, 0, timestamp.Now()); err != nil {
			slog.Warn("assistant conversation could not be saved", "error", err)
		}
	}
	// the state as the previous run saved it
	fresh, err := s.store.GetActive(ctx, current.ID, m.workspaceID, m.userID, timestamp.Now())
	if err != nil || fresh == nil {
		release(&current.State)
		return unavailable(err)
	}
	current = fresh
	// the chat's model as stored now (a pick made while this run waited for the lease counts), checked again
	model, dropped := RunModel(settings, current.Model)
	state := current.State
	if state.Nonce == "" {
		state.Nonce = newNonce()
	}
	// A chat left alone longer than the panel keeps it open (a tab left open) starts afresh, as a continued one does:
	// what waited for approval expires and "Allow in this chat" ends.
	if now.Int64()-current.UpdatedAt > idleWindow {
		dropped := pendingChanges(&state)
		if retire(&state) {
			// saved at once with the declined audit of what waited, so it is audited exactly once whatever the run does
			if _, err := s.store.SaveAuditing(keep, current, &state, in.RunID, false, leaseEnd, dropped, now); err != nil {
				release(&current.State)
				return unavailable(err)
			}
		}
	}
	var workspaceName string
	_ = s.db.Pool().QueryRowContext(ctx, "SELECT name FROM workspaces WHERE id = $1", m.workspaceID).Scan(&workspaceName)
	system := systemPrompt(who{UserName: m.name, UserEmail: m.email, UserID: m.userID, WorkspaceName: workspaceName,
		WorkspaceID: m.workspaceID, Today: now.Time().Format("Monday 2006-01-02") + " (UTC)"}, state.Nonce)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	active := &activeRun{cancel: cancel}
	s.mu.Lock()
	s.runs[current.ID] = active
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		// a later run of the same conversation may have registered itself meanwhile
		if s.runs[current.ID] == active {
			delete(s.runs, current.ID)
		}
		s.mu.Unlock()
	}()

	stream := startSSE(c)
	// The keep-alive comments stop, and their goroutine ends, before the handler returns: nothing writes to the
	// response after that.
	stopKeepAlive := make(chan struct{})
	keepAliveDone := make(chan struct{})
	defer func() {
		close(stopKeepAlive)
		<-keepAliveDone
	}()
	go func() {
		defer close(keepAliveDone)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		// Stop on another server: it marks the conversation, and this run polls the mark
		poll := time.NewTicker(stopPollInterval)
		defer poll.Stop()
		for {
			select {
			case <-stopKeepAlive:
				return
			case <-ticker.C:
				stream.write(": keep-alive\n\n")
			case <-poll.C:
				if stop, err := s.store.StopRequested(runCtx, current.ID, in.RunID); err == nil && stop {
					cancel()
				}
			}
		}
	}()
	out := &Emitter{Send: stream.send}
	// an admin took the chat's model off the list: the chat goes back to the workspace's model, and says so once
	if dropped != "" {
		if cleared, err := s.store.ClearModel(keep, current, dropped); err != nil {
			slog.Warn("assistant chat model could not be cleared", "error", err)
		} else if cleared {
			out.AfterStart = Event{"type": "CUSTOM", "name": "orbit.model_fallback",
				"value": map[string]any{"model": model, "previous": dropped}}
		}
	}
	tools := &sessionTools{tools: s.tools, principal: func(ctx context.Context) (*apitokens.Principal, error) {
		return s.principal(ctx, m.workspaceID, current.ID, m.userID)
	}}
	engine := &Engine{
		Provider:    s.provider(key.key, m.userID),
		Tools:       tools,
		Targets:     newTargetResolver(tools, s.db, m.workspaceID),
		Hooks:       &dbHooks{service: s, conversation: current, userID: m.userID, runID: in.RunID},
		Registry:    s.registry,
		Model:       model,
		System:      system,
		WorkspaceID: m.workspaceID,
		ThreadID:    in.ThreadID,
		RunID:       in.RunID,
		Out:         out,
		Limits:      s.options.Limits,
		FollowAlong: in.followAlong(),
	}
	if engine.Run(runCtx, &state, input) == OutcomeCancelled {
		out.runFinished(in.ThreadID, in.RunID, nil)
	}
	// saved before the response ends, so the next run finds the lease free
	release(&state)
	return nil
}

// PurgeConversations deletes the conversations past their 30 days after the last use, those of users who left their
// workspace, and token usage rows older than 31 days (the assistant.purge job runs it every hour). It returns how many
// conversations it deleted.
func (s *Service) PurgeConversations(ctx context.Context) (int64, error) {
	now := timestamp.Now()
	deleted, err := s.store.PurgeExpired(ctx, now)
	if err != nil {
		return deleted, err
	}
	// token usage past what Settings → AI shows (counts only, no content)
	_, err = s.store.PurgeUsage(ctx, now)
	return deleted, err
}

// stopPollInterval is how often a run checks whether Stop was asked on another server.
const stopPollInterval = 2 * time.Second

// leaseUntil is the end of a run's lease taken or renewed at now: the run's time limit and a margin for its last
// save. Each checkpoint renews it, so a run that is still working keeps its conversation.
func leaseUntil(now timestamp.Millis, limits Limits) int64 {
	return now.Int64() + limits.RunTime.Milliseconds() + 60_000
}

// activeRun is a run on this server, for Stop.
type activeRun struct {
	cancel context.CancelFunc
}

// errNoLongerMember: the member left the workspace (or became a guest) while a run worked.
var errNoLongerMember = errors.New("no longer a member of the workspace")

// principal is the signed-in member as a tool principal: their own access, every project they can see. It is not a
// token: writes are attributed to the member with via: "assistant". It is read for every tool call, so a member who
// was removed during a run can do nothing more.
func (s *Service) principal(ctx context.Context, workspaceID, conversationID, userID id.ID) (*apitokens.Principal, error) {
	if actor, err := accessActor(ctx, s.db, workspaceID, userID); err != nil {
		return nil, err
	} else if !actor {
		return nil, errNoLongerMember
	}
	projects, err := apitokens.LiveProjects(ctx, s.db.Pool(), workspaceID, &userID)
	if err != nil {
		return nil, err
	}
	return &apitokens.Principal{TokenID: conversationID, WorkspaceID: workspaceID, ProjectIDs: projects,
		AllProjects: true, CreatorID: userID, ActorID: userID,
		Scopes: []apitokens.Scope{apitokens.TasksWrite, apitokens.DocsWrite, apitokens.ChatRead}}, nil
}

// sessionTools runs the MCP tools as the member. The principal is read again for every call (as MCP reads it for
// every request), so a project created earlier in the run is reachable.
type sessionTools struct {
	tools     *mcp.Tools
	principal func(ctx context.Context) (*apitokens.Principal, error)
}

type toolMessageError string

func (e toolMessageError) Error() string { return string(e) }

func (t *sessionTools) Call(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(input, &args); err != nil || args == nil {
		return nil, toolMessageError("The arguments must be an object.")
	}
	principal, err := t.principal(ctx)
	if errors.Is(err, errNoLongerMember) {
		return nil, toolMessageError("Not run: you are no longer a member of this workspace.")
	}
	if err != nil {
		slog.Warn("assistant tool principal could not be read", "error", err)
		return nil, toolMessageError("Orbit could not check your access right now. Try again.")
	}
	out, rpcErr := t.tools.CallAssistant(ctx, principal, name, args)
	if rpcErr != nil {
		return nil, toolMessageError(rpcErr.Message)
	}
	var result struct {
		Content []struct {
			Text *string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, toolMessageError("The tool failed.")
	}
	if result.IsError {
		texts := []string{}
		for _, part := range result.Content {
			if part.Text != nil {
				texts = append(texts, *part.Text)
			}
		}
		if len(texts) == 0 {
			return nil, toolMessageError("The tool failed.")
		}
		return nil, toolMessageError(strings.Join(texts, "\n"))
	}
	if len(result.StructuredContent) == 0 {
		return json.RawMessage("null"), nil
	}
	return result.StructuredContent, nil
}

// Lookup is a read for the cards: count_tasks counts what a list_tasks call matches over every page (not a tool of
// the model); any other name runs that tool.
func (t *sessionTools) Lookup(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	if name != countTasksLookup {
		return t.Call(ctx, name, input)
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(input, &args); err != nil || args == nil {
		return nil, toolMessageError("The arguments must be an object.")
	}
	principal, err := t.principal(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := t.tools.CountAssistantTasks(ctx, principal, args)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(jsonText(map[string]any{"items": counts})), nil
}

// dbHooks are a run's database hooks.
type dbHooks struct {
	service      *Service
	conversation *Conversation
	userID       id.ID
	runID        string
}

func (h *dbHooks) TakeRequest(ctx context.Context) Gate {
	return h.service.settings.Gate(ctx, h.conversation.WorkspaceID, h.userID, timestamp.Now())
}

func (h *dbHooks) ReserveUsage(ctx context.Context, model string, estimate Usage) (id.ID, Gate) {
	workspaceID := h.conversation.WorkspaceID
	settings, err := h.service.settings.Get(ctx, workspaceID)
	if err != nil {
		slog.Warn("assistant usage could not be reserved; the request is refused", "error", err)
		return id.ID{}, GateUnavailable
	}
	reservation, fits, err := h.service.settings.ReserveUsage(ctx, workspaceID, h.userID, h.conversation.ID, model,
		estimate, h.service.settings.EffectiveCap(settings), timestamp.Now())
	switch {
	case err != nil:
		slog.Warn("assistant usage could not be reserved; the request is refused", "error", err)
		return id.ID{}, GateUnavailable
	case !fits:
		return id.ID{}, GateDailyCap
	}
	return reservation, GateOpen
}

func (h *dbHooks) SettleUsage(ctx context.Context, reservation id.ID, model string, usage Usage) {
	// on failure the reservation (the estimate) stays: the limit errs on the safe side
	if err := h.service.settings.SettleUsage(ctx, h.conversation.WorkspaceID, reservation, model, usage); err != nil {
		slog.Warn("assistant usage could not be settled", "error", err)
	}
}

func (h *dbHooks) AuditChange(ctx context.Context, tool, outcome string) {
	workspaceID := h.conversation.WorkspaceID
	err := func() error {
		tx, err := h.service.db.WorkspaceTransaction(ctx, workspaceID.String())
		if err != nil {
			return err
		}
		defer tx.Rollback()
		result := audit.Success
		if outcome == "failed" {
			result = audit.Failure
		}
		if err := audit.Record(ctx, tx, workspaceID, audit.Entry{ActorID: &h.userID, Action: "assistant.change",
			Outcome: result, ResourceType: "assistant_conversation", ResourceID: &h.conversation.ID,
			RequestID: requestID, Metadata: map[string]any{"tool": tool, "outcome": outcome, "via": "assistant"},
			Now: timestamp.Now()}); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		slog.Warn("assistant audit row could not be written", "error", err)
	}
}

func (h *dbHooks) Checkpoint(ctx context.Context, state *ConversationState) bool {
	now := timestamp.Now()
	saved, err := h.service.store.Save(ctx, h.conversation, state, h.runID, false, leaseUntil(now,
		h.service.options.Limits), now)
	if err != nil {
		slog.Warn("assistant conversation could not be saved", "error", err)
		return false
	}
	return saved
}

// ---- settings ----

type settingsBody struct {
	Model string `json:"model"`
	// APIKey: absent, null or blank keeps the stored key.
	APIKey *string `json:"api_key"`
	// DailyTokenCap is the tokens per UTC day for the whole workspace (cache reads count a tenth); absent or null
	// keeps it.
	DailyTokenCap *int64 `json:"daily_token_cap"`
	// AllowedModels are the other models members may pick per chat; absent or null keeps them.
	AllowedModels *[]string `json:"allowed_models"`
}

type testBody struct {
	APIKey *string `json:"api_key"`
}

const (
	invalidKeyText        = "That does not look like an Anthropic API key (it starts with sk-ant-)."
	invalidGatewayKeyText = "That does not look like a gateway key (it starts with sk-)."
)

// validKey: an Anthropic key (sk-ant-…), or behind a gateway any sk-… key (a LiteLLM virtual key, for one).
func validKey(key string, viaGateway bool) bool {
	prefix := "sk-ant-"
	if viaGateway {
		prefix = "sk-"
	}
	if !strings.HasPrefix(key, prefix) || len(key) < 20 || len(key) > 400 {
		return false
	}
	for _, c := range key {
		if !(c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (s *Service) invalidKeyText() string {
	if s.options.Gateway != nil {
		return invalidGatewayKeyText
	}
	return invalidKeyText
}

func settingsProblem(err error) error {
	var aboveMax *AboveServerMaxError
	switch {
	case errors.Is(err, ErrSettingsNotFound):
		return notFound("No such workspace.")
	case errors.Is(err, ErrNotManager):
		return httpx.NewError(http.StatusForbidden, "forbidden", "Forbidden",
			"Only workspace owners and admins can change the AI settings.")
	case errors.Is(err, ErrNoAppKey):
		return httpx.NewError(http.StatusConflict, "app_key_missing", "App key missing",
			"The server has no ORBIT_APP_KEY, so it cannot store an API key safely.")
	case errors.Is(err, ErrSealing):
		return httpx.NewError(http.StatusConflict, "key_unreadable", "Key unreadable",
			"The stored API key cannot be opened with this server's app key. Enter it again.")
	case errors.As(err, &aboveMax):
		return httpx.NewError(http.StatusUnprocessableEntity, "daily_token_cap_above_server_max", "Limit too high",
			fmt.Sprintf("This workspace uses the server's API key, so its daily token limit is at most %d. Add the "+
				"workspace's own key to set a higher one.", aboveMax.Max))
	case errors.Is(err, ErrInvalidCap):
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_daily_token_cap", "Invalid limit",
			"The daily token limit must be between 1 and 1,000,000,000.")
	case errors.Is(err, ErrUnknownModel):
		return httpx.NewError(http.StatusUnprocessableEntity, "unknown_model", "Unknown model",
			"Pick one of the offered models.")
	default:
		return unavailable(err)
	}
}

// manager is the signed-in member when they may manage the settings (integrations.manage): 403 otherwise.
func (s *Service) manager(c *httpx.Ctx) (*member, error) {
	m, err := s.member(c)
	if err != nil {
		return nil, err
	}
	allowed, err := s.settings.CanManage(c.Context(), m.workspaceID, m.userID)
	if err != nil {
		return nil, settingsProblem(err)
	}
	if !allowed {
		return nil, settingsProblem(ErrNotManager)
	}
	return m, nil
}

func usageView(rows []ModelUsage) map[string]any {
	var total UsageTotals
	cost := 0.0
	var unpriced int64
	models := []map[string]any{}
	for _, row := range rows {
		total.Requests += row.Requests
		total.InputTokens += row.InputTokens
		total.OutputTokens += row.OutputTokens
		total.CacheReadTokens += row.CacheReadTokens
		total.CacheWriteTokens += row.CacheWriteTokens
		if estimate, ok := EstimatedCost(row.Model, row.LongPrompt, row.UsageTotals); ok {
			cost += estimate
		} else {
			unpriced += row.Requests
		}
		models = append(models, map[string]any{"model": row.Model, "long_prompt": row.LongPrompt,
			"totals": totalsView(row.UsageTotals)})
	}
	return map[string]any{
		"models": models,
		"total":  totalsView(total),
		// in dollars, to a hundredth of a cent; the page rounds it
		"estimated_cost_usd": math.Round(cost*10_000) / 10_000,
		"unpriced_requests":  unpriced,
	}
}

func totalsView(t UsageTotals) map[string]any {
	return map[string]any{"requests": t.Requests, "input_tokens": t.InputTokens, "output_tokens": t.OutputTokens,
		"cache_read_tokens": t.CacheReadTokens, "cache_write_tokens": t.CacheWriteTokens}
}

func (s *Service) settingsView(ctx context.Context, workspaceID id.ID) (map[string]any, error) {
	settings, err := s.settings.Get(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	now := timestamp.Now()
	today, err := s.settings.UsageSince(ctx, workspaceID, timestamp.FromMillis(dayStart(now)))
	if err != nil {
		return nil, err
	}
	month, err := s.settings.UsageSince(ctx, workspaceID, timestamp.FromMillis(now.Int64()-30*dayMillis))
	if err != nil {
		return nil, err
	}
	tokensToday, err := s.settings.TokensToday(ctx, workspaceID, now)
	if err != nil {
		return nil, err
	}
	own := settings != nil && settings.Key != nil
	var last4, source any
	switch {
	case own:
		last4, source = settings.Key.Last4, "workspace"
	case s.options.ServerKey != "":
		source = "server"
	}
	maxCap := s.settings.ServerKeyMax()
	if own {
		maxCap = MaxDailyTokenCap
	}
	return map[string]any{
		"provider":            ProviderAnthropic,
		"model":               modelOf(settings),
		"models":              OfferedModels,
		"allowed_models":      ChatModels(settings),
		"key":                 map[string]any{"set": own || s.options.ServerKey != "", "last4": last4, "source": source},
		"app_key":             s.options.AppKey != nil,
		"gateway":             s.options.Gateway != nil,
		"usage":               map[string]any{"today": usageView(today), "last_30_days": usageView(month)},
		"daily_token_cap":     s.settings.EffectiveCap(settings),
		"max_daily_token_cap": maxCap,
		"tokens_today":        tokensToday,
	}, nil
}

func (s *Service) getSettings(c *httpx.Ctx) error {
	m, err := s.manager(c)
	if err != nil {
		return err
	}
	view, err := s.settingsView(c.Context(), m.workspaceID)
	if err != nil {
		return settingsProblem(err)
	}
	return c.OK(view)
}

func (s *Service) saveSettings(c *httpx.Ctx) error {
	var body settingsBody
	if err := c.DecodeJSON(&body); err != nil {
		return err
	}
	m, err := s.manager(c)
	if err != nil {
		return err
	}
	var change KeyChange
	if body.APIKey != nil {
		if key := strings.TrimSpace(*body.APIKey); key != "" {
			if !validKey(key, s.options.Gateway != nil) {
				return httpx.NewError(http.StatusUnprocessableEntity, "invalid_key", "Invalid key", s.invalidKeyText())
			}
			if s.options.AppKey == nil {
				return settingsProblem(ErrNoAppKey)
			}
			sealed, err := SealKey(s.options.AppKey, m.workspaceID, key)
			if err != nil {
				return settingsProblem(err)
			}
			change = KeyChange{Set: true, Key: sealed}
		}
	}
	if err := s.settings.Save(c.Context(), m.workspaceID, m.userID, body.Model, change, body.DailyTokenCap,
		body.AllowedModels, timestamp.Now()); err != nil {
		return settingsProblem(err)
	}
	view, err := s.settingsView(c.Context(), m.workspaceID)
	if err != nil {
		return settingsProblem(err)
	}
	return c.OK(view)
}

func (s *Service) removeKey(c *httpx.Ctx) error {
	m, err := s.manager(c)
	if err != nil {
		return err
	}
	settings, err := s.settings.Get(c.Context(), m.workspaceID)
	if err != nil {
		return settingsProblem(err)
	}
	if err := s.settings.Save(c.Context(), m.workspaceID, m.userID, modelOf(settings), KeyChange{Remove: true}, nil,
		nil, timestamp.Now()); err != nil {
		return settingsProblem(err)
	}
	view, err := s.settingsView(c.Context(), m.workspaceID)
	if err != nil {
		return settingsProblem(err)
	}
	return c.OK(view)
}

// testKey checks a key (the one typed in, else the stored one) with the free model list request.
func (s *Service) testKey(c *httpx.Ctx) error {
	m, err := s.manager(c)
	if err != nil {
		return err
	}
	var body testBody
	raw, err := io.ReadAll(c.R.Body)
	if err != nil {
		return httpx.NewError(http.StatusBadRequest, "invalid_request", "Invalid request", "The body is not readable.")
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := httpx.DecodeStrict(raw, &body); err != nil {
			return httpx.NewError(http.StatusBadRequest, "invalid_request", "Invalid request", "The body is not valid.")
		}
	}
	var key string
	if body.APIKey != nil && strings.TrimSpace(*body.APIKey) != "" {
		key = strings.TrimSpace(*body.APIKey)
		if !validKey(key, s.options.Gateway != nil) {
			return c.OK(map[string]any{"ok": false, "error": s.invalidKeyText()})
		}
	} else {
		settings, err := s.settings.Get(c.Context(), m.workspaceID)
		if err != nil {
			return settingsProblem(err)
		}
		resolved := s.resolveKey(m.workspaceID, settings)
		switch resolved.word {
		case "no_key":
			return c.OK(map[string]any{"ok": false, "error": "No API key is set."})
		case "no_app_key":
			return settingsProblem(ErrSealing)
		}
		key = resolved.key
	}
	// the free model list still counts against the user's per-minute limit; a database error refuses (fail closed)
	if open, err := s.settings.TakeRequest(c.Context(), m.userID, timestamp.Now()); err != nil || !open {
		return c.OK(map[string]any{"ok": false, "error": "Too many requests; wait a minute."})
	}
	lister, ok := s.provider(key, m.userID).(interface {
		Models(ctx context.Context) ([]string, *ProviderError)
	})
	if !ok {
		return c.OK(map[string]any{"ok": false, "error": "This provider cannot list its models."})
	}
	models, failure := lister.Models(c.Context())
	if failure != nil {
		return c.OK(map[string]any{"ok": false, "error": providerErrorText(failure, "this model")})
	}
	available := []string{}
	for _, offered := range OfferedModels {
		if contains(models, offered) {
			available = append(available, offered)
		}
	}
	return c.OK(map[string]any{"ok": true, "available": available, "models": models})
}

// accessActor reports whether the user is a member (not a guest) of the live workspace.
func accessActor(ctx context.Context, database *db.Database, workspaceID, userID id.ID) (bool, error) {
	actor, err := access.Actor(ctx, database.Pool(), workspaceID, userID)
	return actor != nil, err
}
