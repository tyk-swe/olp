//go:build !wasip1

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestManifestRequiresDeclaredCapabilities(t *testing.T) {
	tests := []struct {
		name   string
		plugin Plugin
	}{
		{
			name:   "guardrail without Guardrail interface",
			plugin: manifestOnly{manifest: Manifest{Name: "g", Version: "1.0.0", Capabilities: Capabilities{Guardrail: true}}},
		},
		{
			name:   "route_predicate without RoutePredicate interface",
			plugin: manifestOnly{manifest: Manifest{Name: "r", Version: "1.0.0", Capabilities: Capabilities{RoutePredicate: true}}},
		},
		{
			name:   "signing profile without Signer interface",
			plugin: manifestOnly{manifest: Manifest{Name: "s", Version: "1.0.0", Profiles: []Profile{{ID: "p", Signing: true}}}},
		},
		{
			name:   "grant profile without GrantEnroller interface",
			plugin: manifestOnly{manifest: Manifest{Name: "gr", Version: "1.0.0", Profiles: []Profile{{ID: "p", Grant: &GrantAuthentication{}}}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := callPlugin(t, tc.plugin, abi.Request{Method: abi.MethodManifest})
			if resp.Error == nil || resp.Error.Code != CodeInternal {
				t.Fatalf("got %+v, want internal error", resp)
			}
		})
	}
}

func callPlugin(t *testing.T, p Plugin, req abi.Request) abi.Response {
	t.Helper()
	previous := registered
	registered = p
	defer func() { registered = previous }()
	return handle(t.Context(), req)
}

type manifestOnly struct{ manifest Manifest }

func (m manifestOnly) Manifest() Manifest { return m.manifest }

type dispatchPlugin struct{}

func (dispatchPlugin) Manifest() Manifest {
	return Manifest{Name: "dispatch", Capabilities: Capabilities{Guardrail: true, RoutePredicate: true}}
}

func (dispatchPlugin) StartGrant(_ context.Context, p GrantStart) (GrantAuthorization, error) {
	return GrantAuthorization{Session: p.Profile}, nil
}

func (dispatchPlugin) ExchangeGrant(_ context.Context, p GrantExchange) (Grant, error) {
	return Grant{AccessToken: p.Input, Principal: p.Session}, nil
}

func (dispatchPlugin) PollGrant(_ context.Context, p GrantPoll) (Grant, error) {
	return Grant{}, fmt.Errorf("poll: %w", &Error{Code: CodeAuthorizationPending, Message: p.Session})
}

func (dispatchPlugin) RefreshGrant(context.Context, GrantRefresh) (Grant, error) {
	return Grant{}, errors.New("refresh failed")
}

func (dispatchPlugin) MatchRoute(_ context.Context, p RouteFeatures) (RouteVerdict, error) {
	return RouteVerdict{Match: p.Streaming}, nil
}

func (dispatchPlugin) EvaluateGuardrail(_ context.Context, p GuardrailRequest) (GuardrailVerdict, error) {
	if p.Phase == "panic" {
		panic("sensitive")
	}
	return GuardrailVerdict{Action: p.Phase}, nil
}

func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		plugin                       Plugin
		method, params, result, code string
	}{
		{nil, "manifest", "", "", CodeInternal},
		{manifestOnly{}, "grant_start", "{}", "", CodeUnknownMethod},
		{dispatchPlugin{}, "unknown", "{}", "", CodeUnknownMethod},
		{dispatchPlugin{}, "manifest", "", `"name":"dispatch"`, ""},
		{dispatchPlugin{}, "grant_start", `{"profile":"one"}`, `"session":"one"`, ""},
		{dispatchPlugin{}, "grant_exchange", `{"input":"key","session":"user"}`, `"access_token":"key"`, ""},
		{dispatchPlugin{}, "grant_poll", `{"session":"wait"}`, "", CodeAuthorizationPending},
		{dispatchPlugin{}, "grant_refresh", "{}", "", CodeInternal},
		{dispatchPlugin{}, "route_predicate", `{"streaming":true}`, `"match":true`, ""},
		{dispatchPlugin{}, "route_predicate", `{"streaming":"yes"}`, "", CodeInvalidRequest},
		{dispatchPlugin{}, "guardrail", `{"phase":"pass"}`, `"action":"pass"`, ""},
		{dispatchPlugin{}, "guardrail", `{"phase":"panic"}`, "", CodeInternal},
	} {
		resp := callPlugin(t, tc.plugin, abi.Request{Method: tc.method, Params: json.RawMessage(tc.params)})
		if tc.code == "" {
			if resp.Error != nil || !strings.Contains(string(resp.Result), tc.result) {
				t.Error(tc.method, string(resp.Result), resp.Error)
			}
			continue
		}
		if resp.Error == nil || resp.Error.Code != tc.code || len(resp.Result) != 0 || strings.Contains(resp.Error.Message, "sensitive") {
			t.Error(tc.method, resp)
		}
	}
}

func TestNativeFetchReportsUnavailable(t *testing.T) {
	t.Parallel()
	response, err := Fetch(t.Context(), HTTPRequest{Method: "GET", URL: "https://example.test"})
	if failure, ok := errors.AsType[*Error](err); !ok || failure.Code != "unavailable" || response.Status != 0 {
		t.Error(response, err)
	}
}
