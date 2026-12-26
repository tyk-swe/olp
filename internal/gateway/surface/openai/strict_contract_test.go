package openai

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/staging"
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
	const limit = 4096
	artifact, err := spool.Put(t.Context(), staging.Upload{Filename: "batch.jsonl", ContentType: "application/jsonl", MaximumLength: limit, Body: strings.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
	s := surface{spool: spool, kernel: Dependencies{Log: log, Entry: &kernel.Admission{Config: kernel.Config{MaxBodyBytes: limit, MaxResponseBytes: limit}}}}
	return s, &staging.Part{Handle: artifact.Handle, Size: artifact.ContentLength, Digest: artifact.Digest, Filename: "batch.jsonl", ContentType: artifact.ContentType, Limit: limit}
}

func TestStrictBatchQualification(t *testing.T) {
	t.Parallel()
	const first = `{"custom_id":"one","method":"POST","url":"/v1/chat/completions","body":{"model":"served","messages":[]}}`
	second := strings.Replace(first, "one", "two", 1)
	provider := routing.Provider{
		Identity:     config.Identity[string]{Kind: "openai_compatible", ProfileID: "compatible-chat", ProfileRevision: "1"},
		Capabilities: []routing.Capability{{Model: "served", Operation: "generation", Surface: "openai", Mode: "unary"}},
	}
	route := routing.Route{Operations: []string{"batch", "generation"}}
	for name, line := range map[string]string{
		"unique": second, "duplicate": first, "method": strings.Replace(second, "POST", "GET", 1),
		"model": strings.Replace(second, "served", "foreign", 1), "mixed endpoints": strings.Replace(second, "chat/completions", "completions", 1),
		"empty identity": strings.Replace(second, "two", "", 1), "malformed": "{", "non-object": "[]",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, part := stagedInput(t, first+"\n\n"+line+"\n")
			endpoint, count, err := s.validateBatchInput(part, "served", &provider, &route)
			if name != "unique" {
				if err == nil {
					t.Errorf("accepted %s", line)
				}
				return
			}
			if err != nil || endpoint != "/v1/chat/completions" || count != 2 {
				t.Fatalf("%s count %d %v", endpoint, count, err)
			}
			if _, _, err := s.validateBatchInput(part, "served", &provider, &routing.Route{Operations: []string{"batch"}}); err == nil {
				t.Error("accepted generation on batch-only route")
			}
			for _, stale := range []staging.Part{{Handle: part.Handle, Size: part.Size, Digest: "stale"}, {Handle: part.Handle, Size: part.Size + 1, Digest: part.Digest}} {
				if _, _, err := s.validateBatchInput(&stale, "served", &provider, &route); err == nil {
					t.Errorf("accepted stale file %v", stale)
				}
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
	route := routing.Route{Operations: []string{"batch", "generation"}}
	for _, model := range []string{"prod-deploy", "gpt-4o", "other"} {
		s, part := stagedInput(t, `{"custom_id":"one","method":"POST","url":"/chat/completions","body":{"model":"`+model+`","messages":[]}}`)
		_, _, err := s.validateBatchInput(part, "gpt-4o", &provider, &route)
		if (err == nil) != (model == "prod-deploy") {
			t.Errorf("item model %q, qualification error = %v", model, err)
		}
	}
}
