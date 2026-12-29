package retained

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type stubRetainedRuntime struct{ kernel.Runtime }

func (stubRetainedRuntime) Release() *release.Release      { return nil }
func (stubRetainedRuntime) RoutingInputs() *signals.Inputs { return nil }

func TestRetainedReplyFailErrorHeaders(t *testing.T) {
	t.Parallel()

	k := kernel.New(kernel.Options{
		Runtime: stubRetainedRuntime{},
		Egress:  &egress.Policy{},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
	}, kernel.Config{})

	t.Run("post-attempt create failure emits telemetry, response_metadata, and X-Should-Retry=false", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/vector_stores", nil)
		x := k.Entry.SessionCall(rec, req, wire.File, "unary")
		k.Entry.BindAuthority(x, authority.Authority{
			ID:     "key-1",
			Policy: authority.KeyPolicy{ResponseMetadata: true},
		})
		x.Plan.Leg.BindRoute(&routing.Route{RevisionID: "rev-ret"}, "")
		x.Accounting.NoteAttempt(events.AttemptFact{Ordinal: 1, VendorID: "openai", UpstreamModel: "gpt-5"})

		end := &retainedEnd{}
		reply := retainedReply{w: rec, x: x, action: "create", surface: "openai", end: end}
		reply.fail(fault.ServerError(http.StatusBadGateway, "upstream_error", "upstream failed"))

		if rec.Code != http.StatusBadGateway || end.status != http.StatusBadGateway {
			t.Fatalf("status = %d/%d, want 502", rec.Code, end.status)
		}
		if got := rec.Header().Get("X-Should-Retry"); got != "false" {
			t.Errorf("X-Should-Retry = %q, want false", got)
		}
		if got := rec.Header().Get("X-Olp-Attempts"); got != "1" {
			t.Errorf("X-Olp-Attempts = %q, want 1", got)
		}
		if got := rec.Header().Get("X-Olp-Overhead-Duration-Ms"); got == "" {
			t.Errorf("missing X-Olp-Overhead-Duration-Ms")
		}
		if got := rec.Header().Get("X-Olp-Provider"); got != "openai" {
			t.Errorf("X-Olp-Provider = %q, want openai", got)
		}
		if got := rec.Header().Get("X-Olp-Upstream-Model"); got != "gpt-5" {
			t.Errorf("X-Olp-Upstream-Model = %q, want gpt-5", got)
		}
		if got := rec.Header().Get("X-Olp-Route-Revision"); got != "rev-ret" {
			t.Errorf("X-Olp-Route-Revision = %q, want rev-ret", got)
		}
		if got := rec.Header().Get("X-Olp-Cost"); got != "" {
			t.Errorf("X-Olp-Cost = %q, want empty", got)
		}
	})

	t.Run("pre-dispatch failure omits all telemetry headers", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/vector_stores", nil)
		x := k.Entry.SessionCall(rec, req, wire.File, "unary")
		k.Entry.BindAuthority(x, authority.Authority{
			ID:     "key-1",
			Policy: authority.KeyPolicy{ResponseMetadata: true},
		})
		end := &retainedEnd{}
		reply := retainedReply{w: rec, x: x, action: "create", surface: "openai", end: end}
		reply.fail(fault.InvalidRequest("invalid_request", "bad input", nil))

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		for _, hdr := range []string{"X-Olp-Attempts", "X-Olp-Retries", "X-Olp-Fallbacks", "X-Olp-Overhead-Duration-Ms", "X-Olp-Provider", "X-Olp-Upstream-Model", "X-Olp-Route-Revision", "X-Olp-Cost"} {
			if got := rec.Header().Get(hdr); got != "" {
				t.Errorf("pre-dispatch unexpectedly emitted %s = %q", hdr, got)
			}
		}
	})
}
