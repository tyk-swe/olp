package gemini

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type interactionRuntime struct {
	kernel.Runtime
	published *release.Release
}

func (r interactionRuntime) Release() *release.Release    { return r.published }
func (interactionRuntime) RoutingInputs() *signals.Inputs { return nil }
func (interactionRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("fixture-secret"), 0, nil
}

func TestNonStoredInteractionRelay(t *testing.T) {
	t.Parallel()
	const start = "id: cursor\nevent: interaction.created\nretry: 50\ndata: " + `{"event_type":"interaction.created","interaction":{"id":"turn","model":"private-model"}}` + "\n\n"
	const done = "data: " + `{"event_type":"interaction.completed","interaction":{"id":"turn","status":"completed","usage":{"total_input_tokens":4,"total_output_tokens":2}}}` + "\n\n"
	const failure = "data: " + `{"event_type":"error","error":{"message":"invalid fixture-secret"}}` + "\n\n"
	for _, tc := range []struct {
		name, stream, class string
		frames              int
	}{
		{"complete", start + done, kernel.ClassSuccess, 2},
		{"failed", start + failure, kernel.ClassUpstreamServer, 2},
		{"truncated", start, kernel.ClassProtocol, 1},
		{"identity changed", start + strings.Replace(done, `"turn"`, `"other"`, 1), kernel.ClassProtocol, 1},
		{"missing creation", done, kernel.ClassProtocol, 0},
		{"duplicate creation", start + start, kernel.ClassProtocol, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = w.Write([]byte(tc.stream))
			}))
			defer provider.Close()
			policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
			published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			gw := kernel.New(kernel.Options{
				Runtime: interactionRuntime{published: published}, Egress: policy,
				Log: slog.New(slog.DiscardHandler), Getenv: func(string) string { return "" },
			}, kernel.Config{MaxEventBytes: 4096})
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/gemini/v1beta/interactions", nil)
			x := gw.Entry.SessionCall(w, req, wire.GeminiInteractions, "streaming")
			x.Plan.Leg.Route = &routing.Route{Slug: "public-route"}
			pin := &kernel.Pin{Binding: pinned.Binding{
				Model: "private-model",
				Provider: routing.Provider{
					ID:       uuid.NewString(),
					Identity: config.Identity[string]{Kind: "gemini", ProfileID: profile, ProfileRevision: "1", Endpoint: provider.URL, AuthMode: "api_key"},
				},
				Slot: routing.Slot{ID: uuid.NewString(), CredentialID: new(uuid.NewString()), CredentialVersion: new(1)},
			}}
			response, bad := gw.Retained.PinnedPost(t.Context(), x, pin, provider.URL, []byte(`{"store":false}`), "application/json", "text/event-stream", nil)
			if bad != nil {
				t.Fatal(bad)
			}
			defer func() { _ = response.Body.Close() }()
			call := turn{interactionsSurface: interactionsSurface{kernel: Dependencies{Entry: gw.Entry}}, x: x, w: w, r: req}
			committed, err := call.relay(t.Context(), pin, response, binding{store: false})
			fact := response.Exchange.Fact()
			body := w.Body.String()
			if (err != nil) != (tc.class == kernel.ClassProtocol) || fact.Class != tc.class || committed != (tc.frames > 0) ||
				fact.Committed != committed || strings.Count(body, "data: ") != tc.frames {
				t.Fatalf("committed %t class %s err %v body %s", committed, fact.Class, err, body)
			}
			if committed && (!w.Flushed || w.Header().Get("X-Should-Retry") != "false" ||
				w.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(body, "public-route") ||
				!strings.Contains(body, "id: cursor\n") || !strings.Contains(body, "retry: 50\n")) {
				t.Fatalf("relay %v %s", w.Header(), body)
			}
			if strings.Contains(body, "private-model") || strings.Contains(body, "fixture-secret") {
				t.Fatalf("private data in %s", body)
			}
			if tc.class == kernel.ClassSuccess && (fact.Usage == nil || fact.Usage.TotalTokens != 6 || !fact.UsageComplete) {
				t.Fatalf("usage %+v", fact)
			}
			if tc.class == kernel.ClassUpstreamServer && (x.Accounting.Failure == nil || !strings.Contains(body, "invalid")) {
				t.Fatalf("failure %v body %s", x.Accounting.Failure, body)
			}
		})
	}
}

func TestNativeResourceDetectionDecodesEscapedKeysAndValues(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]bool{
		`{"items":[{"ref":"files/\u006eative"}]}`: true,
		`{"\u006eative-key":null}`:                true,
		`{"name":"\\u006eative"}`:                 false,
		`{"id":"safe"}`:                           false,
		`{"id":`:                                  true,
	} {
		if containsNativeResourceID([]byte(body), "", "native") != want {
			t.Errorf("incorrect projection decision for %s", body)
		}
	}
}
