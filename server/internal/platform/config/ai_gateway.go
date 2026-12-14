package config

// Ask AI's gateway: ORBIT_AI_ANTHROPIC_BASE_URL sends the model requests to an Anthropic-compatible gateway (LiteLLM,
// for one) instead of Anthropic, ORBIT_AI_GATEWAY_HEADERS adds fixed headers to them, and
// ORBIT_AI_GATEWAY_USER_HEADER names a header that carries the SHA-256 of the member's id. A value that is not valid
// stops the server, so no request ever skips the gateway.

import (
	"net/netip"
	"net/url"
	"strings"
)

const (
	aiAnthropicBaseURLEnv  = "ORBIT_AI_ANTHROPIC_BASE_URL"
	aiGatewayHeadersEnv    = "ORBIT_AI_GATEWAY_HEADERS"
	aiGatewayUserHeaderEnv = "ORBIT_AI_GATEWAY_USER_HEADER"
	maxGatewayHeaders      = 10
	maxGatewayHeaderName   = 64
	maxGatewayHeaderValue  = 256
)

// GatewayHeader is one fixed header of the requests to the gateway. The value is a Secret: it may carry a tag or a
// token that the logs should not show.
type GatewayHeader struct {
	Name  string
	Value Secret
}

type aiGatewayEnvironment struct{ baseURL, headers, userHeader *string }

func (a aiGatewayEnvironment) apply(ai *AIConfig, development bool) error {
	set := func(value *string) string {
		if value == nil {
			return ""
		}
		return strings.TrimSpace(*value)
	}
	baseURL, headers, userHeader := set(a.baseURL), set(a.headers), set(a.userHeader)
	if baseURL == "" {
		switch {
		case headers != "":
			return invalid(aiGatewayHeadersEnv, "it needs "+aiAnthropicBaseURLEnv)
		case userHeader != "":
			return invalid(aiGatewayUserHeaderEnv, "it needs "+aiAnthropicBaseURLEnv)
		}
		return nil
	}
	gateway, ok := gatewayBaseURL(baseURL, development)
	if !ok {
		detail := "it must be an https address without user, query or fragment"
		if development {
			detail += " (or an http loopback address)"
		}
		return invalid(aiAnthropicBaseURLEnv, detail)
	}
	ai.BaseURL = gateway
	if headers != "" {
		parsed, err := parseGatewayHeaders(headers)
		if err != nil {
			return err
		}
		ai.GatewayHeaders = parsed
	}
	if userHeader != "" {
		name := strings.ToLower(userHeader)
		if !validGatewayHeaderName(name) {
			return invalid(aiGatewayUserHeaderEnv, "it must be an x- header name of letters, digits and dashes, not x-api-key")
		}
		for _, fixed := range ai.GatewayHeaders {
			if fixed.Name == name {
				return invalid(aiGatewayUserHeaderEnv, "it is also in "+aiGatewayHeadersEnv)
			}
		}
		ai.GatewayUserHeader = name
	}
	return nil
}

// gatewayBaseURL is the gateway's address without a trailing / or /v1 (Ask AI adds /v1/messages and /v1/models):
// https, or in development an http loopback address; never with user info, a query or a fragment.
func gatewayBaseURL(raw string, development bool) (string, bool) {
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.Contains(raw, "#") {
		return "", false
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !development || !loopbackHost(u.Hostname()) {
			return "", false
		}
	default:
		return "", false
	}
	text := strings.TrimRight(u.String(), "/")
	if trimmed, ok := strings.CutSuffix(text, "/v1"); ok {
		text = trimmed
	}
	return text, true
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// parseGatewayHeaders reads name=value pairs separated by commas: at most 10, names that start with x- (never
// x-api-key), values of visible ASCII and spaces, no name twice.
func parseGatewayHeaders(raw string) ([]GatewayHeader, error) {
	refuse := func(detail string) error { return invalid(aiGatewayHeadersEnv, detail) }
	var headers []GatewayHeader
	for _, pair := range splitList(raw) {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, refuse("each item must be name=value")
		}
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		if !validGatewayHeaderName(name) {
			return nil, refuse("a name must be an x- header name of letters, digits and dashes, not x-api-key")
		}
		if value == "" || len(value) > maxGatewayHeaderValue || !visibleASCII(value) {
			return nil, refuse("the value of " + name + " must be 1 to 256 visible ASCII characters")
		}
		for _, seen := range headers {
			if seen.Name == name {
				return nil, refuse(name + " is set twice")
			}
		}
		headers = append(headers, GatewayHeader{Name: name, Value: Secret(value)})
	}
	if len(headers) > maxGatewayHeaders {
		return nil, refuse("at most 10 headers")
	}
	return headers, nil
}

// validGatewayHeaderName: x- and then lower-case letters, digits and dashes, at most 64 characters, and not a header
// Ask AI sets itself.
func validGatewayHeaderName(name string) bool {
	if len(name) <= 2 || len(name) > maxGatewayHeaderName || !strings.HasPrefix(name, "x-") || name == "x-api-key" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func visibleASCII(value string) bool {
	for _, c := range value {
		if c < ' ' || c > '~' {
			return false
		}
	}
	return true
}
