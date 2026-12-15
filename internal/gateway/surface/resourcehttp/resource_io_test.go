package resourcehttp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestFileDownloadHeadersForceAttachmentForHTML(t *testing.T) {
	t.Parallel()
	const body = "<html><body>hello</body></html>"
	recorder := httptest.NewRecorder()
	setFileDownloadHeaders(recorder.Header(), "text/html; charset=utf-8", int64(len(body)))
	if _, err := recorder.WriteString(body); err != nil {
		t.Fatal(err)
	}
	response := recorder.Result()
	defer func() { _ = response.Body.Close() }()
	if got := response.Header.Get("Content-Disposition"); got != "attachment" {
		t.Errorf("Content-Disposition = %q, want attachment", got)
	}
	if got := response.Header.Get("Content-Security-Policy"); !strings.Contains(got, "sandbox") {
		t.Errorf("Content-Security-Policy = %q, want sandbox policy", got)
	}
	if got := response.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header.Get("Content-Length"); got != fmt.Sprint(len(body)) {
		t.Errorf("Content-Length = %q", got)
	}
}

type testRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt testRuntime) Release() *release.Release { return rt.installed }

func (testRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("provider-secret"), 1, nil
}

func (testRuntime) GrantGeneration(string) int64           { return 0 }
func (testRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }

func (testRuntime) RoutingInputs() *signals.Inputs { return nil }

func localProvider(t *testing.T, handler http.HandlerFunc) (kernel.Assembly, *kernel.Pin) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	credential := uuid.NewString()
	slot := routing.Slot{Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: new(1)}
	provider := routing.Provider{
		Name: "local", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: connectors.ProfileRevision,
			Endpoint: server.URL + "/v1", AuthMode: "api_key",
		},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}}
	k := kernel.New(kernel.Options{
		Runtime: testRuntime{installed: installed}, Log: slog.New(slog.DiscardHandler),
		Getenv: func(string) string { return "" }, Egress: policy,
	}, kernel.Config{MaxMediaBodyBytes: 4096, MaxResponseBytes: 4096})
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "fixture", Weight: 1, Timeout: 5000, RoutingID: uuid.NewString()}
	return k, &kernel.Pin{Binding: pinned.Binding{Provider: provider, Slot: slot, Model: target.ProviderModel, Target: target}}
}

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func fileService(t *testing.T, k kernel.Assembly) *Service {
	t.Helper()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, k.Services.Log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := spool.Close(); err != nil {
			t.Error(err)
		}
	})
	return New(Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle, Log: k.Services.Log}, spool, staging.NewAdmission(spool.CapacityBytes()))
}

func TestStagedDownload(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"original", "replace", "reject", "oversize", "unbounded writer"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer provider-secret" {
					t.Error("missing provider credential")
				}
				w.Header().Set("Content-Type", "text/plain")
				_, _ = io.WriteString(w, "original")
			})
			s := fileService(t, k)
			w := deadlineRecorder{httptest.NewRecorder()}
			x := k.Entry.SessionCall(w, httptest.NewRequest("GET", "/files", nil), wire.File, "unary")
			resp, e := s.OpenPinnedResource(t.Context(), x, pin, PinnedResourceRequest{Method: "GET", Path: "files/test/content"})
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = resp.Body.Close() }()
			opts := StagedDownload{Spool: s.spool, Filename: "result.txt", Transform: func(ctx context.Context, raw *staging.Artifact) (*staging.Artifact, *fault.Error) {
				if raw.ContentLength != 8 {
					t.Fatalf("raw length %d", raw.ContentLength)
				}
				if mode == "reject" {
					return nil, fault.InvalidRequest("rejected", "invalid content", nil)
				}
				if mode == "original" {
					return nil, nil
				}
				replacement, err := s.spool.Put(ctx, staging.Upload{Filename: "new.json", ContentType: "application/json", MaximumLength: 32, Body: strings.NewReader("{}")})
				if err != nil {
					t.Fatal(err)
				}
				return replacement, nil
			}}
			var dst http.ResponseWriter = w
			if mode == "oversize" {
				opts.MaxBytes = 7
			}
			if mode == "unbounded writer" {
				dst = w.ResponseRecorder
			}
			failure := s.DeliverStagedResponse(t.Context(), dst, x, resp, opts)
			if used := s.spool.UsedBytes(); used != 0 {
				t.Errorf("leaked %d staged bytes", used)
			}
			if code := map[string]string{"reject": "rejected", "oversize": "upstream_response_too_large", "unbounded writer": "internal_error"}[mode]; code != "" {
				if failure == nil || failure.Code != code || w.Body.Len() != 0 {
					t.Fatalf("error %v body %q", failure, w.Body)
				}
				return
			}
			body, ct := "{}", "application/json"
			if mode == "original" {
				body, ct = "original", "text/plain"
			}
			if failure != nil || w.Body.String() != body || w.Header().Get("Content-Length") != fmt.Sprint(len(body)) || w.Header().Get("Content-Type") != ct {
				t.Fatalf("download %v %v %q", failure, w.Header(), w.Body)
			}
		})
	}
}

func TestMultipartRoundTripAndCleanup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		files  []string
		status int
		first  bool
		order  string
	}{
		{"extra file", []string{"abcd", "more"}, 400, false, ""},
		{"too large", []string{"abcde"}, 413, false, ""},
		{"file first", []string{"abcd"}, 200, true, "file purpose tag"},
		{"purpose first", []string{"abcd"}, 200, false, "purpose tag file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				reader, err := r.MultipartReader()
				if err != nil {
					t.Error(err)
					return
				}
				for _, name := range strings.Fields(tc.order) {
					part, err := reader.NextPart()
					if err != nil {
						t.Error(err)
						return
					}
					data, err := io.ReadAll(part)
					want := map[string]string{"file": tc.files[0], "purpose": "batch", "tag": "daily"}
					if err != nil || part.FormName() != name || string(data) != want[name] || name == "file" && part.FileName() != `a"b.txt` {
						t.Errorf("part %v data %q error %v", part.Header, data, err)
					}
				}
				if _, err := reader.NextPart(); err != io.EOF {
					t.Errorf("multipart ending %v", err)
				}
				_, _ = io.WriteString(w, "{}")
			})
			s := fileService(t, k)
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			if err := form.WriteField("purpose", "batch"); err != nil {
				t.Fatal(err)
			}
			for _, data := range tc.files {
				part, err := form.CreateFormFile("file", `a"b.txt`)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(part, data); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/files", &body)
			r.Header.Set("Content-Type", form.FormDataContentType())
			w := deadlineRecorder{httptest.NewRecorder()}
			parsed, e := s.ParseMultipartForm(w, r, "key", 4, 1)
			if tc.status != 200 {
				if e == nil || e.Status != tc.status || s.spool.UsedBytes() != 0 {
					t.Fatalf("files %v failure %v used %d", tc.files, e, s.spool.UsedBytes())
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			file := parsed.TakeSingleFile("file")
			purpose := parsed.Required("purpose")
			if file == nil || parsed.Err() != nil {
				t.Fatalf("multipart fields %v", parsed.Err())
			}
			x := k.Entry.SessionCall(w, r, wire.File, "unary")
			resp, failure := s.UploadMultipart(t.Context(), x, pin, pin.Provider.Endpoint+"/files", purpose, map[string]string{"tag": "daily"}, file, tc.first)
			parsed.Cleanup()
			if failure != nil {
				t.Fatal(failure)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.status || s.spool.UsedBytes() != 0 {
				t.Fatalf("uploaded status %d used %d", resp.StatusCode, s.spool.UsedBytes())
			}
		})
	}
}

func TestPinnedResourceFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body   string
		status, want int
		code         string
	}{
		{"missing", `{"error":{"code":"remote","message":"private"}}`, 404, 404, "file_not_found"},
		{"refused", `{"error":{"code":"rejected","message":"invalid provider-secret","type":"invalid_request_error"}}`, 400, 400, "rejected"},
		{"unreadable", strings.Repeat("x", 4097), 200, 502, "upstream_error"},
		{"unstructured", "private", 500, 502, "upstream_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, pin := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			s := fileService(t, k)
			x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest("GET", "/files/local", nil), wire.File, "unary")
			body, _, e := s.ReadPinnedResource(t.Context(), x, pin, PinnedResourceRequest{
				Path: "files/remote", Method: "GET", ReadMessage: "file unreadable",
				NotFound: func() *fault.Error { return fault.NotFoundError("file_not_found", "no local file") },
			})
			if len(body) != 0 || e == nil || e.Status != tc.want || e.Code != tc.code || strings.Contains(e.Message, "private") || strings.Contains(e.Message, "provider-secret") {
				t.Fatalf("body %s failure %v", body, e)
			}
			if tc.status == 200 && e.Message != "file unreadable" {
				t.Fatalf("lost resource-specific error %v", e)
			}
		})
	}
}
