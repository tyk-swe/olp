package openai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type batchUploadHarness struct {
	surface  surface
	entry    *kernel.Admission
	spool    *staging.Spool
	spoolDir string
	route    routing.Route
	pin      *kernel.Pin
	auth     keyauthority.Authority
	upstream *atomic.Int32
}

func newBatchUploadHarness(t testing.TB, fidelity string, guardrailAction guardrail.Action) batchUploadHarness {
	return newBatchUploadHarnessWithSlot(t, fidelity, guardrailAction, true, nil)
}

func newBatchUploadHarnessWithSlot(t testing.TB, fidelity string, guardrailAction guardrail.Action, slotEnabled bool, maxConcurrency *int64) batchUploadHarness {
	t.Helper()
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"file_upstream","object":"file","bytes":1,"created_at":1,"filename":"batch.jsonl","purpose":"batch"}`))
	}))
	t.Cleanup(upstream.Close)

	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	projectID := uuid.NewString()
	const model = "gpt-4o"
	const slug = "batch-guardrail-route"

	provider := routing.Provider{
		ID:               providerID,
		Name:             "openai-test",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "azure_openai",
			ProfileID:       "azure-v1-chat",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        upstream.URL + "/openai/v1",
			AuthMode:        "api_key",
		},
		Capabilities: []routing.Capability{
			{Model: model, Operation: "batch", Surface: "openai", Mode: "unary"},
			{Model: model, Operation: "generation", Surface: "openai", Mode: "unary"},
		},
		Slots: []routing.Slot{{
			ID:                uuid.NewString(),
			Name:              "default",
			Enabled:           slotEnabled,
			Weight:            1,
			CredentialID:      &cred,
			CredentialVersion: &ver,
			MaxConcurrency:    maxConcurrency,
		}},
	}
	route := routing.Route{
		ID:             routeID,
		Slug:           slug,
		ProjectID:      &projectID,
		Operations:     []string{"batch", "generation"},
		OverallTimeout: 5000,
		MaxAttempts:    1,
		RoutingID:      routeID,
		RevisionID:     uuid.NewString(),
		Fidelity:       routing.RouteFidelity{Mode: fidelity},
		Targets: []routing.Target{{
			ID:            targetID,
			RoutingID:     targetID,
			ProviderID:    providerID,
			ProviderModel: model,
			Weight:        100,
			Timeout:       5000,
		}},
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{providerID: provider},
		Routes:     map[string]routing.Route{slug: route},
		Guardrails: &guardrails.Registry{
			Definitions: map[string]guardrails.Revision{
				"rev-keywords": {
					ID:            "rev-keywords",
					GuardrailID:   "check-keywords",
					ProjectID:     projectID,
					Type:          "builtin.keywords",
					Configuration: json.RawMessage(`{"words":["secret"]}`),
					TimeoutMS:     1000,
					OnError:       guardrail.FailClosed,
				},
			},
			Policies: map[string]guardrails.PolicyRevision{
				"pol-input": {
					ID:        "pol-input",
					ProjectID: projectID,
					Entries: []guardrails.Entry{{
						RevisionID:  "rev-keywords",
						GuardrailID: "check-keywords",
						Phase:       guardrail.Input,
						Action:      guardrailAction,
					}},
				},
			},
			Attachments: []guardrails.Attachment{{
				ID:               uuid.NewString(),
				Scope:            guardrail.RouteScope,
				ScopeID:          routeID,
				PolicyRevisionID: "pol-input",
			}},
		},
	}
	published, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.DiscardHandler)
	spoolDir := t.TempDir()
	spool, err := staging.NewSpool(spoolDir, staging.MinCapacityBytes, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })

	server := kernel.New(kernel.Options{
		Runtime: publishedRuntime{published: published},
		Egress:  &egress.Policy{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, PlainHTTPHosts: []string{"127.0.0.1"}},
		Log:     log,
		Sink:    make(envelopes, 4),
		Getenv:  func(string) string { return "" },
	}, kernel.Config{MaxBodyBytes: 64 << 10, MaxResponseBytes: 64 << 10})

	s := surface{
		kernel: Dependencies{
			Entry:              server.Entry,
			CheckRouteFidelity: server.Plan.CheckRouteFidelity,
			Settle:             server.Settle,
			Limits:             server.Services.UnboundedPinLimits,
			Retained:           server.Retained,
			Egress:             server.Services.Egress,
			Refs:               server.Settle.Refs,
			Digester:           server.Services.Digester,
			Runtime:            server.Entry.Runtime,
			Log:                log,
		},
		pinned: resourcehttp.New(resourcehttp.Dependencies{
			Entry:    server.Entry,
			Settle:   server.Settle,
			Retained: server.Retained,
			Log:      log,
		}, spool, nil),
		spool:      spool,
		contracts:  resources.NewContractStore(nil, "test-install", &secrets.KeyRing{}),
		lineDigest: func(id string) ([]byte, bool) { return []byte(id), true },
	}

	auth := keyauthority.Authority{
		ID: uuid.NewString(),
		Policy: keyauthority.KeyPolicy{
			Scopes:             []string{"inference"},
			AllowedRoutes:      []string{slug},
			AllowProviderState: true,
		},
	}

	pin := &kernel.Pin{
		Binding: pinned.Binding{
			Provider: provider,
			Target:   route.Targets[0],
			Model:    model,
			Slot:     provider.Slots[0],
		},
	}

	return batchUploadHarness{
		surface:  s,
		entry:    server.Entry,
		spool:    spool,
		spoolDir: spoolDir,
		route:    route,
		pin:      pin,
		auth:     auth,
		upstream: &upstreamCalls,
	}
}

func stageBatchForm(t *testing.T, spool *staging.Spool, body string) (*staging.Form, uploadFields) {
	t.Helper()
	const limit = 64 << 10
	artifact, err := spool.Put(t.Context(), staging.Upload{
		Filename:      "batch.jsonl",
		ContentType:   "text/plain",
		MaximumLength: limit,
		Body:          strings.NewReader(body),
	})
	if err != nil {
		t.Fatal(err)
	}
	part := staging.Part{
		Handle:      artifact.Handle,
		Digest:      artifact.Digest,
		Filename:    "batch.jsonl",
		ContentType: artifact.ContentType,
		Size:        artifact.ContentLength,
		Limit:       limit,
	}
	form := staging.FormOf([]staging.Field{
		{Name: "purpose", Value: staging.Text("batch")},
		{Name: "file", Value: part},
	}, false)
	fields, e := readUploadFields(form)
	if e != nil {
		t.Fatalf("readUploadFields failed: %+v", e)
	}
	return form, fields
}

func countSpoolFiles(t *testing.T, dir string) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			count++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStrictBatchUploadGuardrailsReconcilesSourceAndAsset(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}}`,
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"contains secret token"}]}}`,
	}, "\n") + "\n"

	cases := []struct {
		name            string
		guardrailAction guardrail.Action
		headerAction    batch.GuardrailAction
		wantDropped     int64
		wantItems       int
		wantContains    []string
		wantAbsent      []string
	}{
		{
			name:            "drop_line",
			guardrailAction: guardrail.Annotate,
			headerAction:    batch.GuardrailActionDropLine,
			wantDropped:     1,
			wantItems:       1,
			wantContains:    []string{"req-1"},
			wantAbsent:      []string{"req-2", "secret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBatchUploadHarness(t, routing.FidelityStrict, tc.guardrailAction)
			form, fields := stageBatchForm(t, h.spool, input)
			original := fields.file

			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			req.Header.Set(batch.HeaderBatchGuardrailAction, string(tc.headerAction))

			x := h.entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			form.Disarm()
			defer h.surface.unstage(original, "original cleanup failed")

			engine := x.Snapshot().GuardrailEngine(route.Slug, h.auth.ID)
			prepared, e := h.surface.prepareBatchUpload(t.Context(), x, &route, h.pin, connectors.BatchOpenAI, fields, engine, tc.headerAction)
			if e != nil {
				t.Fatalf("prepareBatchUpload failed: %+v", e)
			}
			if prepared.sending.file == original {
				t.Fatal("expected guardrail scan to produce a rewritten spool part")
			}
			updatedFields := fields
			updatedFields.file = prepared.sending.file
			defer h.surface.unstage(updatedFields.file, "scanned cleanup failed")
			updatedSource, e := readStrictUploadSource(x, req, form, updatedFields)
			if e != nil {
				t.Fatalf("readStrictUploadSource failed: %+v", e)
			}

			summary := prepared.guardrailSummary
			if summary == nil || summary.DroppedLines != tc.wantDropped {
				t.Fatalf("summary = %+v, want dropped=%d", summary, tc.wantDropped)
			}

			opened, err := h.spool.Open(updatedFields.file.Handle)
			if err != nil {
				t.Fatalf("spool.Open failed: %v", err)
			}
			postScanBytes, err := io.ReadAll(opened.File)
			_ = opened.File.Close()
			if err != nil {
				t.Fatalf("read scanned file failed: %v", err)
			}
			sum := sha256.Sum256(postScanBytes)
			wantDigest := hex.EncodeToString(sum[:])

			for _, sub := range tc.wantContains {
				if !strings.Contains(string(postScanBytes), sub) {
					t.Errorf("post-scan bytes missing %q: %s", sub, postScanBytes)
				}
			}
			for _, sub := range tc.wantAbsent {
				if strings.Contains(string(postScanBytes), sub) {
					t.Errorf("post-scan bytes unexpectedly contain %q: %s", sub, postScanBytes)
				}
			}

			u := batchFileUpload{
				surface:          h.surface,
				x:                x,
				authority:        h.auth,
				route:            &route,
				pin:              h.pin,
				fields:           updatedFields,
				source:           updatedSource,
				guardrailSummary: summary,
			}
			doc := u.durableDocument(
				resources.DurableContractVersion,
				strictBatchContract{endpoint: "/v1/chat/completions", items: tc.wantItems},
				[]byte(`{"id":"file_upstream"}`),
			)

			var sourceFields []strictSourceField
			if err := json.Unmarshal(doc.Source, &sourceFields); err != nil {
				t.Fatalf("unmarshal DurableDocument.Source failed: %v", err)
			}
			var fileSource *strictSourceField
			for i := range sourceFields {
				if sourceFields[i].Name == "file" {
					fileSource = &sourceFields[i]
					break
				}
			}
			if fileSource == nil || fileSource.Asset == nil {
				t.Fatalf("DurableDocument.Source missing file asset: %s", doc.Source)
			}

			if fileSource.Asset.SHA256 != doc.Asset.SHA256 || doc.Asset.SHA256 != wantDigest {
				t.Errorf("digest mismatch: source=%q asset=%q bytes=%q", fileSource.Asset.SHA256, doc.Asset.SHA256, wantDigest)
			}
			if fileSource.Asset.SHA256 == original.Digest {
				t.Errorf("source digest still matches pre-scan digest %q", original.Digest)
			}
			if fileSource.Asset.Size != doc.Asset.Size || doc.Asset.Size != int64(len(postScanBytes)) {
				t.Errorf("size mismatch: source=%d asset=%d bytes=%d", fileSource.Asset.Size, doc.Asset.Size, len(postScanBytes))
			}
			if fileSource.Asset.ContentType != doc.Asset.ContentType {
				t.Errorf("content type mismatch: source=%q asset=%q", fileSource.Asset.ContentType, doc.Asset.ContentType)
			}
			if fileSource.Asset.Filename != doc.Asset.Filename {
				t.Errorf("filename mismatch: source=%q asset=%q", fileSource.Asset.Filename, doc.Asset.Filename)
			}
		})
	}
}

func TestBatchUploadDropLineRejectsAllLinesDropped(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"first secret"}]}}`,
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"second secret"}]}}`,
	}, "\n") + "\n"

	for _, fidelity := range []string{routing.FidelityTransformed, routing.FidelityStrict} {
		t.Run(fidelity, func(t *testing.T) {
			t.Parallel()
			h := newBatchUploadHarness(t, fidelity, guardrail.Annotate)
			form, fields := stageBatchForm(t, h.spool, input)

			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionDropLine))
			rec := httptest.NewRecorder()

			x := h.entry.SessionCall(rec, req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			h.surface.uploadBatchFile(rec, req, x, h.auth, &route, form, fields)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			var payload struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal error body failed: %v (body=%s)", err, rec.Body.String())
			}
			if payload.Error.Code != "guardrail_blocked" {
				t.Errorf("error.code = %q, want %q (body=%s)", payload.Error.Code, "guardrail_blocked", rec.Body.String())
			}
			if got := h.upstream.Load(); got != 0 {
				t.Errorf("upstream upload calls = %d, want 0", got)
			}
			if remaining := countSpoolFiles(t, h.spoolDir); remaining != 0 {
				t.Errorf("remaining spool files = %d, want 0", remaining)
			}
		})
	}
}

func TestBatchUploadEmptyInputWithZeroDroppedLinesBypassesGuardrailBlock(t *testing.T) {
	t.Parallel()

	h := newBatchUploadHarness(t, routing.FidelityStrict, guardrail.Annotate)
	form, fields := stageBatchForm(t, h.spool, "")

	req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
	req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
	req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionDropLine))
	rec := httptest.NewRecorder()

	x := h.entry.SessionCall(rec, req, wire.File, "unary")
	h.entry.BindAuthority(x, h.auth)
	route := h.route
	x.Plan.Leg.BindRoute(&route, "")

	h.surface.uploadBatchFile(rec, req, x, h.auth, &route, form, fields)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"target_capability"`) {
		t.Fatalf("status = %d, want an unqualified batch refusal; body = %s", rec.Code, rec.Body.String())
	}
	if remaining := countSpoolFiles(t, h.spoolDir); remaining != 0 {
		t.Errorf("remaining spool files = %d, want 0", remaining)
	}
}

func TestBatchUploadGuardrailPolicyFloorEnforcement(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}}`,
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"contains secret token"}]}}`,
	}, "\n") + "\n"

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

	for _, tc := range downgradeCases {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBatchUploadHarness(t, routing.FidelityTransformed, tc.policyAction)
			form, fields := stageBatchForm(t, h.spool, input)

			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			req.Header.Set(batch.HeaderBatchGuardrailAction, string(tc.headerAction))
			rec := httptest.NewRecorder()

			x := h.entry.SessionCall(rec, req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			h.surface.uploadBatchFile(rec, req, x, h.auth, &route, form, fields)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			var payload struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal error body failed: %v (body=%s)", err, rec.Body.String())
			}
			if payload.Error.Code != "guardrail_action_downgrade_forbidden" {
				t.Errorf("error.code = %q, want %q (body=%s)", payload.Error.Code, "guardrail_action_downgrade_forbidden", rec.Body.String())
			}
			if got := h.upstream.Load(); got != 0 {
				t.Errorf("upstream upload calls = %d, want 0", got)
			}
			if remaining := countSpoolFiles(t, h.spoolDir); remaining != 0 {
				t.Errorf("remaining spool files = %d, want 0", remaining)
			}
		})
	}

	t.Run("allows block_batch stricter override against redact policy", func(t *testing.T) {
		t.Parallel()
		h := newBatchUploadHarness(t, routing.FidelityTransformed, guardrail.Redact)
		form, fields := stageBatchForm(t, h.spool, input)

		req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
		req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
		req.Header.Set(batch.HeaderBatchGuardrailAction, string(batch.GuardrailActionBlockBatch))
		rec := httptest.NewRecorder()

		x := h.entry.SessionCall(rec, req, wire.File, "unary")
		h.entry.BindAuthority(x, h.auth)
		route := h.route
		x.Plan.Leg.BindRoute(&route, "")

		h.surface.uploadBatchFile(rec, req, x, h.auth, &route, form, fields)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal error body failed: %v (body=%s)", err, rec.Body.String())
		}
		if payload.Error.Code != "guardrail_blocked" {
			t.Errorf("error.code = %q, want %q (body=%s)", payload.Error.Code, "guardrail_blocked", rec.Body.String())
		}
		if got := h.upstream.Load(); got != 0 {
			t.Errorf("upstream upload calls = %d, want 0", got)
		}
		if remaining := countSpoolFiles(t, h.spoolDir); remaining != 0 {
			t.Errorf("remaining spool files = %d, want 0", remaining)
		}
	})

	t.Run("allows block_batch and monitor against annotate policy", func(t *testing.T) {
		t.Parallel()
		for _, hdr := range []batch.GuardrailAction{batch.GuardrailActionMonitor, batch.GuardrailActionBlockBatch} {
			h := newBatchUploadHarness(t, routing.FidelityTransformed, guardrail.Annotate)
			_, fields := stageBatchForm(t, h.spool, input)

			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			req.Header.Set(batch.HeaderBatchGuardrailAction, string(hdr))

			x := h.entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			engine := x.Snapshot().GuardrailEngine(route.Slug, h.auth.ID)
			action, e := resolveBatchGuardrailAction(req, engine, guardrail.Input)
			if e != nil {
				t.Fatalf("header=%q resolveBatchGuardrailAction failed: %+v", hdr, e)
			}
			prepared, e := h.surface.prepareBatchUpload(t.Context(), x, &route, h.pin, connectors.BatchOpenAI, fields, engine, action)
			if e != nil {
				t.Fatalf("header=%q prepareBatchUpload failed: %+v", hdr, e)
			}
			if prepared.sending.file != fields.file {
				t.Fatalf("header=%q expected original file part to be preserved", hdr)
			}
			summary := prepared.guardrailSummary
			if summary == nil || summary.Action != hdr || summary.FlaggedLines != 1 {
				t.Fatalf("header=%q unexpected summary: %+v", hdr, summary)
			}
			h.surface.unstage(fields.file, "cleanup failed")
		}
	})
}

func TestLazyBatchSpool(t *testing.T) {
	t.Parallel()
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	s := surface{spool: spool, kernel: Dependencies{Log: slog.Default()}}
	const prefix = "  first\r\n\r\n"
	_, fields := stageBatchForm(t, spool, prefix+"second\n")
	// A zero output limit would fail any attempt to create an artifact.
	got, openFail, writeErr, scanErr := s.transformSpool(t.Context(), fields.file, 0, "", "scan", nil, func(in io.Reader, _ startSpool) error {
		_, err := io.Copy(io.Discard, in)
		return err
	})
	if got != nil || openFail || writeErr != nil || scanErr != nil {
		t.Fatalf("clean: %+v %v %v %v", got, openFail, writeErr, scanErr)
	}
	got, openFail, writeErr, scanErr = s.transformSpool(t.Context(), fields.file, fields.file.Limit, "", "scan", nil, func(in io.Reader, start startSpool) error {
		if _, err := io.Copy(io.Discard, in); err != nil {
			return err
		}
		_, err := io.WriteString(start(int64(len(prefix))), "changed\n")
		return err
	})
	if got == nil || openFail || writeErr != nil || scanErr != nil {
		t.Fatalf("rewrite: %+v %v %v %v", got, openFail, writeErr, scanErr)
	}
	opened, err := spool.Open(got.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opened.File.Close() }()
	body, err := io.ReadAll(opened.File)
	if err != nil || string(body) != prefix+"changed\n" {
		t.Fatalf("rewritten = %q, error %v", body, err)
	}
}

func TestGuardedBatchUploadSingleSpoolOpenAndSingleParse(t *testing.T) {
	t.Parallel()

	type adapterCase struct {
		name              string
		fidelity          string
		guardrailAction   guardrail.Action
		headerAction      batch.GuardrailAction
		providerIdentity  config.Identity[string]
		vendorID          string
		model             string
		adapter           connectors.BatchAdapter
		input             string
		wantNewSpoolFiles int
		wantItems         int
		wantLineCount     int
	}

	const cleanOpenAI = `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}}` + "\n" +
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"world"}]}}` + "\n"
	const aliasOpenAI = `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-guardrail-route","messages":[{"role":"user","content":"hello"}]}}` + "\n" +
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"batch-guardrail-route","messages":[{"role":"user","content":"world"}]}}` + "\n"
	const secretSecondLine = `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}}` + "\n" +
		`{"custom_id":"req-2","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"contains secret token"}]}}` + "\n"

	cases := []adapterCase{
		{
			name:              "non-strict OpenAI clean matching model writes zero new spool files",
			fidelity:          routing.FidelityTransformed,
			guardrailAction:   guardrail.Redact,
			headerAction:      batch.GuardrailActionRedactLine,
			providerIdentity:  config.Identity[string]{Kind: "azure_openai", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: "api_key"},
			model:             "gpt-4o",
			adapter:           connectors.BatchOpenAI,
			input:             cleanOpenAI,
			wantNewSpoolFiles: 0,
			wantLineCount:     2,
		},
		{
			name:              "non-strict OpenAI alias model rewrites lazily in one pass",
			fidelity:          routing.FidelityTransformed,
			guardrailAction:   guardrail.Redact,
			headerAction:      batch.GuardrailActionRedactLine,
			providerIdentity:  config.Identity[string]{Kind: "azure_openai", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: "api_key"},
			model:             "gpt-4o",
			adapter:           connectors.BatchOpenAI,
			input:             aliasOpenAI,
			wantNewSpoolFiles: 1,
			wantLineCount:     2,
		},
		{
			name:              "managed Mistral omits leading blank lines",
			fidelity:          routing.FidelityTransformed,
			guardrailAction:   guardrail.Redact,
			headerAction:      batch.GuardrailActionRedactLine,
			providerIdentity:  config.Identity[string]{Kind: connectors.KindOpenAICompatible, ProfileID: "compatible-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthAPIKey},
			vendorID:          "mistral",
			model:             "mistral-small-latest",
			adapter:           connectors.BatchMistral,
			input:             "\n \r\n" + strings.ReplaceAll(cleanOpenAI, "gpt-4o", "mistral-small-latest"),
			wantNewSpoolFiles: 1,
			wantLineCount:     2,
		},
		{
			name:              "managed Together opens once and parses once per line",
			fidelity:          routing.FidelityTransformed,
			guardrailAction:   guardrail.Redact,
			headerAction:      batch.GuardrailActionRedactLine,
			providerIdentity:  config.Identity[string]{Kind: connectors.KindOpenAICompatible, ProfileID: "compatible-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthAPIKey},
			vendorID:          "together",
			model:             "meta-llama/Llama-3.3-70B-Instruct-Turbo",
			adapter:           connectors.BatchTogether,
			input:             strings.ReplaceAll(cleanOpenAI, "gpt-4o", "meta-llama/Llama-3.3-70B-Instruct-Turbo"),
			wantNewSpoolFiles: 1,
			wantLineCount:     2,
		},
		{
			name:              "managed Gemini opens once and parses once per line",
			fidelity:          routing.FidelityTransformed,
			guardrailAction:   guardrail.Redact,
			headerAction:      batch.GuardrailActionRedactLine,
			providerIdentity:  config.Identity[string]{Kind: connectors.KindGemini, ProfileID: "gemini-generation", ProfileRevision: connectors.ProfileRevision, AuthMode: connectors.AuthAPIKey},
			vendorID:          "google",
			model:             "gemini-2.5-pro",
			adapter:           connectors.BatchGeminiManaged,
			input:             strings.ReplaceAll(cleanOpenAI, "gpt-4o", "gemini-2.5-pro"),
			wantNewSpoolFiles: 1,
			wantLineCount:     2,
		},
		{
			name:              "strict native Azure clean writes zero new spool files",
			fidelity:          routing.FidelityStrict,
			guardrailAction:   guardrail.Block,
			headerAction:      batch.GuardrailActionBlockBatch,
			providerIdentity:  config.Identity[string]{Kind: "azure_openai", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: "api_key"},
			model:             "gpt-4o",
			adapter:           connectors.BatchOpenAI,
			input:             cleanOpenAI,
			wantNewSpoolFiles: 0,
			wantItems:         2,
		},
		{
			name:              "strict native Azure drop_line rewrites once and validates surviving lines",
			fidelity:          routing.FidelityStrict,
			guardrailAction:   guardrail.Annotate,
			headerAction:      batch.GuardrailActionDropLine,
			providerIdentity:  config.Identity[string]{Kind: "azure_openai", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision, AuthMode: "api_key"},
			model:             "gpt-4o",
			adapter:           connectors.BatchOpenAI,
			input:             secretSecondLine,
			wantNewSpoolFiles: 1,
			wantItems:         1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBatchUploadHarness(t, tc.fidelity, tc.guardrailAction)

			var spoolOpens atomic.Int32
			var lineParses atomic.Int32
			h.surface.onSpoolOpen = func(staging.Handle) {
				spoolOpens.Add(1)
			}
			h.surface.parseBatchLine = func(data []byte, limits oif.Limits) (oif.Document, error) {
				lineParses.Add(1)
				return oif.ParseJSON(data, limits)
			}

			pin := *h.pin
			pin.Model = tc.model
			pin.Provider.Identity = tc.providerIdentity
			pin.Provider.Identity.Endpoint = h.pin.Provider.Identity.Endpoint
			pin.Provider.VendorID = tc.vendorID
			pin.Provider.Capabilities = []routing.Capability{
				{Model: tc.model, Operation: "batch", Surface: "openai", Mode: "unary"},
				{Model: tc.model, Operation: "generation", Surface: "openai", Mode: "unary"},
			}

			form, fields := stageBatchForm(t, h.spool, tc.input)
			original := fields.file
			defer h.surface.unstage(original, "original cleanup failed")
			beforeFiles := countSpoolFiles(t, h.spoolDir)

			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			req.Header.Set(batch.HeaderBatchGuardrailAction, string(tc.headerAction))

			x := h.entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			engine := x.Snapshot().GuardrailEngine(route.Slug, h.auth.ID)
			action, e := resolveBatchGuardrailAction(req, engine, guardrail.Input)
			if e != nil {
				t.Fatalf("resolveBatchGuardrailAction failed: %+v", e)
			}

			prepared, e := h.surface.prepareBatchUpload(t.Context(), x, &route, &pin, tc.adapter, fields, engine, action)
			if e != nil {
				t.Fatalf("prepareBatchUpload failed: %+v", e)
			}
			if prepared.sending.file != original {
				defer h.surface.unstage(prepared.sending.file, "processed cleanup failed")
			}

			if got := spoolOpens.Load(); got != 1 {
				t.Errorf("spool opens = %d, want 1", got)
			}
			if got := lineParses.Load(); got != 2 {
				t.Errorf("oif.ParseJSON calls = %d, want 2 (one per non-empty line)", got)
			}
			newFiles := countSpoolFiles(t, h.spoolDir) - beforeFiles
			if newFiles != tc.wantNewSpoolFiles {
				t.Errorf("new spool files = %d, want %d", newFiles, tc.wantNewSpoolFiles)
			}
			if tc.adapter.Managed() {
				opened, err := h.spool.Open(prepared.sending.file.Handle)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = opened.File.Close() }()
				out, err := io.ReadAll(opened.File)
				if err != nil || !strings.HasPrefix(string(out), "{") {
					t.Errorf("translated file = %q, error %v; want it to start with a request", out, err)
				}
			}
			if tc.wantNewSpoolFiles == 0 && prepared.sending.file != original {
				t.Errorf("expected original spool part to be reused")
			}
			if tc.wantLineCount > 0 && prepared.sending.manifest.LineCount != tc.wantLineCount {
				t.Errorf("manifest.LineCount = %d, want %d", prepared.sending.manifest.LineCount, tc.wantLineCount)
			}
			if tc.wantItems > 0 {
				if prepared.contract.items != tc.wantItems {
					t.Errorf("contract.items = %d, want %d", prepared.contract.items, tc.wantItems)
				}
				if prepared.sending.file != original {
					fields.file = prepared.sending.file
					reconciled, e := readStrictUploadSource(x, req, form, fields)
					if e != nil {
						t.Fatalf("readStrictUploadSource failed: %+v", e)
					}
					u := batchFileUpload{
						surface: h.surface, x: x, authority: h.auth, route: &route, pin: &pin,
						fields: fields, source: reconciled, guardrailSummary: prepared.guardrailSummary,
					}
					doc := u.durableDocument(resources.DurableContractVersion, prepared.contract, []byte(`{"id":"file_upstream"}`))
					var sourceFields []strictSourceField
					if err := json.Unmarshal(doc.Source, &sourceFields); err != nil {
						t.Fatalf("unmarshal DurableDocument.Source failed: %v", err)
					}
					for _, sf := range sourceFields {
						if sf.Name == "file" && (sf.Asset == nil || sf.Asset.SHA256 != doc.Asset.SHA256 || sf.Asset.Size != doc.Asset.Size) {
							t.Errorf("reconciled source asset mismatch: source=%+v asset=%+v", sf.Asset, doc.Asset)
						}
					}
				}
			}
		})
	}
}

func TestBatchUploadErrorPathsReleaseHoldAndCleanSpool(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		fidelity        string
		guardrailAction guardrail.Action
		disableSlots    bool
		input           string
		wantCode        string
	}{
		{
			name:            "no valid pin cleans spool",
			fidelity:        routing.FidelityTransformed,
			guardrailAction: guardrail.Block,
			disableSlots:    true,
			input:           `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}}` + "\n",
		},
		{
			name:            "guardrail block releases hold and cleans spool",
			fidelity:        routing.FidelityTransformed,
			guardrailAction: guardrail.Block,
			input:           `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"gpt-4o","messages":[{"role":"user","content":"contains secret"}]}}` + "\n",
			wantCode:        "guardrail_blocked",
		},
		{
			name:            "translation error releases hold and cleans spool",
			fidelity:        routing.FidelityTransformed,
			guardrailAction: guardrail.Block,
			input:           `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"wrong-model","messages":[{"role":"user","content":"hello"}]}}` + "\n",
			wantCode:        "unsupported_parameter",
		},
		{
			name:            "strict contract error releases hold and cleans spool",
			fidelity:        routing.FidelityStrict,
			guardrailAction: guardrail.Block,
			input:           `{"custom_id":"req-1","method":"POST","url":"/v1/chat/completions","body":{"model":"wrong-model","messages":[{"role":"user","content":"hello"}]}}` + "\n",
			wantCode:        "target_capability",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBatchUploadHarnessWithSlot(t, tc.fidelity, tc.guardrailAction, !tc.disableSlots, nil)
			var holdReleases atomic.Int32
			h.surface.onHoldRelease = func() {
				holdReleases.Add(1)
			}

			form, fields := stageBatchForm(t, h.spool, tc.input)
			req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
			req.Header.Set(kernel.StateRouteHeader, h.route.Slug)
			rec := httptest.NewRecorder()

			x := h.entry.SessionCall(rec, req, wire.File, "unary")
			h.entry.BindAuthority(x, h.auth)
			route := h.route
			x.Plan.Leg.BindRoute(&route, "")

			h.surface.uploadBatchFile(rec, req, x, h.auth, &route, form, fields)

			if rec.Code < 400 {
				t.Fatalf("status = %d, want error status; body = %s", rec.Code, rec.Body.String())
			}
			if tc.wantCode != "" {
				var payload struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
					t.Fatalf("unmarshal error body failed: %v", err)
				}
				if payload.Error.Code != tc.wantCode {
					t.Errorf("error.code = %q, want %q (body=%s)", payload.Error.Code, tc.wantCode, rec.Body.String())
				}
			}
			if remaining := countSpoolFiles(t, h.spoolDir); remaining != 0 {
				t.Errorf("remaining spool files = %d, want 0", remaining)
			}
			wantHoldReleases := int32(1)
			if tc.disableSlots {
				wantHoldReleases = 0
			}
			if got := holdReleases.Load(); got != wantHoldReleases {
				t.Errorf("hold releases = %d, want %d", got, wantHoldReleases)
			}
			if !tc.disableSlots {
				// Verify p.Hold was released by acquiring a fresh pin on the MaxConcurrency=1 slot.
				nextReq := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
				nextReq.Header.Set(kernel.StateRouteHeader, h.route.Slug)
				nextX := h.entry.SessionCall(httptest.NewRecorder(), nextReq, wire.File, "unary")
				h.entry.BindAuthority(nextX, h.auth)
				nextRoute := h.route
				nextX.Plan.Leg.BindRoute(&nextRoute, "")
				pin, e := h.surface.batchUploadPin(t.Context(), nextX, &nextRoute)
				if e != nil {
					t.Fatalf("subsequent batchUploadPin failed (leaked hold?): %+v", e)
				}
				h.surface.kernel.Settle.ReleaseHold(t.Context(), pin.Hold)
			}
		})
	}
}

func TestUploadedFileMetadataDropsOversizedTriggerSamples(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, customID string
		sampled        bool
	}{
		{"small samples", "one", true},
		// Each "<" is escaped to six bytes, past the metadata limit.
		{"oversized samples", strings.Repeat("<", 128), false},
	} {
		summary := batch.GuardrailSummary{ScannedLines: 30, FlaggedLines: 25}
		for range batch.MaxSampleTriggers {
			summary.SampleTriggers = append(summary.SampleTriggers, batch.GuardrailTrigger{CustomID: tc.customID})
		}
		encoded, err := uploadedFileMetadata(pinned.DurableMetadata("model"), nil, connectors.BatchOpenAI, batch.Manifest{}, &summary)
		var stored struct {
			Summary batch.GuardrailSummary `json:"guardrail_summary"`
		}
		if err != nil || json.Unmarshal(encoded, &stored) != nil {
			t.Fatalf("%s: metadata %s, %v", tc.name, encoded, err)
		}
		if !resources.MetadataFits(encoded) || stored.Summary.FlaggedLines != 25 || stored.Summary.ScannedLines != 30 ||
			(len(stored.Summary.SampleTriggers) > 0) != tc.sampled {
			t.Errorf("%s: stored %d bytes with summary %+v", tc.name, len(encoded), stored.Summary)
		}
	}
}
