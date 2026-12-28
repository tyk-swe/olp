package openai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
}

func newDeadlineRecorder() deadlineRecorder {
	return deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

type guardrailDownloadFixture struct {
	surface   surface
	pin       *kernel.Pin
	route     *routing.Route
	authority authority.Authority
	hits      *atomic.Int64
}

func newGuardrailDownloadFixture(t *testing.T, providerKind, profileID string, action guardrail.Action, handler http.Handler) guardrailDownloadFixture {
	t.Helper()
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)

	spool, err := staging.NewSpool(t.TempDir(), 32<<20, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	const model = "test-model"
	credential, version := uuid.NewString(), 1
	endpoint := upstream.URL + "/v1"
	if providerKind == "gemini" {
		endpoint = upstream.URL + "/v1beta"
	}
	provider := routing.Provider{
		ID: uuid.NewString(), Name: "pinned", Enabled: true, ActiveCredential: &credential, RevisionID: uuid.NewString(),
		Identity:     config.Identity[string]{Kind: connectors.Kind(providerKind), ProfileID: profileID, ProfileRevision: "1", Endpoint: endpoint, AuthMode: "api_key"},
		Capabilities: []routing.Capability{{Model: model, Operation: "batch", Surface: "openai", Mode: "unary"}},
		Slots:        []routing.Slot{{ID: uuid.NewString(), Name: "default", Enabled: true, Weight: 1, CredentialID: &credential, CredentialVersion: &version}},
	}
	projectID := "proj-1"
	routeID := uuid.NewString()
	target := routing.Target{ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: model, Weight: 1, Timeout: 2000, RoutingID: uuid.NewString()}
	route := routing.Route{
		ID:             routeID,
		ProjectID:      &projectID,
		Slug:           "batch-route",
		RevisionID:     uuid.NewString(),
		RoutingID:      routeID,
		OverallTimeout: 5000,
		MaxAttempts:    1,
		Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
		Operations:     []string{"batch"},
		Targets:        []routing.Target{target},
	}
	var registry *guardrails.Registry
	if action != "" {
		registry = &guardrails.Registry{
			Definitions: map[string]guardrails.Revision{
				"rev-out": {
					ID:            "rev-out",
					GuardrailID:   "kw-out",
					ProjectID:     projectID,
					Type:          "builtin.keywords",
					Configuration: json.RawMessage(`{"words":["secret"]}`),
					TimeoutMS:     1000,
					OnError:       guardrail.FailClosed,
				},
			},
			Policies: map[string]guardrails.PolicyRevision{
				"pol-out": {
					ID:        "pol-out",
					ProjectID: projectID,
					Entries: []guardrails.Entry{
						{RevisionID: "rev-out", GuardrailID: "kw-out", Phase: guardrail.Output, Action: action},
					},
				},
			},
			Attachments: []guardrails.Attachment{
				{ID: uuid.NewString(), Scope: guardrail.RouteScope, ScopeID: route.ID, PolicyRevisionID: "pol-out"},
			},
		}
	}
	published, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{provider.ID: provider},
		Routes:     map[string]routing.Route{route.Slug: route},
		Guardrails: registry,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := kernel.Options{
		Runtime: publishedRuntime{published: published},
		Egress:  &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}},
		Log:     slog.New(slog.DiscardHandler),
		Sink:    make(envelopes, 4),
		Getenv:  func(string) string { return "" },
	}
	server := kernel.New(deps, kernel.Config{MaxResponseBytes: 16 << 20})
	return guardrailDownloadFixture{
		surface: surface{
			kernel: Dependencies{
				Entry: server.Entry, CheckRouteFidelity: server.Plan.CheckRouteFidelity,
				Settle: server.Settle, Limits: server.Services.UnboundedPinLimits, Retained: server.Retained,
				Egress: server.Services.Egress, Refs: server.Settle.Refs,
				Digester: server.Services.Digester, Runtime: server.Entry.Runtime, Log: server.Services.Log,
			},
			pinned: resourcehttp.New(resourcehttp.Dependencies{
				Entry: server.Entry, Settle: server.Settle, Retained: server.Retained,
				Log: server.Services.Log,
			}, spool, nil),
			spool: spool,
		},
		pin:       &kernel.Pin{Binding: pinned.Binding{Provider: provider, Target: target, Model: target.ProviderModel, Slot: provider.Slots[0]}},
		route:     &route,
		authority: authority.Authority{ID: "key-1"},
		hits:      &hits,
	}
}

func TestBatchFileRolePersistenceAndRefresh(t *testing.T) {
	t.Parallel()

	t.Run("uploadedFileMetadata records input role across adapters", func(t *testing.T) {
		t.Parallel()
		baseMeta, _, _ := retainedFileMetadata([]byte(`{"id":"file_1","purpose":"batch","filename":"in.jsonl"}`), "gpt-4o")
		for _, tc := range []struct {
			name     string
			adapter  connectors.BatchAdapter
			manifest batch.Manifest
			body     []byte
		}{
			{"openai native", connectors.BatchOpenAI, batch.Manifest{Adapter: connectors.BatchOpenAI, Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, []byte(`{"id":"file_1","purpose":"batch"}`)},
			{"azure default", connectors.BatchAdapter(""), batch.Manifest{}, []byte(`{"id":"file_1","purpose":"batch"}`)},
			{"together", connectors.BatchTogether, batch.Manifest{Adapter: connectors.BatchTogether, Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, []byte(`{"id":"file_1","purpose":"batch-api"}`)},
			{"mistral", connectors.BatchMistral, batch.Manifest{Adapter: connectors.BatchMistral, Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, []byte(`{"id":"file_1","purpose":"batch"}`)},
			{"gemini managed", connectors.BatchGeminiManaged, batch.Manifest{Adapter: connectors.BatchGeminiManaged, Endpoint: "/v1/chat/completions", LineCount: 1, ManifestDigest: "abc"}, []byte(`{"file":{"name":"files/in1","displayName":"in.jsonl"}}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				encoded, err := uploadedFileMetadata(baseMeta, tc.body, tc.adapter, tc.manifest, nil)
				if err != nil {
					t.Fatalf("uploadedFileMetadata error: %v", err)
				}
				got := storedFileRole(&resources.Resource{Metadata: encoded})
				if got != "input" {
					t.Fatalf("role = %q, want input (metadata=%s)", got, encoded)
				}
			})
		}
	})

	t.Run("resultFileMetadata records role for all adapters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			owner *resources.Resource
			role  string
		}{
			{"openai output", &resources.Resource{Kind: resources.KindBatch, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o"}`)}, "output"},
			{"openai error", &resources.Resource{Kind: resources.KindBatch, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o"}`)}, "error"},
			{"strict output", &resources.Resource{Kind: resources.KindStrictBatch, Metadata: pinned.DurableMetadata("gpt-4o")}, "output"},
			{"strict error", &resources.Resource{Kind: resources.KindStrictBatch, Metadata: pinned.DurableMetadata("gpt-4o")}, "error"},
			{"together output", &resources.Resource{Kind: resources.KindBatch, Metadata: json.RawMessage(`{"upstream_model":"m","adapter":"together"}`)}, "output"},
			{"mistral error", &resources.Resource{Kind: resources.KindBatch, Metadata: json.RawMessage(`{"upstream_model":"m","adapter":"mistral"}`)}, "error"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				encoded, err := resultFileMetadata(tc.owner, tc.role)
				if err != nil {
					t.Fatalf("resultFileMetadata error: %v", err)
				}
				got := storedFileRole(&resources.Resource{Metadata: encoded})
				if got != tc.role {
					t.Fatalf("role = %q, want %q (metadata=%s)", got, tc.role, encoded)
				}
			})
		}
	})

	t.Run("refreshedFileMetadata preserves role for OpenAI, strict, and managed files", func(t *testing.T) {
		t.Parallel()
		upstreamBody := []byte(`{"id":"file_1","object":"file","purpose":"batch_output","filename":"out.jsonl","status":"processed"}`)
		for _, tc := range []struct {
			name    string
			res     *resources.Resource
			adapter connectors.BatchAdapter
			body    []byte
			want    string
		}{
			{
				name:    "openai non-managed output",
				res:     &resources.Resource{Kind: resources.KindFile, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o","role":"output"}`)},
				adapter: connectors.BatchOpenAI,
				body:    upstreamBody,
				want:    "output",
			},
			{
				name:    "openai non-managed input",
				res:     &resources.Resource{Kind: resources.KindFile, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o","role":"input","batch_manifest":{"adapter":"openai"}}`)},
				adapter: connectors.BatchOpenAI,
				body:    upstreamBody,
				want:    "input",
			},
			{
				name:    "strict output",
				res:     &resources.Resource{Kind: resources.KindStrictFile, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o","role":"output"}`)},
				adapter: connectors.BatchOpenAI,
				body:    upstreamBody,
				want:    "output",
			},
			{
				name:    "strict error",
				res:     &resources.Resource{Kind: resources.KindStrictFile, Metadata: json.RawMessage(`{"upstream_model":"gpt-4o","role":"error"}`)},
				adapter: connectors.BatchOpenAI,
				body:    upstreamBody,
				want:    "error",
			},
			{
				name:    "mistral managed output",
				res:     &resources.Resource{Kind: resources.KindFile, Metadata: json.RawMessage(`{"adapter":"mistral","upstream_model":"m","role":"output"}`)},
				adapter: connectors.BatchMistral,
				body:    upstreamBody,
				want:    "output",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				refreshed, err := refreshedFileMetadata(tc.res, tc.body, tc.adapter)
				if err != nil {
					t.Fatalf("refreshedFileMetadata error: %v", err)
				}
				got := storedFileRole(&resources.Resource{Metadata: refreshed.Metadata})
				if got != tc.want {
					t.Fatalf("role = %q, want %q (metadata=%s)", got, tc.want, refreshed.Metadata)
				}
			})
		}
	})
}

func TestIsBatchOutputFileLegacyAndRoleGating(t *testing.T) {
	t.Parallel()
	var s surface
	parentID := uuid.New()

	cases := []struct {
		name string
		res  *resources.Resource
		want bool
	}{
		{"retained vision file", &resources.Resource{Metadata: json.RawMessage(`{"file_operation":"generation","purpose":"vision"}`)}, false},
		{"retained assistants file", &resources.Resource{Metadata: json.RawMessage(`{"file_operation":"vector_store","purpose":"assistants"}`)}, false},
		{"retained fine_tuning file", &resources.Resource{Metadata: json.RawMessage(`{"file_operation":"fine_tuning","purpose":"fine-tune"}`)}, false},
		{"retained eval file", &resources.Resource{Metadata: json.RawMessage(`{"file_operation":"eval","purpose":"evals"}`)}, false},
		{"explicit input role", &resources.Resource{Metadata: json.RawMessage(`{"role":"input"}`)}, false},
		{"explicit error role", &resources.Resource{ParentID: &parentID, Metadata: json.RawMessage(`{"role":"error"}`)}, false},
		{"explicit output role", &resources.Resource{ParentID: &parentID, Metadata: json.RawMessage(`{"role":"output"}`)}, true},
		{"legacy input without parent", &resources.Resource{Metadata: json.RawMessage(`{"upstream_model":"gpt-4o"}`)}, false},
		{"legacy child with batch_error purpose", &resources.Resource{ParentID: &parentID, Metadata: json.RawMessage(`{"purpose":"batch_error"}`)}, false},
		{"legacy child with batch_output purpose", &resources.Resource{ParentID: &parentID, Metadata: json.RawMessage(`{"purpose":"batch_output"}`)}, true},
		{"legacy child with #error suffix", &resources.Resource{ParentID: &parentID, UpstreamID: "files/res#error", Metadata: json.RawMessage(`{}`)}, false},
		{"legacy child with #output suffix", &resources.Resource{ParentID: &parentID, UpstreamID: "files/res#output", Metadata: json.RawMessage(`{}`)}, true},
		{"legacy child without purpose defaults to scan", &resources.Resource{ParentID: &parentID, UpstreamID: "file_out", Metadata: json.RawMessage(`{"upstream_model":"gpt-4o"}`)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := s.isBatchOutputFile(t.Context(), tc.res); got != tc.want {
				t.Fatalf("isBatchOutputFile = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFileContentBinaryAndNonOutputBypassGuardrails(t *testing.T) {
	t.Parallel()

	// Binary payload strictly larger than batches.MaxLineBytes with zero newline bytes.
	binaryPayload := bytes.Repeat([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x1A, 0x00, 0xFF}, batches.MaxLineBytes/8+64)
	if bytes.Contains(binaryPayload, []byte{'\n'}) {
		t.Fatal("test fixture must not contain newline bytes")
	}

	t.Run("binary vision and assistants files bypass JSONL scanner and preserve Content-Type", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			metadata    string
			contentType string
		}{
			{"vision png", `{"file_operation":"generation","purpose":"vision"}`, "image/png"},
			{"assistants pdf", `{"file_operation":"vector_store","purpose":"assistants"}`, "application/pdf"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newGuardrailDownloadFixture(t, "openai_compatible", "compatible-chat", guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", tc.contentType)
					_, _ = w.Write(binaryPayload)
				}))
				w := newDeadlineRecorder()
				req := httptest.NewRequest(http.MethodGet, "/v1/files/file_bin/content", nil)
				x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
				res := &resources.Resource{Kind: resources.KindFile, RouteSlug: f.route.Slug, UpstreamID: "file_bin", Metadata: json.RawMessage(tc.metadata)}
				if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, res, f.pin, f.route); err != nil {
					t.Fatalf("serveFileContent failed: %v", err)
				}
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
				if got := w.Header().Get("Content-Type"); got != tc.contentType {
					t.Fatalf("Content-Type = %q, want %q", got, tc.contentType)
				}
				if !bytes.Equal(w.Body.Bytes(), binaryPayload) {
					t.Fatalf("body bytes mismatch: got %d bytes, want %d bytes", w.Body.Len(), len(binaryPayload))
				}
			})
		}
	})

	t.Run("strict batch input and error files bypass output guardrails and preserve SHA-256", func(t *testing.T) {
		t.Parallel()
		raw := []byte("  {\"custom_id\":\"req-1\",\"response\":{\"status_code\":200,\"body\":{\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"contains secret\"}}]}}}  \r\n\r\n")
		wantDigest := sha256Hex(raw)
		for _, role := range []string{"input", "error"} {
			t.Run("role="+role, func(t *testing.T) {
				t.Parallel()
				f := newGuardrailDownloadFixture(t, "openai_compatible", "compatible-chat", guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/plain")
					_, _ = w.Write(raw)
				}))
				w := newDeadlineRecorder()
				req := httptest.NewRequest(http.MethodGet, "/v1/files/file_strict/content", nil)
				x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
				meta, _ := metadataWithRole(pinned.DurableMetadata("test-model"), role)
				res := &resources.Resource{Kind: resources.KindStrictFile, RouteSlug: f.route.Slug, UpstreamID: "file_strict", Metadata: meta}
				if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, res, f.pin, f.route); err != nil {
					t.Fatalf("serveFileContent failed: %v", err)
				}
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
				if !bytes.Equal(w.Body.Bytes(), raw) {
					t.Fatalf("body modified: got %q, want %q", w.Body.String(), string(raw))
				}
				if got := w.Header().Get("Content-Type"); got != "text/plain" {
					t.Fatalf("Content-Type = %q, want text/plain", got)
				}
				if got := w.Header().Get("X-OLP-Content-SHA256"); got != wantDigest {
					t.Fatalf("X-OLP-Content-SHA256 = %q, want %q", got, wantDigest)
				}
			})
		}
	})
}

func TestFileContentBatchOutputGuardrailsIntegrityAndActions(t *testing.T) {
	t.Parallel()

	t.Run("unmodified strict batch output preserves exact raw bytes, Content-Type, and SHA-256", func(t *testing.T) {
		t.Parallel()
		// Deliberately includes leading spaces, CRLF, and blank line so rewriting would alter bytes & SHA-256.
		raw := []byte("  {\"custom_id\":\"req-1\",\"response\":{\"status_code\":200,\"body\":{\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"all clear\"}}]}}}  \r\n\r\n")
		wantDigest := sha256Hex(raw)
		f := newGuardrailDownloadFixture(t, "openai_compatible", "compatible-chat", guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write(raw)
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		meta, _ := metadataWithRole(pinned.DurableMetadata("test-model"), "output")
		res := &resources.Resource{Kind: resources.KindStrictFile, RouteSlug: f.route.Slug, UpstreamID: "file_out", Metadata: meta}
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, res, f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed: %v", err)
		}
		if !bytes.Equal(w.Body.Bytes(), raw) {
			t.Fatalf("body altered: got %q, want %q", w.Body.String(), string(raw))
		}
		if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", got)
		}
		if got := w.Header().Get("X-OLP-Content-SHA256"); got != wantDigest {
			t.Fatalf("X-OLP-Content-SHA256 = %q, want %q", got, wantDigest)
		}
	})

	t.Run("modified strict batch output preserves Content-Type and updates SHA-256 to delivered bytes", func(t *testing.T) {
		t.Parallel()
		raw := []byte(
			`{"custom_id":"req-1","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"safe text"}}]}}}` + "\n" +
				`{"custom_id":"req-2","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"my secret text"}}]}}}` + "\n",
		)
		f := newGuardrailDownloadFixture(t, "openai_compatible", "compatible-chat", guardrail.Redact, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(raw)
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		meta, _ := metadataWithRole(pinned.DurableMetadata("test-model"), "output")
		res := &resources.Resource{Kind: resources.KindStrictFile, RouteSlug: f.route.Slug, UpstreamID: "file_out", Metadata: meta}
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, res, f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed: %v", err)
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("expected secret to be redacted, got %s", w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != "text/plain" {
			t.Fatalf("Content-Type = %q, want text/plain", got)
		}
		wantDigest := sha256Hex(w.Body.Bytes())
		if got := w.Header().Get("X-OLP-Content-SHA256"); got != wantDigest {
			t.Fatalf("X-OLP-Content-SHA256 = %q, want %q", got, wantDigest)
		}
		if wantDigest == sha256Hex(raw) {
			t.Fatal("expected modified output digest to differ from raw upstream digest")
		}
	})

	t.Run("invalid X-OLP-Batch-Guardrail-Action returns 400 before upstream fetch on OpenAI and Gemini", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			providerKind string
			profileID    string
			res          *resources.Resource
		}{
			{
				name:         "openai batch output",
				providerKind: "openai_compatible",
				profileID:    "compatible-chat",
				res:          &resources.Resource{Kind: resources.KindFile, RouteSlug: "batch-route", UpstreamID: "file_out", Metadata: json.RawMessage(`{"upstream_model":"test-model","role":"output"}`)},
			},
			{
				name:         "gemini managed batch output",
				providerKind: "gemini",
				profileID:    "gemini-generation",
				res: &resources.Resource{
					Kind:       resources.KindFile,
					RouteSlug:  "batch-route",
					UpstreamID: "files/gemout#output",
					Metadata:   kernel.MustJSON(batch.FileRecord{Manifest: batch.Manifest{Adapter: connectors.BatchGeminiManaged}, Role: "output", ResponsesFile: "files/gemout"}),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f := newGuardrailDownloadFixture(t, tc.providerKind, tc.profileID, guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				w := newDeadlineRecorder()
				req := httptest.NewRequest(http.MethodGet, "/v1/files/file_1/content", nil)
				req.Header.Set(batch.HeaderBatchGuardrailAction, "unknown_action")
				x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
				err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, tc.res, f.pin, f.route)
				if err == nil || err.Status != http.StatusBadRequest || err.Code != "invalid_request" {
					t.Fatalf("err = %+v, want 400 invalid_request", err)
				}
				if hits := f.hits.Load(); hits != 0 {
					t.Fatalf("upstream hit %d times, want 0", hits)
				}
			})
		}
	})
}

func TestGeminiManagedBatchOutputGuardrails(t *testing.T) {
	t.Parallel()

	geminiResults := strings.Join([]string{
		`{"key":"req-1","response":{"candidates":[{"content":{"role":"model","parts":[{"text":"safe response"}]},"finishReason":"STOP"}]}}`,
		`{"key":"req-2","response":{"candidates":[{"content":{"role":"model","parts":[{"text":"leaked secret value"}]},"finishReason":"STOP"}]}}`,
	}, "\n") + "\n"

	geminiOutputRes := func() *resources.Resource {
		return &resources.Resource{
			Kind:       resources.KindFile,
			RouteSlug:  "batch-route",
			UpstreamID: "files/gemout#output",
			Metadata: kernel.MustJSON(batch.FileRecord{
				Manifest:      batch.Manifest{Adapter: connectors.BatchGeminiManaged},
				UpstreamModel: "test-model",
				Role:          "output",
				ResponsesFile: "files/gemout",
			}),
		}
	}

	t.Run("block_batch blocks violating Gemini managed output", func(t *testing.T) {
		t.Parallel()
		f := newGuardrailDownloadFixture(t, "gemini", "gemini-generation", guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(geminiResults))
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_gem/content", nil)
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, geminiOutputRes(), f.pin, f.route)
		if err == nil || err.Code != "guardrail_blocked" {
			t.Fatalf("err = %+v, want guardrail_blocked", err)
		}
	})

	t.Run("drop_line omits violating Gemini managed line when policy floor allows", func(t *testing.T) {
		t.Parallel()
		f := newGuardrailDownloadFixture(t, "gemini", "gemini-generation", guardrail.Redact, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(geminiResults))
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_gem/content", nil)
		req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionDropLine))
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, geminiOutputRes(), f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed: %v", err)
		}
		body := w.Body.String()
		if !strings.Contains(body, `"req-1"`) || strings.Contains(body, `"req-2"`) || strings.Contains(body, "secret") {
			t.Fatalf("unexpected drop_line output: %s", body)
		}
	})

	t.Run("redact_line redacts violating Gemini managed line", func(t *testing.T) {
		t.Parallel()
		f := newGuardrailDownloadFixture(t, "gemini", "gemini-generation", guardrail.Redact, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(geminiResults))
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_gem/content", nil)
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, geminiOutputRes(), f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed: %v", err)
		}
		body := w.Body.String()
		if !strings.Contains(body, `"req-1"`) || !strings.Contains(body, `"req-2"`) || strings.Contains(body, "secret") {
			t.Fatalf("unexpected redact_line output: %s", body)
		}
	})

	t.Run("monitor delivers translated Gemini managed output unchanged when policy floor is monitor", func(t *testing.T) {
		t.Parallel()
		f := newGuardrailDownloadFixture(t, "gemini", "gemini-generation", guardrail.Annotate, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(geminiResults))
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_gem/content", nil)
		req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionMonitor))
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, geminiOutputRes(), f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed: %v", err)
		}
		body := w.Body.String()
		if !strings.Contains(body, `"req-1"`) || !strings.Contains(body, `"req-2"`) || !strings.Contains(body, "secret") {
			t.Fatalf("unexpected monitor output: %s", body)
		}
	})

	t.Run("policy floor rejects downgrades before upstream fetch and allows stricter overrides on OpenAI and Gemini", func(t *testing.T) {
		t.Parallel()

		openaiResults := strings.Join([]string{
			`{"custom_id":"req-1","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"safe response"}}]}}}`,
			`{"custom_id":"req-2","response":{"status_code":200,"body":{"choices":[{"message":{"role":"assistant","content":"leaked secret value"}}]}}}`,
		}, "\n") + "\n"

		providers := []struct {
			name         string
			providerKind string
			profileID    string
			body         string
			res          func() *resources.Resource
		}{
			{
				name:         "openai",
				providerKind: "openai_compatible",
				profileID:    "compatible-chat",
				body:         openaiResults,
				res: func() *resources.Resource {
					return &resources.Resource{
						Kind:       resources.KindFile,
						RouteSlug:  "batch-route",
						UpstreamID: "file_out",
						Metadata:   json.RawMessage(`{"upstream_model":"test-model","role":"output"}`),
					}
				},
			},
			{
				name:         "gemini",
				providerKind: "gemini",
				profileID:    "gemini-generation",
				body:         geminiResults,
				res:          geminiOutputRes,
			},
		}

		downgradeCases := []struct {
			name         string
			policyAction guardrail.Action
			headerAction batch.GuardrailAction
		}{
			{"monitor against block", guardrail.Block, batch.GuardrailActionMonitor},
			{"redact_line against block", guardrail.Block, batch.GuardrailActionRedactLine},
			{"drop_line against block", guardrail.Block, batch.GuardrailActionDropLine},
			{"monitor against redact", guardrail.Redact, batch.GuardrailActionMonitor},
		}

		for _, prov := range providers {
			for _, tc := range downgradeCases {
				t.Run(prov.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					f := newGuardrailDownloadFixture(t, prov.providerKind, prov.profileID, tc.policyAction, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte(prov.body))
					}))
					w := newDeadlineRecorder()
					req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
					req.Header.Set(batch.HeaderBatchGuardrailAction, string(tc.headerAction))
					x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
					err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, prov.res(), f.pin, f.route)
					if err == nil || err.Status != http.StatusBadRequest || err.Code != "guardrail_action_downgrade_forbidden" {
						t.Fatalf("err = %+v, want 400 guardrail_action_downgrade_forbidden", err)
					}
					if hits := f.hits.Load(); hits != 0 {
						t.Fatalf("upstream hit %d times, want 0", hits)
					}
					if strings.Contains(w.Body.String(), "secret") {
						t.Fatalf("blocked token leaked in response body: %s", w.Body.String())
					}
				})
			}

			t.Run(prov.name+"/block_batch stricter override against redact blocks output", func(t *testing.T) {
				t.Parallel()
				f := newGuardrailDownloadFixture(t, prov.providerKind, prov.profileID, guardrail.Redact, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(prov.body))
				}))
				w := newDeadlineRecorder()
				req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
				req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionBlockBatch))
				x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
				err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, prov.res(), f.pin, f.route)
				if err == nil || err.Code != "guardrail_blocked" {
					t.Fatalf("err = %+v, want guardrail_blocked", err)
				}
				if strings.Contains(w.Body.String(), "secret") {
					t.Fatalf("secret leaked in response body: %s", w.Body.String())
				}
			})

			t.Run(prov.name+"/block_batch stricter override against annotate succeeds", func(t *testing.T) {
				t.Parallel()
				f := newGuardrailDownloadFixture(t, prov.providerKind, prov.profileID, guardrail.Annotate, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(prov.body))
				}))
				w := newDeadlineRecorder()
				req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
				req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionBlockBatch))
				x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
				if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, prov.res(), f.pin, f.route); err != nil {
					t.Fatalf("serveFileContent failed: %+v", err)
				}
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
			})

			t.Run(prov.name+"/no guardrail engine allows monitor and block_batch", func(t *testing.T) {
				t.Parallel()
				for _, hdr := range []batch.GuardrailAction{batch.GuardrailActionMonitor, batch.GuardrailActionBlockBatch} {
					f := newGuardrailDownloadFixture(t, prov.providerKind, prov.profileID, "", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte(prov.body))
					}))
					w := newDeadlineRecorder()
					req := httptest.NewRequest(http.MethodGet, "/v1/files/file_out/content", nil)
					req.Header.Set(batch.HeaderBatchGuardrailAction, string(hdr))
					x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
					if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, prov.res(), f.pin, f.route); err != nil {
						t.Fatalf("header=%q serveFileContent failed: %+v", hdr, err)
					}
					if w.Code != http.StatusOK {
						t.Fatalf("header=%q status = %d, want 200", hdr, w.Code)
					}
				}
			})
		}
	})

	t.Run("gemini error role bypasses output guardrails", func(t *testing.T) {
		t.Parallel()
		geminiErrorStream := `{"key":"req-err","error":{"code":3,"message":"contains secret"}}` + "\n"
		f := newGuardrailDownloadFixture(t, "gemini", "gemini-generation", guardrail.Block, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(geminiErrorStream))
		}))
		w := newDeadlineRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/files/file_gem_err/content", nil)
		x := f.surface.kernel.Entry.SessionCall(w, req, wire.File, "unary")
		errRes := &resources.Resource{
			Kind:       resources.KindFile,
			RouteSlug:  "batch-route",
			UpstreamID: "files/gemout#error",
			Metadata: kernel.MustJSON(batch.FileRecord{
				Manifest:      batch.Manifest{Adapter: connectors.BatchGeminiManaged},
				UpstreamModel: "test-model",
				Role:          "error",
				ResponsesFile: "files/gemout",
			}),
		}
		if err := f.surface.serveFileContent(t.Context(), w, req, x, f.authority, errRes, f.pin, f.route); err != nil {
			t.Fatalf("serveFileContent failed for gemini error file: %v", err)
		}
		if !strings.Contains(w.Body.String(), "req-err") {
			t.Fatalf("unexpected gemini error output: %s", w.Body.String())
		}
	})
}
