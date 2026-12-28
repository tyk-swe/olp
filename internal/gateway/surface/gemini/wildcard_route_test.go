package gemini

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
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

func (rt wildcardTestRuntime) Release() *release.Release           { return rt.installed }
func (wildcardTestRuntime) GrantGeneration(string) int64           { return 0 }
func (wildcardTestRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (wildcardTestRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (wildcardTestRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("secret"), 1, nil
}

func newGeminiWildcardKernel(t *testing.T, profileID, routeSlug, targetPattern, op, mode, capModel string) (kernel.Assembly, keyauthority.Authority) {
	t.Helper()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "gemini-main",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "gemini",
			ProfileID:       profileID,
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://generativelanguage.googleapis.com",
			AuthMode:        "api_key",
		},
		Capabilities: []routing.Capability{
			{Model: capModel, Operation: op, Surface: "gemini", Mode: mode},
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
				Operations:     []string{op},
				OverallTimeout: 5000,
				MaxAttempts:    1,
				RoutingID:      routeID,
				RevisionID:     uuid.NewString(),
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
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
	}, kernel.Config{MaxBodyBytes: 64 << 10, MaxEventBytes: 64 << 10})
	auth := keyauthority.Authority{
		ID: uuid.NewString(),
		Policy: keyauthority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{routeSlug},
		},
	}
	return k, auth
}

func TestInteractionsWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	k, auth := newGeminiWildcardKernel(t, profile, "gemini/*", "*", "generation", "unary", "gemini-2.5-pro")
	deps := resourcehttp.SurfaceDependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle}

	// Concrete model behind wildcard prefix binds target and selects concrete Pin.Model.
	req := httptest.NewRequest(http.MethodPost, "/gemini/v1beta/interactions", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.GeminiInteractions, "unary")
	k.Entry.BindAuthority(x, auth)
	tr := turn{interactionsSurface: interactionsSurface{kernel: deps}, r: req, x: x, authority: auth}
	input := gemini.InteractionRequest{Model: "gemini/gemini-2.5-pro"}
	route, e := tr.admitGeneration(input)
	if e != nil {
		t.Fatalf("admitGeneration(concrete) error = %+v", e)
	}
	if route.Slug != "gemini/*" || len(route.Targets) != 1 || route.Targets[0].ProviderModel != "gemini-2.5-pro" {
		t.Fatalf("bound route = %+v", route)
	}
	pin, _, e := tr.pinGeneration(t.Context(), input, route)
	if e != nil {
		t.Fatalf("pinGeneration(concrete) error = %+v", e)
	}
	if pin.Model != "gemini-2.5-pro" || pin.Target.ProviderModel != "gemini-2.5-pro" {
		t.Fatalf("pin model = (%q, %q), want gemini-2.5-pro", pin.Model, pin.Target.ProviderModel)
	}

	// Literal wildcard slug is rejected with 404 model-not-found.
	xBad := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.GeminiInteractions, "unary")
	k.Entry.BindAuthority(xBad, auth)
	trBad := turn{interactionsSurface: interactionsSurface{kernel: deps}, r: req, x: xBad, authority: auth}
	if _, e := trBad.admitGeneration(gemini.InteractionRequest{Model: "gemini/*"}); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("admitGeneration(\"gemini/*\") = %+v, want 404", e)
	}
}

func TestGeminiLiveWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	k, auth := newGeminiWildcardKernel(t, "gemini-live", "gemini/*", "models/*", "realtime", "realtime", "models/gemini-2.5-pro")
	deps := resourcehttp.SurfaceDependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle, Sessions: k.Sessions}

	runSetup := func(model string) (*routing.Route, *kernel.Run, *websocket.Conn, func(), *faultCheck) {
		t.Helper()
		type res struct {
			route *routing.Route
			x     *kernel.Run
			err   *faultCheck
		}
		done := make(chan res, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				t.Errorf("accept: %v", err)
				return
			}
			defer func() { _ = conn.CloseNow() }()
			x := k.Entry.SessionCall(w, r, wire.GeminiLive, "realtime")
			k.Entry.BindAuthority(x, auth)
			lt := liveTurn{liveSurface: liveSurface{kernel: deps}, r: r, x: x, authority: auth, end: &liveEnd{}}
			_, _, _, route, ce := lt.readSetup(r.Context(), conn)
			var fc *faultCheck
			if ce != nil {
				fc = &faultCheck{status: ce.Fault.Status, code: ce.Fault.Code}
			}
			done <- res{route: route, x: x, err: fc}
		}))
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
		client, _, err := websocket.Dial(t.Context(), wsURL, nil)
		if err != nil {
			srv.Close()
			t.Fatalf("dial: %v", err)
		}
		payload := `{"setup":{"model":"` + model + `"}}`
		if err := client.Write(t.Context(), websocket.MessageText, []byte(payload)); err != nil {
			_ = client.CloseNow()
			srv.Close()
			t.Fatalf("write: %v", err)
		}
		got := <-done
		return got.route, got.x, client, func() {
			_ = client.CloseNow()
			srv.Close()
		}, got.err
	}

	route, x, _, cleanup, fc := runSetup("gemini/gemini-2.5-pro")
	defer cleanup()
	if fc != nil {
		t.Fatalf("readSetup(concrete) error = %+v", fc)
	}
	if route.Slug != "gemini/*" || route.Targets[0].ProviderModel != "models/gemini-2.5-pro" {
		t.Fatalf("bound live route = %+v", route)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin, e := k.Retained.SelectPinSurface(ctx, x, route, "realtime", "gemini", "realtime", func(provider *routing.Provider, model string) bool {
		return provider.ProfileID == "gemini-live" && provider.Supports(model, "realtime", "gemini", "realtime")
	})
	if e != nil {
		t.Fatalf("SelectPinSurface(live concrete) error = %+v", e)
	}
	if pin.Model != "models/gemini-2.5-pro" || pin.Target.ProviderModel != "models/gemini-2.5-pro" {
		t.Fatalf("live pin model = (%q, %q), want models/gemini-2.5-pro", pin.Model, pin.Target.ProviderModel)
	}

	_, _, _, cleanupBad, fcBad := runSetup("gemini/*")
	defer cleanupBad()
	if fcBad == nil || fcBad.status != http.StatusNotFound {
		t.Fatalf("readSetup(\"gemini/*\") = %+v, want 404", fcBad)
	}
}

type faultCheck struct {
	status int
	code   string
}
