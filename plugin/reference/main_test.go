package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/plugin"
)

func TestReferenceSignature(t *testing.T) {
	t.Parallel()
	req := plugin.SignRequest{Credential: "key", Method: "POST", URL: "https://example.test/a%2Fb?q=1#ignore", Body: []byte{0, 255}}
	got, err := (reference{}).Sign(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	stamp := got.Headers["X-Reference-Timestamp"]
	if _, err := strconv.ParseInt(stamp, 10, 64); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("key"))
	mac.Write([]byte(stamp + "\nPOST\n/a%2Fb?q=1\n\x00\xff"))
	if got.Headers["X-Reference-Signature"] != hex.EncodeToString(mac.Sum(nil)) {
		t.Error("signature does not cover request URI and binary payload")
	}
}

func TestReferenceAuthorization(t *testing.T) {
	t.Parallel()
	p := reference{}
	start, err := p.StartGrant(t.Context(), plugin.GrantStart{})
	if err != nil {
		t.Fatal(err)
	}
	var state session
	if err := json.Unmarshal([]byte(start.Session), &state); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	hash := sha256.Sum256([]byte(state.Verifier))
	if state.State == "" || state.Verifier == "" || q.Get("state") != state.State ||
		strings.Contains(start.URL, state.Verifier) || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(hash[:]) {
		t.Fatal("invalid PKCE authorization")
	}
	for _, raw := range []string{" code#" + state.State + " ", q.Get("redirect_uri") + "?code=code&state=" + state.State} {
		if code, err := authorizationCode(raw, state.State); err != nil || code != "code" {
			t.Error(code, err)
		}
	}
	for input, want := range map[string]string{"code#other": plugin.CodeStateMismatch, "#" + state.State: "invalid_input", redirect + "?error=denied": "denied"} {
		_, err := p.ExchangeGrant(t.Context(), plugin.GrantExchange{Session: start.Session, Input: input})
		if failure, ok := errors.AsType[*plugin.Error](err); !ok || failure.Code != want {
			t.Error(want, err)
		}
	}
	for _, profile := range p.Manifest().Profiles {
		if profile.ID == deviceProfile {
			_, err := p.StartGrant(t.Context(), plugin.GrantStart{Profile: profile.ID})
			if failure, ok := errors.AsType[*plugin.Error](err); !ok || failure.Code != "unavailable" {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("missing device enrollment")
}

func TestReferencePolicies(t *testing.T) {
	t.Parallel()
	p := reference{}
	for _, tc := range []struct {
		f    plugin.RouteFeatures
		want bool
	}{
		{plugin.RouteFeatures{Tools: true}, true},
		{plugin.RouteFeatures{ReasoningEffort: "high", InputTokens: 3999}, false},
		{plugin.RouteFeatures{ReasoningEffort: "high", InputTokens: 4000}, true},
		{plugin.RouteFeatures{InputTokens: 4000}, false},
	} {
		if got, err := p.MatchRoute(t.Context(), tc.f); err != nil || got.Match != tc.want {
			t.Error(tc, got, err)
		}
	}
	for text, want := range map[string]string{"allowed": "pass", "contains forbidden text": "block"} {
		got, err := p.EvaluateGuardrail(t.Context(), plugin.GuardrailRequest{Segments: []plugin.GuardrailSegment{{Text: "ok"}, {Text: text}}})
		if err != nil || got.Action != want || want == "block" && len(got.Categories) == 0 {
			t.Error(got, err)
		}
	}
}
