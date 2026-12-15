package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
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
	p := newPinnedProvider(t, spool, `{"key":"huge","error":{"message":"`+strings.Repeat("a", batch.LineLimit+2)+`"}}`+"\n")
	p.pin.Provider.Kind, p.pin.Provider.ProfileID = "gemini", "gemini-generation"
	res := &resources.Resource{UpstreamID: "files/result", RouteSlug: "route", Metadata: json.RawMessage(`{"role":"error"}`)}
	failure, attempt := p.onlyAttempt(t, func(ctx context.Context, w http.ResponseWriter, x *kernel.Run) *fault.Error {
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
	x := p.surface.kernel.Entry.SessionCall(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/files/file-local/content", nil), wire.File, "unary")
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

func TestManagedUploadFinalization(t *testing.T) {
	t.Parallel()
	const payload = "line one\nline two\n"
	for _, tc := range []struct {
		name, status, body string
		valid              bool
	}{
		{"final", "final", `{"file":{"name":"files/native"}}`, true},
		{"still active", "active", `{"file":{"name":"files/native"}}`, false},
		{"wrong resource", "final", `{"file":{"name":"batches/native"}}`, false},
		{"nested path", "final", `{"file":{"name":"files/nested/name"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, part := stagedInput(t, payload)
			h := newPinnedProviderWithHandler(t, kernel.Options{}, s.spool, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload || r.ContentLength != part.Size ||
					r.Header.Get("X-Goog-Upload-Command") != "upload, finalize" || r.Header.Get("X-Goog-Upload-Offset") != "0" {
					t.Errorf("chunk %q %v %v", body, r.Header, err)
				}
				w.Header().Set("X-Goog-Upload-Status", tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			w := httptest.NewRecorder()
			x := h.surface.kernel.Entry.SessionCall(w, httptest.NewRequest("POST", "/v1/files", nil), wire.File, "unary")
			got, bad := h.surface.finishGeminiUpload(t.Context(), x, h.pin, part, h.pin.Provider.Endpoint)
			if tc.valid {
				if bad != nil || got.upstreamID != "files/native" || string(got.body) != tc.body {
					t.Fatalf("upload %s %v", got.body, bad)
				}
				return
			}
			if bad == nil || bad.Status != 502 || got.upstreamID != "" {
				t.Fatalf("unexpected acceptance %s %v", got.upstreamID, bad)
			}
		})
	}
}

func TestManagedGeminiBatchRefreshAndProjection(t *testing.T) {
	t.Parallel()
	stored := &resources.Resource{ID: "local", UpstreamID: "native", Metadata: []byte(`{"local_input_file_id":"owned","endpoint":"/v1/chat/completions","client_metadata":{"tag":"keep"},"upstream_model":"private"}`)}
	const raw = `{"name":"batches/native","metadata":{"state":"BATCH_STATE_RUNNING"}}`
	fresh, failure := refreshBatchMetadata(stored, connectors.BatchGeminiManaged, []byte(raw), 4096)
	if failure != nil {
		t.Fatal(failure)
	}
	body, err := (surface{}).geminiManagedBatchObject(t.Context(), &resources.Resource{ID: stored.ID, Metadata: fresh.metadata})
	var got struct {
		ID, Endpoint, Status string
		Input                string `json:"input_file_id"`
		Metadata             struct{ Tag string }
	}
	if err != nil || json.Unmarshal(body, &got) != nil || got.Status != "in_progress" || got.Status != fresh.state ||
		got.ID != "local" || got.Endpoint != "/v1/chat/completions" || got.Input != "owned" || got.Metadata.Tag != "keep" ||
		strings.Contains(string(body), "private") {
		t.Fatalf("batch %s %v", body, err)
	}
	for _, invalid := range []string{strings.Replace(raw, "native", "other", 1), strings.Replace(raw, "RUNNING", "UNKNOWN", 1)} {
		if _, bad := refreshGeminiManagedBatch(stored, []byte(invalid)); bad == nil || bad.Code != "fidelity_protocol_violation" {
			t.Errorf("refresh %s %v", invalid, bad)
		}
	}
}

func TestSpoolTransformDiscardsPartialOutputOnFailure(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("translation failed")
	for _, tc := range []struct {
		name      string
		recoverAs error
		transform func(io.Reader, *io.PipeWriter) error
	}{
		{"panic", sentinel, func(_ io.Reader, w *io.PipeWriter) error {
			_, _ = io.WriteString(w, "partial")
			panic("interrupted")
		}},
		{"late failure", nil, func(_ io.Reader, w *io.PipeWriter) error {
			_, _ = io.WriteString(w, "partial")
			_ = w.Close()
			return sentinel
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, source := stagedInput(t, "input")
			result, missing, spoolErr, transformErr := s.transformSpool(t.Context(), source, source.Limit, "test translation", tc.recoverAs, tc.transform)
			if result != nil || missing || !errors.Is(transformErr, sentinel) || s.spool.UsedBytes() != source.Size {
				t.Fatalf("result %+v missing %t errors %v %v used %d", result, missing, spoolErr, transformErr, s.spool.UsedBytes())
			}
			if err := s.spool.Remove(source.Handle); err != nil || s.spool.UsedBytes() != 0 {
				t.Fatalf("source cleanup %v used %d", err, s.spool.UsedBytes())
			}
		})
	}
}

func TestGeminiManagedErrorFileFiltersSuccessfulLines(t *testing.T) {
	t.Parallel()
	s, source := stagedInput(t, `{"key":"ok","response":{}}`+"\n"+`{"key":"bad","error":{"code":429,"message":"busy"}}`+"\n")
	transform := s.geminiManagedTransform("route", "error", source.Limit, nil)
	result, bad := transform(t.Context(), &staging.Artifact{Handle: source.Handle, ContentLength: source.Size, ContentType: source.ContentType})
	if bad != nil {
		t.Fatal(bad)
	}
	opened, err := s.spool.Open(result.Handle)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(opened.File)
	_ = opened.File.Close()
	var line struct {
		Key   string `json:"custom_id"`
		Error struct{ Code, Message string }
	}
	if err != nil || json.Unmarshal(data, &line) != nil || line.Key != "bad" || line.Error.Code != "429" ||
		line.Error.Message != "busy" || result.ContentLength != int64(len(data)) {
		t.Fatalf("translated %s %v", data, err)
	}
	if err := s.spool.Remove(result.Handle); err != nil || s.spool.UsedBytes() != source.Size {
		t.Fatalf("translated cleanup %v used %d", err, s.spool.UsedBytes())
	}
}

func TestManagedUploadRejectsForeignSession(t *testing.T) {
	t.Parallel()
	s, part := stagedInput(t, "fixture\n")
	h := newPinnedProviderWithHandler(t, kernel.Options{}, s.spool, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var start struct {
			File struct {
				DisplayName string `json:"display_name"`
			}
		}
		if json.NewDecoder(r.Body).Decode(&start) != nil || start.File.DisplayName != part.Filename ||
			r.Header.Get("X-Goog-Upload-Command") != "start" || r.Header.Get("X-Goog-Upload-Header-Content-Length") != strconv.FormatInt(part.Size, 10) {
			t.Errorf("unexpected upload start %+v %v", start, r.Header)
		}
		w.Header().Set("X-Goog-Upload-URL", "https://other.invalid/upload")
	}))
	h.pin.Provider.Kind, h.pin.Provider.ProfileID = "gemini", "gemini-generation"
	w := httptest.NewRecorder()
	x := h.surface.kernel.Entry.SessionCall(w, httptest.NewRequest("POST", "/v1/files", nil), wire.File, "unary")
	session, bad := h.surface.startGeminiUpload(t.Context(), x, h.pin, part)
	if session != "" || bad == nil || bad.Status != 502 || x.Accounting.LastAttemptFact() == nil || x.Accounting.LastAttemptFact().Status != 200 {
		t.Fatalf("session %q refusal %v attempt %+v", session, bad, x.Accounting.LastAttemptFact())
	}
}
