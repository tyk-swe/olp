package bedrock

import (
	"context"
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

func (rt wildcardTestRuntime) Release() *release.Release           { return rt.installed }
func (wildcardTestRuntime) GrantGeneration(string) int64           { return 0 }
func (wildcardTestRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (wildcardTestRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (wildcardTestRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("secret"), 1, nil
}

func TestBedrockInvokeWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "bedrock-main",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "bedrock",
			ProfileID:       "bedrock-invoke",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://bedrock-runtime.us-east-1.amazonaws.com",
			AuthMode:        "static",
			CloudRegion:     "us-east-1",
		},
		Capabilities: []routing.Capability{
			{Model: "us.anthropic.claude-sonnet-4-6", Operation: "bedrock_invoke", Surface: "bedrock", Mode: "unary"},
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
			"bedrock/*": {
				ID:             routeID,
				Slug:           "bedrock/*",
				Operations:     []string{"bedrock_invoke"},
				OverallTimeout: 5000,
				MaxAttempts:    1,
				RoutingID:      routeID,
				RevisionID:     uuid.NewString(),
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: "us.anthropic.*",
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
			AllowedRoutes: []string{"bedrock/*"},
		},
	}
	deps := Dependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle, Egress: k.Services.Egress}

	req := httptest.NewRequest(http.MethodPost, "/bedrock/model/bedrock/claude-sonnet-4-6/invoke", nil)
	req.SetPathValue("model", "bedrock/claude-sonnet-4-6")
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.BedrockInvoke, "unary")
	k.Entry.BindAuthority(x, auth)
	tr := turn{surface: surface{kernel: deps}, r: req, x: x, authority: auth, mode: "unary"}
	route, e := tr.route()
	if e != nil {
		t.Fatalf("bedrock turn.route(concrete) error = %+v", e)
	}
	if route.Slug != "bedrock/*" || route.Targets[0].ProviderModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("bound bedrock route = %+v", route)
	}
	pin, e := tr.pin(route)
	if e != nil {
		t.Fatalf("bedrock turn.pin(concrete) error = %+v", e)
	}
	if pin.Model != "us.anthropic.claude-sonnet-4-6" || pin.Target.ProviderModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("bedrock pin model = (%q, %q), want us.anthropic.claude-sonnet-4-6", pin.Model, pin.Target.ProviderModel)
	}

	reqBad := httptest.NewRequest(http.MethodPost, "/bedrock/model/bedrock/*/invoke", nil)
	reqBad.SetPathValue("model", "bedrock/*")
	xBad := k.Entry.SessionCall(httptest.NewRecorder(), reqBad, wire.BedrockInvoke, "unary")
	k.Entry.BindAuthority(xBad, auth)
	trBad := turn{surface: surface{kernel: deps}, r: reqBad, x: xBad, authority: auth, mode: "unary"}
	if _, e := trBad.route(); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("bedrock turn.route(\"bedrock/*\") = %+v, want 404", e)
	}
}
