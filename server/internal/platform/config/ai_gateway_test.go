package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestAskAIGatewayIsReadAndChecked(t *testing.T) {
	config, err := FromEnvironment(production(map[string]string{
		"ORBIT_AI_ANTHROPIC_BASE_URL":  " https://ai.example.com/v1/ ",
		"ORBIT_AI_GATEWAY_HEADERS":     "x-magic-feature=ai-agent-chat, X-Team=Sales Team",
		"ORBIT_AI_GATEWAY_USER_HEADER": "X-Magic-User",
	}))
	if err != nil {
		t.Fatal(err)
	}
	ai := config.AI
	if ai.BaseURL != "https://ai.example.com" || ai.GatewayUserHeader != "x-magic-user" || len(ai.GatewayHeaders) != 2 ||
		ai.GatewayHeaders[0].Name != "x-magic-feature" || ai.GatewayHeaders[0].Value.Expose() != "ai-agent-chat" ||
		ai.GatewayHeaders[1].Name != "x-team" || ai.GatewayHeaders[1].Value.Expose() != "Sales Team" {
		t.Fatalf("%+v", ai)
	}
	if printed := fmt.Sprintf("%v %+v", ai, ai.GatewayHeaders); strings.Contains(printed, "ai-agent-chat") {
		t.Fatalf("a header value is printed: %s", printed)
	}
	for raw, want := range map[string]string{
		"https://ai.example.com":            "https://ai.example.com",
		"https://ai.example.com/":           "https://ai.example.com",
		"https://ai.example.com/anthropic":  "https://ai.example.com/anthropic",
		"https://ai.example.com/litellm/v1": "https://ai.example.com/litellm",
		"https://ai.example.com:4000":       "https://ai.example.com:4000",
	} {
		config, err := FromEnvironment(production(map[string]string{"ORBIT_AI_ANTHROPIC_BASE_URL": raw}))
		if err != nil || config.AI.BaseURL != want {
			t.Errorf("%s: %q, %v", raw, config.AI.BaseURL, err)
		}
	}
	// without the variables: Anthropic itself
	config, err = FromEnvironment(production(nil))
	if err != nil || config.AI.BaseURL != "" || config.AI.GatewayHeaders != nil || config.AI.GatewayUserHeader != "" {
		t.Fatal(err, config.AI)
	}
}

func TestAskAIGatewayRefusesValuesThatAreNotValid(t *testing.T) {
	many := []string{}
	for i := range 11 {
		many = append(many, fmt.Sprintf("x-h%d=v", i))
	}
	for _, c := range []struct{ base, headers, user, key string }{
		{"http://ai.example.com", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"http://127.0.0.1:4000", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://user:pw@ai.example.com", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://ai.example.com/?key=1", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://ai.example.com/?", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://ai.example.com#x", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://ai.example.com/#", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"not a url", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"ftp://ai.example.com", "", "", "ORBIT_AI_ANTHROPIC_BASE_URL"},
		{"https://ai.example.com", "x-api-key=secret", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "authorization=Bearer x", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-feature", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-feature=", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-=1", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a_b=1", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a=1,X-A=2", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a=café", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a=line\nbreak", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a=" + strings.Repeat("v", 257), "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", strings.Join(many, ","), "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"https://ai.example.com", "x-a=1", "x-a", "ORBIT_AI_GATEWAY_USER_HEADER"},
		{"https://ai.example.com", "", "x-api-key", "ORBIT_AI_GATEWAY_USER_HEADER"},
		{"https://ai.example.com", "", "user", "ORBIT_AI_GATEWAY_USER_HEADER"},
		{"", "x-a=1", "", "ORBIT_AI_GATEWAY_HEADERS"},
		{"", "", "x-magic-user", "ORBIT_AI_GATEWAY_USER_HEADER"},
	} {
		env := map[string]string{}
		for key, value := range map[string]string{"ORBIT_AI_ANTHROPIC_BASE_URL": c.base,
			"ORBIT_AI_GATEWAY_HEADERS": c.headers, "ORBIT_AI_GATEWAY_USER_HEADER": c.user} {
			if value != "" {
				env[key] = value
			}
		}
		if key := invalidKey(t, production(env)); key != c.key {
			t.Errorf("%q %q %q: %s", c.base, c.headers, c.user, key)
		}
	}
}

func TestAskAIGatewayOnLoopbackHTTPInDevelopmentOnly(t *testing.T) {
	env := map[string]string{"ORBIT_ENV": "development", "ORBIT_APP_KEY": testAppKey,
		"ORBIT_AI_ANTHROPIC_BASE_URL": "http://127.0.0.1:4000/v1"}
	config, err := FromEnvironment(env)
	if err != nil || config.AI.BaseURL != "http://127.0.0.1:4000" {
		t.Fatal(err, config.AI.BaseURL)
	}
	env["ORBIT_AI_ANTHROPIC_BASE_URL"] = "http://ai.example.com"
	if key := invalidKey(t, env); key != "ORBIT_AI_ANTHROPIC_BASE_URL" {
		t.Fatal(key)
	}
}
