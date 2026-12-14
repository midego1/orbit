package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coollabsio/orbit/server/internal/platform/config"
	"github.com/coollabsio/orbit/server/internal/platform/id"
)

// A fake Messages API: each request takes the next scripted answer.

const fakeKey = "sk-ant-test-not-a-real-key"

type answer struct {
	status int
	body   string // SSE events for 200, a JSON error otherwise
}

type fakeAnthropic struct {
	mu       sync.Mutex
	answers  []answer
	bodies   []map[string]any
	raw      []string
	headers  []http.Header
	modelHit int
	// modelHeaders are the headers of the model list requests.
	modelHeaders []http.Header
}

func (f *fakeAnthropic) serve(t *testing.T) *Anthropic {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/v1/models" {
			f.modelHit++
			f.modelHeaders = append(f.modelHeaders, r.Header.Clone())
			if r.Header.Get("x-api-key") != fakeKey {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-sonnet-5-5"},{"id":"claude-haiku-5-5"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.bodies = append(f.bodies, body)
		f.raw = append(f.raw, string(raw))
		f.headers = append(f.headers, r.Header.Clone())
		if len(f.answers) == 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		next := f.answers[0]
		f.answers = f.answers[1:]
		if next.status != http.StatusOK {
			w.WriteHeader(next.status)
			_, _ = io.WriteString(w, next.body)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, next.body)
	}))
	t.Cleanup(server.Close)
	provider := NewAnthropic(server.Client(), server.URL, fakeKey)
	provider.sleep = func(context.Context, time.Duration) bool { return true }
	return provider
}

func events(events ...string) string {
	var out strings.Builder
	for _, event := range events {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(event), &head)
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", head.Type, event)
	}
	return out.String()
}

var toolTurnStream = events(
	`{"type":"message_start","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":120,"output_tokens":1,"cache_read_input_tokens":80}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me look."}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"ping"}`,
	`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Looking "}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"it up."}}`,
	`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_task","input":{}}}`,
	`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"task_id\":"}}`,
	`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"t1\",\"limit\":1}"}}`,
	`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`,
	`{"type":"message_stop"}`,
)

func textStream(text string) string {
	return events(`{"type":"message_start","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text),
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`)
}

func testRequest() *ModelRequest {
	return &ModelRequest{Model: "claude-sonnet-5-5", System: "system", MaxTokens: 1000,
		Messages: []Message{userMessage([]Block{textBlock("hi")})},
		Tools:    []ToolSpec{{Name: "get_task", Description: "Get a task.", InputSchema: json.RawMessage(`{"type":"object"}`)}}}
}

func TestAnthropicStreamsATurn(t *testing.T) {
	fake := &fakeAnthropic{answers: []answer{{200, toolTurnStream}, {200, textStream("Done.")}}}
	provider := fake.serve(t)
	shown := ""
	var lastUsage Usage
	turn, failure := provider.Turn(context.Background(), testRequest(), func(delta Delta) {
		shown += delta.Text
		if delta.Usage != nil {
			lastUsage = *delta.Usage
		}
	})
	if failure != nil {
		t.Fatal(failure)
	}
	if shown != "Looking it up." || turn.Stop != StopToolUse || turn.Model != "claude-sonnet-5-5" {
		t.Fatalf("shown %q, turn %+v", shown, turn)
	}
	want := Usage{InputTokens: 120, OutputTokens: 42, CacheReadTokens: 80}
	if turn.Usage != want || lastUsage != want {
		t.Fatalf("usage %+v, last delta %+v", turn.Usage, lastUsage)
	}
	if len(turn.Content) != 3 || turn.Content[0].Type != BlockOpaque || turn.Content[2].Type != BlockToolUse {
		t.Fatalf("content %+v", turn.Content)
	}
	if !strings.Contains(string(turn.Content[0].Value), `"signature":"sig"`) {
		t.Fatalf("thinking keeps its signature: %s", turn.Content[0].Value)
	}
	if string(turn.Content[2].Input) != `{"task_id":"t1","limit":1}` {
		t.Fatalf("tool input %s", turn.Content[2].Input)
	}

	headers := fake.headers[0]
	if headers.Get("x-api-key") != fakeKey || headers.Get("anthropic-version") != anthropicVersion ||
		headers.Get("anthropic-beta") != fallbackBeta {
		t.Fatalf("headers %v", headers)
	}
	body := fake.bodies[0]
	if body["stream"] != true || body["fallbacks"] != "default" {
		t.Fatalf("body %v", body)
	}
	system := body["system"].([]any)[0].(map[string]any)
	if system["cache_control"] == nil {
		t.Fatal("the system prompt carries a cache breakpoint")
	}
	tool := body["tools"].([]any)[0].(map[string]any)
	if tool["eager_input_streaming"] != true {
		t.Fatal("tool arguments stream eagerly")
	}

	// the next request sends the turn back as it came, and caches up to its last block
	request := testRequest()
	request.Messages = append(request.Messages, Message{Role: RoleAssistant, Content: turn.Content},
		userMessage([]Block{toolResult("toolu_1", "ok", false)}))
	if _, failure := provider.Turn(context.Background(), request, func(Delta) {}); failure != nil {
		t.Fatal(failure)
	}
	raw := fake.raw[1]
	for _, part := range []string{`"signature":"sig"`, `"input":{"task_id":"t1","limit":1}`, `"tool_use_id":"toolu_1"`} {
		if !strings.Contains(raw, part) {
			t.Fatalf("second request lacks %s: %s", part, raw)
		}
	}
	messages := fake.bodies[1]["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)["content"].([]any)
	if last[len(last)-1].(map[string]any)["cache_control"] == nil {
		t.Fatal("the last block carries a cache breakpoint")
	}
}

func TestAnthropicErrors(t *testing.T) {
	overloaded := `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	cases := []struct {
		name     string
		answers  []answer
		kind     ErrorKind
		requests int
	}{
		{"invalid key is not retried", []answer{{401, `{"error":{"message":"invalid x-api-key"}}`}}, ErrInvalidKey, 1},
		{"forbidden", []answer{{403, `{"error":{"message":"no access"}}`}}, ErrForbidden, 1},
		{"overload is retried then given up", []answer{{529, overloaded}, {529, overloaded}, {529, overloaded}},
			ErrUnavailable, 3},
		{"bad request", []answer{{400, `{"error":{"message":"messages: bad"}}`}}, ErrBadRequest, 1},
		{"stream ends early", []answer{{200, events(`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`)}},
			ErrProtocol, 1},
		{"error event", []answer{{200, events(`{"type":"message_start","message":{}}`, overloaded)}}, ErrUnavailable, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeAnthropic{answers: c.answers}
			_, failure := fake.serve(t).Turn(context.Background(), testRequest(), func(Delta) {})
			if failure == nil || failure.Kind != c.kind || len(fake.bodies) != c.requests {
				t.Fatalf("failure %v, requests %d", failure, len(fake.bodies))
			}
			if strings.Contains(failure.Error(), fakeKey) || strings.Contains(failure.Detail, fakeKey) {
				t.Fatal("an error never contains the key")
			}
			// an error event after message_start may follow billed output; an error by status is not billed
			if wantBilled := c.name == "error event" || c.name == "stream ends early"; failure.MayBeBilled() != wantBilled {
				t.Fatalf("billed %v", failure.MayBeBilled())
			}
		})
	}
}

func TestAnthropicRetriesOverloadAndDropsAnUnknownFallbackBeta(t *testing.T) {
	fake := &fakeAnthropic{answers: []answer{{529, `{"error":{"message":"Overloaded"}}`}, {200, textStream("Hi")}}}
	turn, failure := fake.serve(t).Turn(context.Background(), testRequest(), func(Delta) {})
	if failure != nil || turn.Content[0].Text != "Hi" || len(fake.bodies) != 2 {
		t.Fatalf("turn %+v, failure %v, requests %d", turn, failure, len(fake.bodies))
	}

	fake = &fakeAnthropic{answers: []answer{
		{400, `{"error":{"message":"fallbacks: Extra inputs are not permitted"}}`}, {200, textStream("Hi")}}}
	turn, failure = fake.serve(t).Turn(context.Background(), testRequest(), func(Delta) {})
	if failure != nil || turn.Content[0].Text != "Hi" {
		t.Fatalf("turn %+v, failure %v", turn, failure)
	}
	if fake.headers[1].Get("anthropic-beta") != "" || fake.bodies[1]["fallbacks"] != nil {
		t.Fatal("the retry goes without the fallback beta")
	}

	// Haiku has no fallback model
	fake = &fakeAnthropic{answers: []answer{{200, textStream("Hi")}}}
	request := testRequest()
	request.Model = "claude-haiku-5-5"
	if _, failure := fake.serve(t).Turn(context.Background(), request, func(Delta) {}); failure != nil {
		t.Fatal(failure)
	}
	if fake.headers[0].Get("anthropic-beta") != "" {
		t.Fatal("no fallback beta for Haiku")
	}
}

func TestAnthropicDropsTheDeclinedModelsCallsAfterAFallback(t *testing.T) {
	stream := events(
		`{"type":"message_start","message":{"model":"claude-sonnet-5-5","usage":{"input_tokens":5}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Partial "}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_x","name":"get_task","input":{}}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"fallback","model":"claude-opus-5-5"}}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"text","text":"answer"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`)
	fake := &fakeAnthropic{answers: []answer{{200, stream}}}
	turn, failure := fake.serve(t).Turn(context.Background(), testRequest(), func(Delta) {})
	if failure != nil {
		t.Fatal(failure)
	}
	for _, block := range turn.Content {
		if block.Type == BlockToolUse {
			t.Fatal("the declined model's tool call is dropped")
		}
	}
	if len(turn.Content) != 3 || turn.Content[0].Text != "Partial " || !isFallback(turn.Content[1]) {
		t.Fatalf("content %+v", turn.Content)
	}
}

func TestAnthropicStopsWhenCancelled(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, events(`{"type":"message_start","message":{"usage":{"input_tokens":7}}}`))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	provider := NewAnthropic(server.Client(), server.URL, fakeKey)
	seen := make(chan struct{}, 1)
	go func() {
		<-seen
		cancel()
	}()
	_, failure := provider.Turn(ctx, testRequest(), func(delta Delta) {
		if delta.Usage != nil {
			seen <- struct{}{}
		}
	})
	if failure == nil || failure.Kind != ErrCancelled {
		t.Fatalf("failure %v", failure)
	}
}

func TestAnthropicModelsChecksTheKey(t *testing.T) {
	fake := &fakeAnthropic{}
	provider := fake.serve(t)
	models, failure := provider.Models(context.Background())
	if failure != nil || strings.Join(models, ",") != "claude-sonnet-5-5,claude-haiku-5-5" {
		t.Fatalf("models %v, failure %v", models, failure)
	}
	provider.apiKey = "sk-ant-test-wrong"
	if _, failure := provider.Models(context.Background()); failure == nil || failure.Kind != ErrInvalidKey {
		t.Fatalf("failure %v", failure)
	}
	if strings.Contains(fmt.Sprint(provider), "sk-ant") {
		t.Fatal("the provider never prints its key")
	}
}

func TestAnthropicThroughAGatewaySendsItsHeadersAndNoFallbacks(t *testing.T) {
	fake := &fakeAnthropic{answers: []answer{{200, textStream("Hi")}}}
	member := id.MustParse("0198c3f0-5a1b-7c2d-8e3f-405162738495")
	provider := fake.serve(t).WithGateway(&Gateway{
		Headers:    []config.GatewayHeader{{Name: "x-magic-feature", Value: "ai-agent-chat"}},
		UserHeader: "x-magic-user",
		UserKey:    []byte("test-user-key"),
	}, member)
	request := testRequest()
	request.Model = "claude-sonnet-5-5" // a model that gets fallbacks from Anthropic itself
	if _, failure := provider.Turn(context.Background(), request, func(Delta) {}); failure != nil {
		t.Fatal(failure)
	}
	headers := fake.headers[0]
	if headers.Get("x-magic-feature") != "ai-agent-chat" || headers.Get("x-api-key") != fakeKey ||
		headers.Get("x-magic-user") != "81d032c81b0b5798b669f56d022ffc5c53fb68be17f7f717cd6db0678245661c" {
		t.Fatalf("headers %v", headers)
	}
	if _, set := fake.bodies[0]["fallbacks"]; set || headers.Get("anthropic-beta") != "" {
		t.Fatalf("fallbacks asked through a gateway: %v %v", fake.bodies[0], headers)
	}
	if _, failure := provider.Models(context.Background()); failure != nil {
		t.Fatal(failure)
	}
	if fake.modelHeaders[0].Get("x-magic-feature") != "ai-agent-chat" || fake.modelHeaders[0].Get("x-magic-user") == "" {
		t.Fatalf("model list headers %v", fake.modelHeaders[0])
	}
	if printed := fmt.Sprint(provider); strings.Contains(printed, "ai-agent-chat") || strings.Contains(printed, fakeKey) {
		t.Fatalf("printed %s", printed)
	}
	// without a member (none known), no user header; without a gateway, nothing changes
	if bare := NewAnthropic(nil, "https://ai.example.com", fakeKey).WithGateway(&Gateway{UserHeader: "x-u", UserKey: []byte("k")}, id.ID{}); len(bare.gatewayHeaders) != 0 || !bare.gateway {
		t.Fatalf("%+v", bare.gatewayHeaders)
	}
	if direct := NewAnthropic(nil, DefaultBaseURL, fakeKey).WithGateway(nil, member); direct.gateway || direct.gatewayHeaders != nil {
		t.Fatal("no gateway")
	}
}

func TestTheMemberHashIsKeyedByTheAppKey(t *testing.T) {
	appKey := &[32]byte{1, 2, 3}
	key := GatewayUserKey(appKey)
	if fmt.Sprintf("%x", key) != "7b2e9f69c31bb35288edd04c75f03f7b987199a3e9e1ce7a29efb0a7e5f5de84" {
		t.Fatalf("key %x", key)
	}
	member := id.MustParse("0198c3f0-5a1b-7c2d-8e3f-405162738495")
	other := GatewayUserKey(&[32]byte{9})
	if UserHash(key, member) == UserHash(other, member) || UserHash(key, member) != UserHash(GatewayUserKey(appKey), member) {
		t.Fatal("the hash depends on the app key, and only on it")
	}
	// without an app key: no key, so no user header
	if GatewayUserKey(nil) != nil {
		t.Fatal("a key without an app key")
	}
	provider := NewAnthropic(nil, "https://ai.example.com", fakeKey).WithGateway(&Gateway{UserHeader: "x-u"}, member)
	if len(provider.gatewayHeaders) != 0 {
		t.Fatalf("%v", provider.gatewayHeaders)
	}
}
