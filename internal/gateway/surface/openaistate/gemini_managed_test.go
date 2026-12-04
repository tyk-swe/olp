package openaistate

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/managedbatch"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

func TestGeminiManagedFileRejectsOversizedProviderLine(t *testing.T) {
	t.Parallel()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	p := newPinnedProvider(t, spool, `{"key":"huge","error":{"message":"`+strings.Repeat("a", managedbatch.LineLimit+2)+`"}}`+"\n")
	p.pin.Provider.Kind, p.pin.Provider.ProfileID = "gemini", "gemini-generation"
	res := &resources.Resource{UpstreamID: "files/result", RouteSlug: "route", Metadata: json.RawMessage(`{"role":"error"}`)}
	failure, attempt := p.onlyAttempt(t, func(ctx context.Context, w http.ResponseWriter, x *kernel.Call) *fault.Error {
		return p.surface.geminiManagedFileContent(ctx, w, x, res, p.pin)
	})
	if failure.Code != "fidelity_protocol_violation" {
		t.Fatalf("unexpected download result: %+v", failure)
	}
	if attempt.Class != kernel.ClassProtocol || attempt.LocalRefusal {
		t.Fatalf("oversized native line was not blamed on the provider: %+v", attempt)
	}
}

type failingDeadlineRecorder struct {
	*httptest.ResponseRecorder
}

func (failingDeadlineRecorder) SetWriteDeadline(time.Time) error { return io.ErrClosedPipe }

func TestGeminiManagedFileDownloadBoundsBeforeSettingHeaders(t *testing.T) {
	t.Parallel()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	p := newPinnedProvider(t, spool, `{"key":"k1","response":{"candidates":[]}}`+"\n")
	p.pin.Provider.Kind, p.pin.Provider.ProfileID = "gemini", "gemini-generation"
	res := &resources.Resource{UpstreamID: "files/input", RouteSlug: "route", Metadata: json.RawMessage(`{"role":"input"}`)}
	recorder := failingDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	x := p.surface.kernel.SessionCall(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/files/file-local/content", nil), wire.File, "unary")
	failure := p.surface.geminiManagedFileContent(t.Context(), recorder, x, res, p.pin)
	if failure == nil || failure.Status != http.StatusInternalServerError || failure.Code != "internal_error" {
		t.Fatalf("failure = %+v, want 500 internal_error", failure)
	}
	if got := recorder.Header().Get("Content-Length"); got != "" {
		t.Errorf("Content-Length = %q after deadline failure, want empty", got)
	}
	if got := recorder.Header().Get("Content-Type"); got != "" {
		t.Errorf("Content-Type = %q after deadline failure, want empty", got)
	}
}
