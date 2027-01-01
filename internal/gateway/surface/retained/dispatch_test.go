package retained

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type deliverContentRuntime struct {
	kernel.Runtime
	published *release.Release
}

func (r deliverContentRuntime) Release() *release.Release    { return r.published }
func (deliverContentRuntime) RoutingInputs() *signals.Inputs { return nil }
func (deliverContentRuntime) Authenticate(string) (*authority.Authority, error) {
	return &authority.Authority{
		ID:     "key-1",
		Policy: authority.KeyPolicy{Scopes: []string{"inference"}, ResponseMetadata: true},
	}, nil
}
func (deliverContentRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("test-secret"), 0, nil
}

func TestDeliverContentPreservesContentType(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/octet-stream")
		rw.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	published, err := release.NewRelease(
		uuid.NewString(),
		1,
		&routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1}},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}

	cases := []struct {
		name            string
		upstreamHeader  http.Header
		statusCode      int
		body            []byte
		wantContentType string
	}{
		{
			name:            "preserves image/png",
			upstreamHeader:  http.Header{"Content-Type": {"image/png"}},
			statusCode:      http.StatusOK,
			body:            []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'},
			wantContentType: "image/png",
		},
		{
			name:            "preserves text/csv with charset parameter",
			upstreamHeader:  http.Header{"Content-Type": {"text/csv; charset=utf-8"}},
			statusCode:      http.StatusOK,
			body:            []byte("col1,col2\n1,2\n"),
			wantContentType: "text/csv; charset=utf-8",
		},
		{
			name:            "preserves application/json",
			upstreamHeader:  http.Header{"Content-Type": {"application/json"}},
			statusCode:      http.StatusOK,
			body:            []byte(`{"ok":true}`),
			wantContentType: "application/json",
		},
		{
			name:            "preserves application/pdf and non-200 2xx status",
			upstreamHeader:  http.Header{"Content-Type": {"application/pdf"}},
			statusCode:      http.StatusPartialContent,
			body:            []byte("%PDF-1.7"),
			wantContentType: "application/pdf",
		},
		{
			name:            "trims surrounding whitespace on upstream content type",
			upstreamHeader:  http.Header{"Content-Type": {"  text/csv; charset=utf-8  "}},
			statusCode:      http.StatusOK,
			body:            []byte("a,b\n"),
			wantContentType: "text/csv; charset=utf-8",
		},
		{
			name:            "falls back when content type header is missing",
			upstreamHeader:  http.Header{},
			statusCode:      http.StatusOK,
			body:            []byte("raw-bytes"),
			wantContentType: "application/octet-stream",
		},
		{
			name:            "falls back when content type header is empty",
			upstreamHeader:  http.Header{"Content-Type": {""}},
			statusCode:      http.StatusOK,
			body:            []byte("raw-bytes"),
			wantContentType: "application/octet-stream",
		},
		{
			name:            "falls back when content type header is whitespace only",
			upstreamHeader:  http.Header{"Content-Type": {"   \t "}},
			statusCode:      http.StatusOK,
			body:            []byte("raw-bytes"),
			wantContentType: "application/octet-stream",
		},
		{
			name:            "falls back when upstream header map is nil",
			upstreamHeader:  nil,
			statusCode:      http.StatusOK,
			body:            []byte("raw-bytes"),
			wantContentType: "application/octet-stream",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			k := kernel.New(kernel.Options{
				Runtime: deliverContentRuntime{published: published},
				Egress:  policy,
				Log:     slog.New(slog.DiscardHandler),
				Getenv:  func(string) string { return "" },
			}, kernel.Config{})

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/v1/containers/cntr_1/files/cfile_1/content", nil)
			req.Header.Set("Authorization", "Bearer test-key")
			x, _, ok := k.Entry.Enter(rec, req, wire.File, "unary", true, nil)
			if !ok {
				t.Fatal("failed to enter retained content call")
			}
			t.Cleanup(func() { k.Entry.Gate.Release(req.Context()) })
			x.Plan.Leg.BindRoute(&routing.Route{RevisionID: "rev-content"}, "")

			pin := &kernel.Pin{Binding: pinned.Binding{
				Model: "gpt-4.1",
				Attempt: routing.Attempt{
					VendorID:      "openai",
					UpstreamModel: "gpt-4.1",
				},
				Provider: routing.Provider{
					ID: uuid.NewString(),
					Identity: config.Identity[string]{
						Kind:            "openai",
						ProfileID:       "openai-chat",
						ProfileRevision: "1",
						Endpoint:        upstream.URL,
						AuthMode:        "api_key",
					},
				},
				Slot: routing.Slot{
					ID:                uuid.NewString(),
					CredentialID:      new(uuid.NewString()),
					CredentialVersion: new(1),
				},
			}}

			native, failure := k.Retained.PinnedDo(t.Context(), x, pin, http.MethodGet, upstream.URL, nil, "")
			if failure != nil {
				t.Fatalf("PinnedDo failed: %+v", failure)
			}
			t.Cleanup(func() { _ = native.Body.Close() })

			native.Header = tc.upstreamHeader
			native.StatusCode = tc.statusCode

			exchange := retainedExchange{
				surface: surface{
					kernel: Dependencies{
						Entry:    k.Entry,
						Settle:   k.Settle,
						Retained: k.Retained,
					},
				},
				x: x,
			}

			gotStatus := exchange.deliverContent(rec, retainedAnswer{
				native: native,
				body:   tc.body,
			})

			if gotStatus != tc.statusCode {
				t.Errorf("deliverContent() status = %d, want %d", gotStatus, tc.statusCode)
			}
			if rec.Code != tc.statusCode {
				t.Errorf("recorder status = %d, want %d", rec.Code, tc.statusCode)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantContentType {
				t.Errorf("Content-Type = %q, want %q", got, tc.wantContentType)
			}
			if got := rec.Header().Get("Content-Disposition"); got != "attachment" {
				t.Errorf("Content-Disposition = %q, want attachment", got)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
				t.Errorf("Content-Security-Policy = %q, want default-src 'none'; sandbox", got)
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.body) {
				t.Errorf("body = %q, want %q", rec.Body.Bytes(), tc.body)
			}
			if got := rec.Header().Get("X-Olp-Attempts"); got != "1" {
				t.Errorf("X-Olp-Attempts = %q, want 1", got)
			}
			if got := rec.Header().Get("X-Olp-Provider"); got != "openai" {
				t.Errorf("X-Olp-Provider = %q, want openai", got)
			}
			if got := rec.Header().Get("X-Olp-Upstream-Model"); got != "gpt-4.1" {
				t.Errorf("X-Olp-Upstream-Model = %q, want gpt-4.1", got)
			}
			if got := rec.Header().Get("X-Olp-Route-Revision"); got != "rev-content" {
				t.Errorf("X-Olp-Route-Revision = %q, want rev-content", got)
			}
			if got := rec.Header().Get("X-Olp-Overhead-Duration-Ms"); got == "" {
				t.Errorf("missing X-Olp-Overhead-Duration-Ms")
			}
		})
	}
}
