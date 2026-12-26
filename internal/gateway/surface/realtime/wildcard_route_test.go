package realtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type wildcardTestRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt wildcardTestRuntime) Release() *release.Release                            { return rt.installed }
func (wildcardTestRuntime) GrantGeneration(string) int64                            { return 0 }
func (wildcardTestRuntime) Eligibility(string) routing.Eligibility                  { return routing.Eligible }
func (wildcardTestRuntime) RoutingInputs() *signals.Inputs                          { return nil }
func (wildcardTestRuntime) CheckRouteFidelity(context.Context, routing.Route) error { return nil }
func (wildcardTestRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("secret"), 1, nil
}

func newRealtimeWildcardKernel(t *testing.T, mode string, strict bool, routeSlug, targetPattern, capModel string) (kernel.Assembly, keyauthority.Authority) {
	t.Helper()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	fidelity := routing.RouteFidelity{Mode: routing.FidelityTransformed}
	if strict {
		fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
	}
	provider := routing.Provider{
		ID:               providerID,
		Name:             "openai-main",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "openai",
			ProfileID:       "openai-responses",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://api.openai.com/v1",
			AuthMode:        "api_key",
		},
		Capabilities: []routing.Capability{
			{Model: capModel, Operation: "realtime", Surface: "openai", Mode: mode},
		},
		Slots: []routing.Slot{{
			ID:                uuid.NewString(),
			Name:              "default",
			Enabled:           true,
			Weight:            1,
			CredentialID:      &cred,
			CredentialVersion: &ver,
		}},
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{providerID: provider},
		Routes: map[string]routing.Route{
			routeSlug: {
				ID:             routeID,
				Slug:           routeSlug,
				Operations:     []string{"realtime"},
				OverallTimeout: 5000,
				MaxAttempts:    1,
				RoutingID:      routeID,
				RevisionID:     uuid.NewString(),
				Fidelity:       fidelity,
				Targets: []routing.Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: targetPattern,
					Weight:        100,
					Timeout:       5000,
				}},
			},
		},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	k := kernel.New(kernel.Options{
		Runtime: wildcardTestRuntime{installed: installed},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  &egress.Policy{},
	}, kernel.Config{MaxBodyBytes: 64 << 10})
	auth := keyauthority.Authority{
		ID: uuid.NewString(),
		Policy: keyauthority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{routeSlug},
		},
	}
	return k, auth
}

func TestRealtimeWebSocketWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	k, auth := newRealtimeWildcardKernel(t, "realtime", false, "openai/*", "*", "gpt-realtime")
	deps := Dependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle, Sessions: k.Sessions}

	req := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=openai/gpt-realtime", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.Realtime, "realtime")
	k.Entry.BindAuthority(x, auth)
	st := sessionTurn{surface: surface{kernel: deps}, r: req, x: x, authority: auth, end: &sessionEnd{}}
	route, e := st.route()
	if e != nil {
		t.Fatalf("sessionTurn.route(concrete) error = %+v", e)
	}
	if route.Slug != "openai/*" || route.Targets[0].ProviderModel != "gpt-realtime" {
		t.Fatalf("bound route = %+v", route)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin, e := st.pin(ctx, route)
	if e != nil {
		t.Fatalf("sessionTurn.pin(concrete) error = %+v", e)
	}
	if pin.Model != "gpt-realtime" || pin.Target.ProviderModel != "gpt-realtime" {
		t.Fatalf("pin model = (%q, %q), want gpt-realtime", pin.Model, pin.Target.ProviderModel)
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=openai/*", nil)
	xBad := k.Entry.SessionCall(httptest.NewRecorder(), reqBad, wire.Realtime, "realtime")
	k.Entry.BindAuthority(xBad, auth)
	stBad := sessionTurn{surface: surface{kernel: deps}, r: reqBad, x: xBad, authority: auth, end: &sessionEnd{}}
	if _, e := stBad.route(); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("sessionTurn.route(\"openai/*\") = %+v, want 404", e)
	}
}

func TestRealtimeWebRTCWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	k, auth := newRealtimeWildcardKernel(t, "webrtc", true, "openai/*", "rt-*", "rt-gpt-realtime")
	deps := Dependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle, Sessions: k.Sessions}

	req := httptest.NewRequest(http.MethodPost, "/v1/realtime/calls", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.Realtime, "webrtc")
	k.Entry.BindAuthority(x, auth)
	deps.Limits = k.Services.UnboundedPinLimits
	ct := callTurn{surface: surface{kernel: deps}, r: req, x: x, authority: auth}
	route, snapshot, e := ct.routeForCall("openai/gpt-realtime", &webrtcCallRequest{bodyBytes: 128})
	if e != nil {
		t.Fatalf("routeForCall(concrete) error = %+v", e)
	}
	if route.Slug != "openai/*" || route.Targets[0].ProviderModel != "rt-gpt-realtime" {
		t.Fatalf("bound webrtc route = %+v", route)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin, e := ct.pinCall(ctx, route)
	if e != nil {
		t.Fatalf("pinCall(concrete) error = %+v", e)
	}
	if pin.Model != "rt-gpt-realtime" || pin.Target.ProviderModel != "rt-gpt-realtime" {
		t.Fatalf("webrtc pin model = (%q, %q), want rt-gpt-realtime", pin.Model, pin.Target.ProviderModel)
	}

	body, e := ct.boundSession(snapshot, route, pin, "openai/gpt-realtime", &webrtcCallRequest{session: json.RawMessage(`{"model":"openai/gpt-realtime"}`)})
	var session struct {
		Model string `json:"model"`
	}
	if e != nil || json.Unmarshal(body, &session) != nil || session.Model != "rt-gpt-realtime" {
		t.Fatalf("bound WebRTC session = %s, error = %v", body, e)
	}

	xBad := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.Realtime, "webrtc")
	k.Entry.BindAuthority(xBad, auth)
	ctBad := callTurn{surface: surface{kernel: deps}, r: req, x: xBad, authority: auth}
	if _, _, e := ctBad.routeForCall("openai/*", &webrtcCallRequest{bodyBytes: 128}); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("routeForCall(\"openai/*\") = %+v, want 404", e)
	}
}

func TestStrictRealtimeWebSocketWildcardHandshake(t *testing.T) {
	t.Parallel()
	k, auth := newRealtimeWildcardKernel(t, "realtime", true, "openai/*", "rt-*", "rt-gpt-realtime")
	req := httptest.NewRequest(http.MethodGet, "/v1/realtime?model=openai/gpt-realtime", nil)
	req.Header.Set("Authorization", "Bearer test")
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.Realtime, "realtime")
	k.Entry.BindAuthority(x, auth)
	deps := Dependencies{Entry: k.Entry, Retained: k.Retained}
	st := sessionTurn{surface: surface{kernel: deps}, r: req, x: x, authority: auth, end: &sessionEnd{}}
	route, e := st.route()
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin, e := st.pin(ctx, route)
	if e != nil || pin.Model != "rt-gpt-realtime" {
		t.Fatalf("pin = %+v, error = %v", pin, e)
	}
	req.URL.RawQuery += "&model=openai/gpt-realtime"
	if _, e := st.route(); e == nil || e.Status != http.StatusBadRequest {
		t.Fatalf("duplicate handshake model error = %v", e)
	}
}
