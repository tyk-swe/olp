package plans

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestPlanEnrollment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		adapter Adapter
		prefix  string
	}{
		{OpenCodeGo(), ""},
		{OpenDesignGo(), "sk-amr-"},
		{ZAI(), ""},
		{MiniMax(), "sk-cp-"},
		{Kimi(), ""},
		{QwenTokenPlan(), "sk-sp-"},
	} {
		a := tc.adapter
		manifest := a.Manifest()
		if len(manifest.Profiles) == 0 {
			t.Fatal(manifest.Name)
		}
		if _, err := a.StartGrant(t.Context(), abi.GrantStart{Profile: "unknown"}); err == nil {
			t.Error("unknown profile")
		}
		if _, err := a.Sign(t.Context(), abi.SignRequest{}); err == nil {
			t.Error("ordinary inference enabled")
		}
		for _, p := range manifest.Profiles {
			auth, err := a.StartGrant(t.Context(), abi.GrantStart{Profile: p.ID})
			if err != nil {
				t.Fatal(err)
			}
			for _, raw := range []string{auth.URL, p.Hosting.Address} {
				u, err := url.Parse(raw)
				if err != nil || u.Scheme != "https" || !slices.Contains(manifest.Origins, "https://"+u.Host) {
					t.Errorf("%s undeclared origin %q", p.ID, raw)
				}
			}
			if p.Grant == nil || p.Grant.Input != abi.GrantInputSecret || p.Hosting.Headers["Authorization"] != "Bearer {credential}" {
				t.Fatal(p.ID)
			}
			key := tc.prefix + "example-key-12345678"
			exchange := func(profile, session, input string) (abi.Grant, error) {
				return a.ExchangeGrant(t.Context(), abi.GrantExchange{Profile: profile, Session: session, Input: input})
			}
			grant, err := exchange(p.ID, auth.Session, " "+key+"\n")
			if err != nil || grant.AccessToken != key || grant.Principal != Principal(p.ID, key) ||
				strings.Contains(grant.Principal, key) || grant.Principal == Principal("other", key) ||
				grant.Principal == Principal(p.ID, key+"x") {
				t.Fatal(p.ID, err)
			}
			for _, bad := range []struct{ profile, session, input, code string }{
				{"other", auth.Session, key, abi.CodeStateMismatch},
				{p.ID, "{", key, abi.CodeStateMismatch},
				{p.ID, auth.Session, "olp_" + key, abi.CodeInvalidRequest},
				{p.ID, auth.Session, key + " space", abi.CodeInvalidRequest},
			} {
				_, err := exchange(bad.profile, bad.session, bad.input)
				if e, ok := errors.AsType[*abi.Error](err); !ok || e.Code != bad.code || strings.Contains(e.Message, key) {
					t.Error(p.ID, err)
				}
			}
			if tc.prefix != "" {
				if _, err := exchange(p.ID, auth.Session, "ordinary-key-12345678"); err == nil {
					t.Error("accepted ordinary key")
				}
			}
		}
	}
}

func TestKeyBoundaries(t *testing.T) {
	t.Parallel()
	for _, n := range []int{15, 16, 512, 513} {
		if ValidKey(strings.Repeat("a", n)) != (n == 16 || n == 512) {
			t.Error(n)
		}
	}
	for _, raw := range []string{"https://example.test", "example-key-12345678\x00", "example-key-12345678é"} {
		if ValidKey(raw) {
			t.Error(raw)
		}
	}
}
