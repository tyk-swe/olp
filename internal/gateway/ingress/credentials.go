package ingress

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
)

// BearerToken is the bearer token a request's Authorization header carries.
func BearerToken(r *http.Request) string {
	token, _ := consumer.Bearer(r.Header.Get("Authorization"))
	return token
}

func PresentedKey(r *http.Request) (string, *fault.Error) {
	if fault.RequestSurface(r) == "bedrock" {
		return bedrockPresentedKey(r)
	}
	missing := fault.AuthenticationError("invalid_api_key", "Provide an API key as a bearer token in the Authorization header.")
	if header := r.Header.Get("Authorization"); header != "" {
		if token, ok := consumer.Bearer(header); ok {
			return token, nil
		}
		return "", missing
	}
	var key string
	switch fault.RequestSurface(r) {
	case "anthropic":
		key = r.Header.Get("X-Api-Key")
	case "gemini":
		if key = r.Header.Get("X-Goog-Api-Key"); key == "" {
			key = r.URL.Query().Get("key")
		}
	}
	if key == "" {
		return "", missing
	}
	return strings.TrimSpace(key), nil
}

func GeminiClientKey(r *http.Request, allowedQuery ...string) (string, *fault.Error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", fault.InvalidRequest("invalid_request", "The Gemini query is malformed.", nil)
	}
	for name, values := range query {
		if !slices.Contains(append([]string{"key"}, allowedQuery...), name) || len(values) != 1 || values[0] == "" {
			return "", fault.InvalidRequest("invalid_request", "The Gemini query has an unsupported or repeated setting.", nil)
		}
	}
	forms := 0
	token := ""
	if values := r.Header.Values("Authorization"); len(values) > 0 {
		forms++
		if len(values) != 1 {
			return "", fault.InvalidRequest("invalid_request", "Provide one Gemini API key.", nil)
		}
		token = BearerToken(r)
	}
	if values := r.Header.Values("X-Goog-Api-Key"); len(values) > 0 {
		forms++
		if len(values) != 1 || values[0] == "" {
			return "", fault.InvalidRequest("invalid_request", "Provide one Gemini API key.", nil)
		}
		token = strings.TrimSpace(values[0])
	}
	if values := query["key"]; len(values) > 0 {
		forms++
		token = strings.TrimSpace(values[0])
	}
	if forms > 1 {
		return "", fault.InvalidRequest("invalid_request", "Provide the Gemini API key in one location.", nil)
	}
	if forms == 0 || token == "" {
		return "", fault.AuthenticationError("invalid_api_key", "Provide a Gemini API key.")
	}
	return token, nil
}

// bedrockPresentedKey returns the gateway API key of a Bedrock request. AWS
// SDKs sign Authorization with SigV4, which OLP never verifies, so the key
// travels in X-OLP-API-Key or, from other clients, as a bearer token.
func bedrockPresentedKey(r *http.Request) (string, *fault.Error) {
	token := strings.TrimSpace(r.Header.Get("X-OLP-API-Key"))
	if header := r.Header.Get("Authorization"); token == "" && !strings.Contains(header, "AWS4-HMAC-SHA256") {
		token, _ = consumer.Bearer(header)
	}
	if token == "" {
		return "", fault.AuthenticationError("missing_authorization", "Provide the X-OLP-API-Key header or a bearer API key.")
	}
	return token, nil
}

func (g *Gate) Authenticate(r *http.Request, scope string) (keyauthority.Authority, *fault.Error) {
	token, e := PresentedKey(r)
	if e != nil {
		return keyauthority.Authority{}, e
	}
	return g.AuthenticateRequest(r, token, scope)
}

func ConsumerFailure(failure *consumer.Failure) *fault.Error {
	if failure == nil {
		return nil
	}
	switch failure.Status {
	case http.StatusUnauthorized:
		return fault.AuthenticationError(failure.Code, failure.Message)
	case http.StatusForbidden:
		return fault.PermissionError(failure.Code, failure.Message)
	default:
		return fault.ServerError(failure.Status, failure.Code, failure.Message)
	}
}

func (g *Gate) AuthenticateRequest(r *http.Request, token, scope string) (keyauthority.Authority, *fault.Error) {
	authority, failure := g.AuthenticateKey(r, token, scope)
	if failure != nil {
		return keyauthority.Authority{}, failure
	}
	if authority.TaskCapability != nil && !taskCapabilityEndpoint(r) {
		return keyauthority.Authority{}, fault.PermissionError("permission_denied", "This task capability cannot use this endpoint.")
	}
	native := authority.Policy.EndUserSource != nil && *authority.Policy.EndUserSource == "native"
	if scope == "inference" || scope == "guardrails" && !native {
		return g.IdentifyEndUser(r, authority)
	}
	return authority, nil
}

func taskCapabilityEndpoint(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case "/v1/chat/completions", "/v1/responses", "/anthropic/v1/messages":
		return true
	}
	model, ok := strings.CutPrefix(r.URL.Path, "/gemini/v1beta/models/")
	if !ok || strings.Contains(model, "/") {
		return false
	}
	for _, suffix := range []string{":generateContent", ":streamGenerateContent"} {
		if name, found := strings.CutSuffix(model, suffix); found && name != "" {
			return true
		}
	}
	return false
}

func (g *Gate) CheckKeyAddress(r *http.Request, authority keyauthority.Authority) *fault.Error {
	return ConsumerFailure(consumer.CheckAddress(authority, r, g.trusted))
}

func (g *Gate) AuthenticateKey(r *http.Request, token, scope string) (keyauthority.Authority, *fault.Error) {
	authority, failure := consumer.Authenticate(g.auth, r, token, scope, g.trusted, g.now())
	if failure != nil {
		return keyauthority.Authority{}, ConsumerFailure(failure)
	}
	return authority, nil
}
