package openai

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
)

func stagedInput(t *testing.T, body string) (surface, *staging.Part) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	spool, err := staging.NewSpool(t.TempDir(), staging.MinCapacityBytes, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spool.Close() })
	limit := max(int64(4096), int64(len(body)))
	artifact, err := spool.Put(t.Context(), staging.Upload{Filename: "batch.jsonl", ContentType: "application/jsonl", MaximumLength: limit, Body: strings.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
	s := surface{spool: spool, kernel: Dependencies{Log: log, Entry: &kernel.Admission{Config: kernel.Config{MaxBodyBytes: limit, MaxResponseBytes: limit}}}}
	return s, &staging.Part{Handle: artifact.Handle, Size: artifact.ContentLength, Digest: artifact.Digest, Filename: "batch.jsonl", ContentType: artifact.ContentType, Limit: limit}
}

// qualifyStrictBatch runs the production upload pass for a strict route whose
// pin serves model through provider.
func qualifyStrictBatch(t *testing.T, input, model string, provider routing.Provider, operations []string) (strictBatchContract, *fault.Error) {
	t.Helper()
	h := newBatchUploadHarness(t, routing.FidelityStrict, guardrail.Annotate)
	_, fields := stageBatchForm(t, h.spool, "")
	artifact, err := h.spool.Put(t.Context(), staging.Upload{Filename: "batch.jsonl", ContentType: "application/jsonl", MaximumLength: int64(len(input)), Body: strings.NewReader(input)})
	if err != nil {
		t.Fatal(err)
	}
	fields.file = &staging.Part{Handle: artifact.Handle, Size: artifact.ContentLength, Digest: artifact.Digest, Filename: "batch.jsonl", ContentType: artifact.ContentType, Limit: artifact.ContentLength}
	req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
	x := h.entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
	h.entry.BindAuthority(x, h.auth)
	route := h.route
	x.Plan.Leg.BindRoute(&route, "")
	route.Operations = operations
	pin := *h.pin
	pin.Model, pin.Provider = model, provider
	prepared, e := h.surface.prepareBatchUpload(t.Context(), x, &route, &pin, connectors.BatchOpenAI, fields, nil, "")
	return prepared.contract, e
}

func TestStrictBatchQualification(t *testing.T) {
	t.Parallel()
	const first = `{"custom_id":"one","method":"POST","url":"/v1/chat/completions","body":{"model":"served","messages":[]}}`
	second := strings.Replace(first, "one", "two", 1)
	provider := routing.Provider{
		Identity:     config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1"},
		Capabilities: []routing.Capability{{Model: "served", Operation: "generation", Surface: "openai", Mode: "unary"}},
	}
	operations := []string{"batch", "generation"}
	for name, line := range map[string]string{
		"unique": second, "duplicate": first, "method": strings.Replace(second, "POST", "GET", 1),
		"model": strings.Replace(second, "served", "foreign", 1), "mixed endpoints": strings.Replace(second, "chat/completions", "completions", 1),
		"empty identity": strings.Replace(second, "two", "", 1), "malformed": "{", "non-object": "[]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			input := first + "\n\n" + line + "\n"
			contract, e := qualifyStrictBatch(t, input, "served", provider, operations)
			if name != "unique" {
				if e == nil {
					t.Errorf("accepted %s", line)
				}
				return
			}
			if e != nil || contract.endpoint != "/v1/chat/completions" || contract.items != 2 {
				t.Fatalf("contract %+v %+v", contract, e)
			}
			if _, e := qualifyStrictBatch(t, input, "served", provider, []string{"batch"}); e == nil {
				t.Error("accepted generation on batch-only route")
			}
		})
	}
}

func TestStrictBatchResultAndDurableProjection(t *testing.T) {
	t.Parallel()
	const raw = `{"id":"job","status":"completed","input_file_id":"src","output_file_id":"dst","request_counts":{"total":3,"failed":1},"metadata":{"id":"untouched"}}`
	doc, id, err := strictBatchResult([]byte(raw), "job")
	if err != nil || id != "job" || !strictBatchInputMatches(doc, []byte(`{"input_file_id":"src"}`)) ||
		strictBatchInputMatches(doc, []byte(`{"input_file_id":"other"}`)) {
		t.Fatalf("batch identity %q %v", id, err)
	}
	for _, bad := range []string{
		strings.Replace(raw, "job", "other", 1),
		strings.Replace(raw, "completed", "unknown", 1),
		strings.Replace(raw, `"dst"`, "false", 1),
		strings.Replace(raw, "3", "-1", 1),
		strings.Replace(raw, "3", "1.5", 1),
	} {
		if _, _, err := strictBatchResult([]byte(bad), "job"); err == nil {
			t.Errorf("accepted result %s", bad)
		}
	}
	body, err := durableProjection(doc.Bytes(), "local", map[string]string{"input_file_id": "in", "output_file_id": "out", "error_file_id": "missing"})
	var got struct {
		ID       string
		Input    string          `json:"input_file_id"`
		Output   string          `json:"output_file_id"`
		Error    json.RawMessage `json:"error_file_id"`
		Metadata struct{ ID string }
	}
	if err != nil || json.Unmarshal(body, &got) != nil || got.ID != "local" || got.Input != "in" || got.Output != "out" ||
		got.Error != nil || got.Metadata.ID != "untouched" {
		t.Fatalf("projection %s %v", body, err)
	}
}

func TestStrictBatchUsesCatalogCapabilitiesAndDeploymentName(t *testing.T) {
	t.Parallel()
	provider := routing.Provider{
		Identity:     config.Identity[string]{Kind: "azure_openai", ProfileID: "azure-v1-chat", ProfileRevision: connectors.ProfileRevision},
		Capabilities: []routing.Capability{{Model: "gpt-4o", Operation: "generation", Surface: "openai", Mode: "unary"}},
	}
	provider.Bindings = map[string]connectors.Binding{"gpt-4o": {Deployment: "prod-deploy"}}
	for _, model := range []string{"prod-deploy", "gpt-4o", "other"} {
		input := `{"custom_id":"one","method":"POST","url":"/chat/completions","body":{"model":"` + model + `","messages":[]}}`
		_, e := qualifyStrictBatch(t, input, "gpt-4o", provider, []string{"batch", "generation"})
		if (e == nil) != (model == "prod-deploy") {
			t.Errorf("item model %q, qualification error = %+v", model, e)
		}
	}
}

func TestStrictBatchLineSizeBoundaries(t *testing.T) {
	t.Parallel()
	provider := routing.Provider{
		Identity:     config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1"},
		Capabilities: []routing.Capability{{Model: "served", Operation: "generation", Surface: "openai", Mode: "unary"}},
	}
	const (
		prefix = `{"custom_id":"one","method":"POST","url":"/v1/chat/completions","body":{"model":"served","messages":[{"role":"user","content":"`
		suffix = `"}]}}`
	)
	makeLine := func(size int) string {
		return prefix + strings.Repeat("a", size-len(prefix)-len(suffix)) + suffix
	}

	cases := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:  "exact MaxLineBytes with LF",
			input: makeLine(batches.MaxLineBytes) + "\n",
		},
		{
			name:  "exact MaxLineBytes with CRLF",
			input: makeLine(batches.MaxLineBytes) + "\r\n",
		},
		{
			name:    "MaxLineBytes plus padding before LF",
			input:   makeLine(batches.MaxLineBytes) + " \n",
			wantErr: true,
		},
		{
			name:    "MaxLineBytes+1 with LF",
			input:   makeLine(batches.MaxLineBytes+1) + "\n",
			wantErr: true,
		},
		{
			name:    "MaxLineBytes+1 with CRLF",
			input:   makeLine(batches.MaxLineBytes+1) + "\r\n",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			contract, e := qualifyStrictBatch(t, tc.input, "served", provider, []string{"batch", "generation"})
			if tc.wantErr {
				if e == nil {
					t.Fatalf("expected error, got contract %+v", contract)
				}
				return
			}
			if e != nil {
				t.Fatalf("unexpected error: %+v", e)
			}
			if contract.endpoint != "/v1/chat/completions" || contract.items != 1 {
				t.Fatalf("got %+v, want /v1/chat/completions and 1", contract)
			}
		})
	}
}
