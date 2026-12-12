package openai

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type publishedRuntime struct{ published *release.Release }

func (r publishedRuntime) Release() *release.Release                             { return r.published }
func (publishedRuntime) RoutingInputs() *signals.Inputs                          { return nil }
func (publishedRuntime) Authenticate(string) (*authority.Authority, error)       { return nil, nil }
func (publishedRuntime) CheckRouteFidelity(context.Context, routing.Route) error { return nil }
func (publishedRuntime) GrantGeneration(string) int64                            { return 0 }
func (publishedRuntime) CredentialRefused(string, int64)                         {}
func (publishedRuntime) Eligibility(string) routing.Eligibility                  { return routing.Eligible }

func (publishedRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("upstream-secret"), 0, nil
}

func (publishedRuntime) NetworkSecret(context.Context, *release.Release, string, string) ([]byte, error) {
	return nil, release.ErrCredentialUnavailable
}

type envelopes chan events.Envelope

func (e envelopes) Terminal(envelope events.Envelope) { e <- envelope }

type pinnedProvider struct {
	services *kernel.Services
	executor *kernel.Executor
	surface  surface
	pin      *kernel.Pin
	finished envelopes
}

func newPinnedProvider(t *testing.T, spool *staging.Spool, answer string) pinnedProvider {
	t.Helper()
	return newPinnedProviderWithHandler(t, kernel.Options{}, spool, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answer))
	}))
}

func newPinnedProviderWithHandler(t *testing.T, deps kernel.Options, spool *staging.Spool, handler http.Handler) pinnedProvider {
	t.Helper()
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	const model = "gemini-model"
	credential, version := uuid.NewString(), 1
	provider := routing.Provider{
		ID: uuid.NewString(), Name: "pinned", Enabled: true, ActiveCredential: &credential, RevisionID: uuid.NewString(),
		Identity:     config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1", Endpoint: upstream.URL + "/v1", AuthMode: "api_key"},
		Capabilities: []routing.Capability{{Model: model, Operation: "generation", Surface: "openai", Mode: "streaming"}},
		Slots:        []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: &version}},
	}
	published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(envelopes, 1)
	deps.Runtime = publishedRuntime{published: published}
	deps.Egress = &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	deps.Log = slog.New(slog.DiscardHandler)
	deps.Sink = finished
	deps.Getenv = func(string) string { return "" }
	server := kernel.New(deps, kernel.Config{MaxResponseBytes: 4 << 20})
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: model, Weight: 1, Timeout: 2000, RoutingID: uuid.NewString()}
	return pinnedProvider{services: server.Services, executor: server.Execute,
		surface: surface{kernel: Dependencies{
			Entry: server.Entry, CheckRouteFidelity: server.Plan.CheckRouteFidelity,
			Settle: server.Settle, Limits: server.Services.UnboundedPinLimits, Retained: server.Retained,
			Egress: server.Services.Egress, Refs: server.Settle.Refs,
			Digester: server.Services.Digester, Runtime: server.Entry.Runtime, Log: server.Services.Log,
		}, pinned: resourcehttp.New(resourcehttp.Dependencies{
			Entry: server.Entry, Settle: server.Settle, Retained: server.Retained,
			Log: server.Services.Log,
		}, spool, nil), spool: spool, store: deps.Stores.Resources},
		pin:      &kernel.Pin{Binding: pinned.Binding{Provider: provider, Target: target, Model: target.ProviderModel, Slot: provider.Slots[0]}},
		finished: finished,
	}
}

func (p pinnedProvider) onlyAttempt(t *testing.T, operation func(context.Context, http.ResponseWriter, *kernel.Run) *fault.Error) (*fault.Error, events.AttemptFact) {
	t.Helper()
	recorder := httptest.NewRecorder()
	x := p.surface.kernel.Entry.SessionCall(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/files/file-local", nil), wire.File, "unary")
	failure := operation(t.Context(), recorder, x)
	if failure == nil {
		t.Fatal("expected the file operation to fail")
	}
	p.surface.kernel.Entry.Refuse(x, recorder, failure)
	envelope := <-p.finished
	if len(envelope.Attempts) != 1 {
		t.Fatalf("attempts = %+v", envelope.Attempts)
	}
	return failure, envelope.Attempts[0]
}
