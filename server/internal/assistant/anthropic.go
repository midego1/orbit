package assistant

// The Anthropic Messages API over raw HTTP: one streamed turn (stream: true), with text deltas, tool_use blocks
// built from input_json_delta, thinking blocks kept with their signature so they can be sent back unchanged, the
// stop reason and the token usage. Also the model list, which the settings page's Test button uses because it checks
// a key without spending tokens.
//
// The API key is only ever put in the x-api-key header. It is never logged, and no error built here contains it.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coollabsio/orbit/server/internal/platform/config"
	"github.com/coollabsio/orbit/server/internal/platform/id"
	"github.com/coollabsio/orbit/server/internal/platform/jsonx"
)

// DefaultBaseURL is the Anthropic API.
const DefaultBaseURL = "https://api.anthropic.com"

const (
	anthropicVersion = "2026-10-21"
	// fallbackBeta: server-side refusal fallbacks (fallbacks: "default"). When the safety system declines a request
	// on Claude Opus 5.5 or Sonnet 5.5, the API retries it on a fallback model in the same call. Claude Haiku 5.5
	// has none.
	fallbackBeta = "server-side-fallback-2026-07-01"
	// idleTimeout is how long the stream may stay silent before the turn fails (the API sends pings meanwhile).
	idleTimeout       = 90 * time.Second
	providerAnthropic = "anthropic"
	maxStreamLine     = 4 << 20
)

var retryDelays = []time.Duration{time.Second, 4 * time.Second}

// maxReportedTokens bounds a token count the provider reports (far above any real request).
const maxReportedTokens = 1e12

// NewHTTPClient is the client of the model requests: no redirects, because the key goes in a header that a redirect
// would carry to another host.
func NewHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Anthropic is the Anthropic provider with one API key.
type Anthropic struct {
	client  *http.Client
	baseURL string
	apiKey  string
	// gateway: the requests go to an Anthropic-compatible gateway (WithGateway), with these headers.
	gateway        bool
	gatewayHeaders [][2]string
	// sleep waits between retries; tests shorten it.
	sleep func(ctx context.Context, d time.Duration) bool
}

// Gateway is an Anthropic-compatible gateway (LiteLLM, for one) in front of Anthropic: ORBIT_AI_ANTHROPIC_BASE_URL with
// ORBIT_AI_GATEWAY_HEADERS and ORBIT_AI_GATEWAY_USER_HEADER. The API key is then the gateway's key.
type Gateway struct {
	// Headers go with every request.
	Headers []config.GatewayHeader
	// UserHeader carries UserHash of the member a request is for; "" for none.
	UserHeader string
	// UserKey keys UserHash (GatewayUserKey of the app key); without it no user header is sent.
	UserKey []byte
}

// GatewayUserKey is the key of the member hashes: HKDF-SHA256 of the app key, label "orbit ask-ai gateway user v1".
// Without the app key a hash of an id could be undone by hashing every id of the database.
func GatewayUserKey(appKey *[32]byte) []byte {
	if appKey == nil {
		return nil
	}
	key, err := hkdf.Key(sha256.New, appKey[:], nil, "orbit ask-ai gateway user v1", 32)
	if err != nil {
		return nil
	}
	return key
}

// UserHash is the HMAC-SHA256 of a member's id under key, as 64 lower-case hex digits: the same member always gets the
// same value on this server, so the gateway can count usage per member, but the value does not give the id away.
func UserHash(key []byte, userID id.ID) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(userID.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

// WithGateway sends the requests through a gateway: with its headers (the user header for userID, when set), and
// without Anthropic's server-side refusal fallbacks, whose "fallbacks" body field a gateway such as LiteLLM reads as
// its own setting.
func (a *Anthropic) WithGateway(gateway *Gateway, userID id.ID) *Anthropic {
	if gateway == nil {
		return a
	}
	a.gateway = true
	a.gatewayHeaders = nil
	for _, header := range gateway.Headers {
		a.gatewayHeaders = append(a.gatewayHeaders, [2]string{header.Name, header.Value.Expose()})
	}
	if gateway.UserHeader != "" && len(gateway.UserKey) > 0 && !userID.IsZero() {
		a.gatewayHeaders = append(a.gatewayHeaders, [2]string{gateway.UserHeader, UserHash(gateway.UserKey, userID)})
	}
	return a
}

// setHeaders sets the gateway's headers first, so Ask AI's own headers win (the config refuses those names anyway).
func (a *Anthropic) setHeaders(request *http.Request) {
	for _, header := range a.gatewayHeaders {
		request.Header.Set(header[0], header[1])
	}
	request.Header.Set("x-api-key", a.apiKey)
	request.Header.Set("anthropic-version", anthropicVersion)
}

func NewAnthropic(client *http.Client, baseURL, apiKey string) *Anthropic {
	return &Anthropic{client: client, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, sleep: sleepCtx}
}

// String never shows the key or the gateway's header values.
func (a *Anthropic) String() string {
	return fmt.Sprintf("Anthropic{%s, key: [REDACTED], gateway: %t}", a.baseURL, a.gateway)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Models lists the models the key may use (GET /v1/models): a free request, so it doubles as the key test.
func (a *Anthropic) Models(ctx context.Context) ([]string, *ProviderError) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v1/models?limit=100", nil)
	if err != nil {
		return nil, providerError(ErrNetwork, "connection failed")
	}
	a.setHeaders(request)
	response, err := a.client.Do(request)
	if err != nil {
		return nil, providerError(ErrNetwork, networkDetail(err))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, providerError(ErrNetwork, networkDetail(err))
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, statusError(response.StatusCode, body)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, providerError(ErrProtocol, "the model list is not JSON")
	}
	models := []string{}
	for _, model := range list.Data {
		if model.ID != "" {
			models = append(models, model.ID)
		}
	}
	return models, nil
}

func (a *Anthropic) send(ctx context.Context, body map[string]any, fallbacks bool) (*http.Response, *ProviderError) {
	if fallbacks {
		copied := make(map[string]any, len(body)+1)
		for key, value := range body {
			copied[key] = value
		}
		copied["fallbacks"] = "default"
		body = copied
	}
	encoded, err := jsonx.Marshal(body)
	if err != nil {
		return nil, providerError(ErrProtocol, "the request could not be encoded")
	}
	for attempt := 0; ; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/v1/messages", bytes.NewReader(encoded))
		if err != nil {
			return nil, providerError(ErrNetwork, "connection failed")
		}
		a.setHeaders(request)
		request.Header.Set("content-type", "application/json")
		if fallbacks {
			request.Header.Set("anthropic-beta", fallbackBeta)
		}
		response, err := a.client.Do(request)
		var delay time.Duration
		switch {
		case ctx.Err() != nil:
			if response != nil {
				response.Body.Close()
			}
			return nil, providerError(ErrCancelled, "")
		case err != nil:
			// Not retried: the request may have reached the provider (and be billed) before the connection broke, and
			// a retry would be billed again but counted once. ErrNetwork counts as possibly billed.
			return nil, providerError(ErrNetwork, networkDetail(err))
		case response.StatusCode >= 200 && response.StatusCode <= 299:
			return response, nil
		default:
			text, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
			response.Body.Close()
			failure := statusError(response.StatusCode, text)
			if !retryable(response.StatusCode) || attempt >= len(retryDelays) {
				return nil, failure
			}
			delay = retryDelays[attempt]
			if seconds, err := strconv.ParseUint(response.Header.Get("retry-after"), 10, 64); err == nil {
				delay = time.Duration(min(seconds, 15)) * time.Second
			}
		}
		if !a.sleep(ctx, delay) {
			return nil, providerError(ErrCancelled, "")
		}
	}
}

// Turn streams one model turn.
func (a *Anthropic) Turn(ctx context.Context, request *ModelRequest, deltas func(Delta)) (*ModelTurn, *ProviderError) {
	body := requestBody(request)
	// a gateway gets no fallbacks: it would read the field as its own setting
	fallbacks := !a.gateway && supportsFallbacks(request.Model)
	response, failure := a.send(ctx, body, fallbacks)
	// An account without the fallback beta: the same request without it.
	if failure != nil && fallbacks && failure.Kind == ErrBadRequest &&
		strings.Contains(strings.ToLower(failure.Detail), "fallback") {
		response, failure = a.send(ctx, body, false)
	}
	if failure != nil {
		return nil, failure
	}
	defer response.Body.Close()
	return readStream(ctx, response.Body, deltas, request.Model)
}

func supportsFallbacks(model string) bool {
	return strings.HasPrefix(model, "claude-opus-5-5") || strings.HasPrefix(model, "claude-sonnet-5-5")
}

func retryable(status int) bool { return status == 429 || status >= 500 }

func networkDetail(err error) string {
	var netErr net.Error
	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timed out"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return "could not connect"
	}
	return "connection failed"
}

// errorMessage is the API's error message, shortened. It never contains the key.
func errorMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	return truncateChars(parsed.Error.Message, 300)
}

func statusError(status int, body []byte) *ProviderError {
	message := errorMessage(body)
	switch status {
	case 401:
		return providerError(ErrInvalidKey, "")
	case 403:
		return providerError(ErrForbidden, message)
	case 429:
		return providerError(ErrRateLimited, "")
	case 400, 404, 413, 422:
		if message == "" {
			message = fmt.Sprintf("HTTP %d", status)
		}
		return providerError(ErrBadRequest, message)
	default:
		return providerError(ErrUnavailable, fmt.Sprintf("HTTP %d", status))
	}
}

// requestBody is the request. The system prompt carries a cache breakpoint (it covers the tools too), and so does
// the last block of the conversation, so each step reads the earlier ones from cache.
func requestBody(request *ModelRequest) map[string]any {
	messages := []map[string]any{}
	for _, message := range request.Messages {
		if wire := wireMessage(message); wire != nil {
			messages = append(messages, wire)
		}
	}
	if len(messages) > 0 {
		content := messages[len(messages)-1]["content"].([]map[string]any)
		last := content[len(content)-1]
		if kind, _ := last["type"].(string); kind == "text" || kind == "tool_result" {
			last["cache_control"] = map[string]any{"type": "ephemeral"}
		}
	}
	tools := []map[string]any{}
	for _, tool := range request.Tools {
		tools = append(tools, map[string]any{
			"name":         tool.Name,
			"description":  tool.Description,
			"input_schema": tool.InputSchema,
			// Arguments stream as they are written; the run loop validates them.
			"eager_input_streaming": true,
		})
	}
	return map[string]any{
		"model":      request.Model,
		"max_tokens": request.MaxTokens,
		"stream":     true,
		"system": []map[string]any{{"type": "text", "text": request.System,
			"cache_control": map[string]any{"type": "ephemeral"}}},
		"messages": messages,
		"tools":    tools,
		// Adaptive thinking is on by default on the offered models; medium suits multistep tool use.
		"output_config": map[string]any{"effort": "medium"},
	}
}

func wireMessage(message Message) map[string]any {
	content := []map[string]any{}
	for _, block := range message.Content {
		if wire := wireBlock(block); wire != nil {
			content = append(content, wire)
		}
	}
	if len(content) == 0 {
		return nil
	}
	return map[string]any{"role": string(message.Role), "content": content}
}

func wireBlock(block Block) map[string]any {
	switch block.Type {
	case BlockText:
		if block.Text == "" {
			return nil
		}
		return map[string]any{"type": "text", "text": block.Text}
	case BlockToolUse:
		input := block.Input
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		return map[string]any{"type": "tool_use", "id": block.ID, "name": block.Name, "input": input}
	case BlockToolResult:
		return map[string]any{"type": "tool_result", "tool_use_id": block.ToolUseID, "content": block.Content,
			"is_error": block.IsError}
	case BlockOpaque:
		if block.Provider != providerAnthropic {
			return nil
		}
		// numbers stay as written (a float64 would come back as 1.0)
		decoded, err := decodeAny(block.Value)
		value, ok := decoded.(map[string]any)
		if err != nil || !ok {
			return nil
		}
		return value
	}
	return nil
}

// builder collects one content block while it streams.
type builder struct {
	index int64
	kind  string // text, tool_use, thinking, raw
	text  strings.Builder
	id    string
	name  string
	start map[string]any
	sig   strings.Builder
}

func startBuilder(index int64, block map[string]any) *builder {
	b := &builder{index: index}
	kind, _ := block["type"].(string)
	switch kind {
	case "text":
		b.kind = "text"
		text, _ := block["text"].(string)
		b.text.WriteString(text)
	case "tool_use":
		b.kind = "tool_use"
		b.id, _ = block["id"].(string)
		b.name, _ = block["name"].(string)
	case "thinking":
		b.kind = "thinking"
		b.start = block
		thinking, _ := block["thinking"].(string)
		signature, _ := block["signature"].(string)
		b.text.WriteString(thinking)
		b.sig.WriteString(signature)
	default:
		// a block passed back as it arrived: redacted_thinking, fallback, or a type added later
		b.kind = "raw"
		b.start = block
	}
	return b
}

func (b *builder) finish() Block {
	switch b.kind {
	case "text":
		return textBlock(b.text.String())
	case "tool_use":
		raw := b.text.String()
		block := Block{Type: BlockToolUse, ID: b.id, Name: b.name}
		if strings.TrimSpace(raw) == "" {
			block.Input = json.RawMessage("{}")
			return block
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &object); err == nil && object != nil {
			block.Input = json.RawMessage(raw)
		} else {
			block.Raw = truncateChars(raw, 2000)
		}
		return block
	case "thinking":
		b.start["thinking"] = b.text.String()
		b.start["signature"] = b.sig.String()
		value, _ := json.Marshal(b.start)
		return Block{Type: BlockOpaque, Provider: providerAnthropic, Value: value}
	default:
		value, _ := json.Marshal(b.start)
		return Block{Type: BlockOpaque, Provider: providerAnthropic, Value: value}
	}
}

// streamState parses the event stream into a turn.
type streamState struct {
	blocks          []*builder
	stop            string
	refusalCategory string
	usage           Usage
	model           string
	finished        bool
	// started: message_start arrived, so the provider is working on (and billing) this request
	started bool
}

type streamEvent struct {
	Type    string `json:"type"`
	Index   int64  `json:"index"`
	Message struct {
		Model string         `json:"model"`
		Usage map[string]any `json:"usage"`
	} `json:"message"`
	ContentBlock map[string]any `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
		StopDetails struct {
			Category string `json:"category"`
		} `json:"stop_details"`
	} `json:"delta"`
	Usage map[string]any `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// handle reads one SSE data payload and returns the text to show, if any.
func (s *streamState) handle(data string) (string, *ProviderError) {
	var event streamEvent
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		return "", providerError(ErrProtocol, "an event is not JSON")
	}
	switch event.Type {
	case "message_start":
		s.started = true
		if event.Message.Model != "" {
			s.model = event.Message.Model
		}
		s.addUsage(event.Message.Usage)
	case "content_block_start":
		b := startBuilder(event.Index, event.ContentBlock)
		s.blocks = append(s.blocks, b)
		if b.kind == "text" && b.text.Len() > 0 {
			return b.text.String(), nil
		}
	case "content_block_delta":
		var b *builder
		for i := len(s.blocks) - 1; i >= 0; i-- {
			if s.blocks[i].index == event.Index {
				b = s.blocks[i]
				break
			}
		}
		if b == nil {
			return "", providerError(ErrProtocol, "a delta for an unknown block")
		}
		switch {
		case b.kind == "text" && event.Delta.Type == "text_delta":
			b.text.WriteString(event.Delta.Text)
			return event.Delta.Text, nil
		case b.kind == "tool_use" && event.Delta.Type == "input_json_delta":
			b.text.WriteString(event.Delta.PartialJSON)
		case b.kind == "thinking" && event.Delta.Type == "thinking_delta":
			b.text.WriteString(event.Delta.Thinking)
		case b.kind == "thinking" && event.Delta.Type == "signature_delta":
			b.sig.WriteString(event.Delta.Signature)
		}
		// citations and anything newer: not used here
	case "message_delta":
		if reason := event.Delta.StopReason; reason != "" {
			s.stop = reason
			if reason == StopRefusal {
				s.refusalCategory = event.Delta.StopDetails.Category
			}
		}
		s.addUsage(event.Usage)
	case "message_stop":
		s.finished = true
	case "error":
		message := truncateChars(event.Error.Message, 300)
		var failure *ProviderError
		switch event.Error.Type {
		case "overloaded_error", "api_error":
			failure = providerError(ErrUnavailable, message)
		case "rate_limit_error":
			failure = providerError(ErrRateLimited, "")
		case "authentication_error":
			failure = providerError(ErrInvalidKey, "")
		case "invalid_request_error":
			failure = providerError(ErrBadRequest, message)
		default:
			failure = providerError(ErrProtocol, message)
		}
		// an error in the middle of a stream: the output so far may be billed
		failure.Streamed = s.started
		return "", failure
	}
	// ping, and event types added later
	return "", nil
}

func (s *streamState) addUsage(usage map[string]any) {
	read := func(key string, into *int64) {
		// bounded: a float past int64 converts to an undefined value
		if value, ok := usage[key].(float64); ok && value >= 0 && value <= maxReportedTokens {
			*into = int64(value)
		}
	}
	read("input_tokens", &s.usage.InputTokens)
	read("output_tokens", &s.usage.OutputTokens)
	read("cache_read_input_tokens", &s.usage.CacheReadTokens)
	read("cache_creation_input_tokens", &s.usage.CacheWriteTokens)
}

func (s *streamState) finish(requestedModel string) (*ModelTurn, *ProviderError) {
	if !s.finished {
		return nil, providerError(ErrProtocol, "the answer ended early")
	}
	blocks := append([]*builder(nil), s.blocks...)
	sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].index < blocks[j].index })
	content := []Block{}
	for _, b := range blocks {
		block := b.finish()
		if block.Type == BlockText && block.Text == "" {
			continue
		}
		content = append(content, block)
	}
	// After a fallback mid-answer, the declined model's thinking and tool calls before the last fallback block are
	// dropped (never run, never sent back); its text stays.
	boundary := -1
	for i, block := range content {
		if isFallback(block) {
			boundary = i
		}
	}
	if boundary >= 0 {
		kept := make([]Block, 0, len(content))
		for i, block := range content {
			if i >= boundary || block.Type == BlockText {
				kept = append(kept, block)
			}
		}
		content = kept
	}
	stop := s.stop
	if stop == "" {
		stop = "missing"
	}
	model := s.model
	if model == "" {
		model = requestedModel
	}
	return &ModelTurn{Content: content, Stop: stop, RefusalCategory: s.refusalCategory, Usage: s.usage, Model: model}, nil
}

func isFallback(block Block) bool {
	if block.Type != BlockOpaque {
		return false
	}
	var head struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(block.Value, &head) == nil && head.Type == "fallback"
}

// readStream reads the server-sent events of a turn. An event is the data lines up to a blank line.
func readStream(ctx context.Context, body io.Reader, deltas func(Delta), requestedModel string) (*ModelTurn, *ProviderError) {
	type line struct {
		text string
		err  error
	}
	lines := make(chan line)
	done := make(chan struct{})
	defer close(done)
	go func() {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64<<10), maxStreamLine)
		for scanner.Scan() {
			select {
			case lines <- line{text: scanner.Text()}:
			case <-done:
				return
			}
		}
		err := scanner.Err()
		if err == nil {
			err = io.EOF
		}
		select {
		case lines <- line{err: err}:
		case <-done:
		}
	}()
	state := &streamState{}
	var data []string
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	dispatch := func() (*ModelTurn, *ProviderError, bool) {
		if len(data) == 0 {
			return nil, nil, false
		}
		payload := strings.Join(data, "\n")
		data = data[:0]
		before := state.usage
		text, failure := state.handle(payload)
		if failure != nil {
			return nil, failure, true
		}
		if state.usage != before {
			usage := state.usage
			deltas(Delta{Usage: &usage})
		}
		if text != "" {
			deltas(Delta{Text: text})
		}
		if state.finished {
			turn, failure := state.finish(requestedModel)
			return turn, failure, true
		}
		return nil, nil, false
	}
	for {
		select {
		case <-ctx.Done():
			return nil, providerError(ErrCancelled, "")
		case <-idle.C:
			return nil, providerError(ErrNetwork, "timed out")
		case next := <-lines:
			if next.err != nil {
				if ctx.Err() != nil {
					return nil, providerError(ErrCancelled, "")
				}
				if turn, failure, end := dispatch(); end {
					return turn, failure
				}
				if errors.Is(next.err, io.EOF) {
					return state.finish(requestedModel)
				}
				return nil, providerError(ErrNetwork, networkDetail(next.err))
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(idleTimeout)
			text := strings.TrimSuffix(next.text, "\r")
			if text == "" {
				if turn, failure, end := dispatch(); end {
					return turn, failure
				}
				continue
			}
			if rest, ok := strings.CutPrefix(text, "data:"); ok {
				data = append(data, strings.TrimPrefix(rest, " "))
			}
		}
	}
}

// truncateChars keeps the first n characters of s (whole UTF-8 characters).
func truncateChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
