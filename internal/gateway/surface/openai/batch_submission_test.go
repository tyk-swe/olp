package openai

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestBatchCompletionWindowAdmitsExactlyTheVendorRange(t *testing.T) {
	t.Parallel()
	for _, contract := range vendors.All() {
		served, _ := vendors.BatchWindowFor(contract.ID)
		hours := map[int]bool{served.MinHours: true, served.MaxHours: true, served.MinHours - 1: false, served.MaxHours + 1: false}
		for n, admitted := range hours {
			window := strconv.Itoa(n) + "h"
			t.Run(contract.ID+" "+window, func(t *testing.T) {
				t.Parallel()
				source, err := oif.ParseJSON([]byte(`{"completion_window":"`+window+`"}`), oif.Limits{})
				if err != nil {
					t.Fatal(err)
				}
				got, refusal := batchCompletionWindow(source, contract.ID)
				if !admitted {
					if refusal == nil {
						t.Fatalf("window %s was admitted outside %+v", window, served)
					}
					return
				}
				if refusal != nil || got.Length != time.Duration(n)*time.Hour || got.Label != window {
					t.Fatalf("window = %+v, refusal = %v, want %d hours", got, refusal, n)
				}
			})
		}
	}
}

func TestBatchOperationWindowAndBinding(t *testing.T) {
	t.Parallel()
	for endpoint, want := range map[string]wire.LineOperation{
		"/v1/chat/completions": wire.LineGeneration,
		"/responses":           wire.LineGeneration,
		"/v1/embeddings":       wire.LineEmbeddings,
		"/moderations":         wire.LineModeration,
		"/v1/files":            "",
	} {
		doc, err := oif.ParseJSON([]byte(`{"endpoint":"`+endpoint+`"}`), oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		path, op, failure := batchLineOperation(doc)
		if op != want || (failure != nil) != (want == "") || want != "" && path != endpoint {
			t.Errorf("%s returned %s %s %v", endpoint, path, op, failure)
		}
	}
	for _, raw := range []string{"0h", "-1d", "1.5h", "1m", "2days", "8d"} {
		if _, ok := windowHours(raw); ok {
			t.Errorf("accepted %s", raw)
		}
	}
	if hours, ok := windowHours("2d"); !ok || hours != 48 {
		t.Fatalf("days returned %d %v", hours, ok)
	}
	source, err := oif.ParseJSON([]byte(`{"input_file_id":"local","model":"route","metadata":{"tag":"keep"}}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	window, bad := batchCompletionWindow(source, "")
	if bad != nil || window.Length != pinned.DefaultBatchCompletionWindow {
		t.Fatalf("default window %+v %v", window, bad)
	}
	pin := &kernel.Pin{Binding: pinned.Binding{Model: "deployment", Provider: routing.Provider{Identity: config.Identity[string]{Kind: "azure_openai"}}}}
	body, failure := openAIBatchBody(source, "native", pin, window)
	var got struct {
		Input    string `json:"input_file_id"`
		Window   string `json:"completion_window"`
		Model    string
		Metadata struct{ Tag string }
	}
	if failure != nil || json.Unmarshal(body, &got) != nil || got.Input != "native" || got.Model != "deployment" ||
		got.Window != window.Label || got.Metadata.Tag != "keep" {
		t.Fatalf("request %s %v", body, failure)
	}
}

func TestBatchManifestAndRefreshAffinity(t *testing.T) {
	t.Parallel()
	const endpoint = "/v1/responses"
	qualified := batch.Manifest{Adapter: connectors.BatchOpenAI, Endpoint: endpoint, LineCount: 2, ManifestDigest: "digest"}
	metadata, err := json.Marshal(storedFileManifest{Qualified: &qualified})
	if err != nil {
		t.Fatal(err)
	}
	file := &resources.Resource{Metadata: metadata}
	got, bad := inputBatchManifest(file, connectors.BatchOpenAI, endpoint, false)
	if bad != nil || got.LineCount != 2 || got.ManifestDigest != qualified.ManifestDigest {
		t.Fatalf("qualified manifest %+v %v", got, bad)
	}
	if _, bad := inputBatchManifest(file, connectors.BatchOpenAI, "/v1/embeddings", false); bad == nil || bad.Code != "resource_affinity" {
		t.Fatalf("endpoint mismatch %v", bad)
	}
	if _, bad := inputBatchManifest(file, connectors.BatchGeminiManaged, endpoint, false); bad == nil {
		t.Error("accepted incompatible adapter")
	}
	res := &resources.Resource{UpstreamID: "native", Metadata: []byte(`{"local_input_file_id":"local-file","upstream_model":"served"}`)}
	const result = `{"id":"native","status":"in_progress","input_file_id":"src","request_counts":{"total":2}}`
	refreshed, failure := refreshBatchMetadata(res, connectors.BatchOpenAI, []byte(result), 4096)
	var record batchRecord
	if failure != nil || refreshed.state != "in_progress" || json.Unmarshal(refreshed.metadata, &record) != nil ||
		record.LocalInputFileID != "local-file" {
		t.Fatalf("refresh %s %s %v", refreshed.state, refreshed.metadata, failure)
	}
	if _, bad := refreshBatchMetadata(res, connectors.BatchOpenAI, []byte(`{"id":"other","status":"in_progress"}`), 4096); bad == nil ||
		bad.Status != 502 {
		t.Fatalf("mismatched batch %v", bad)
	}
	if n := batchExpectedResults([]byte(result)); n == nil || *n != 2 {
		t.Fatalf("count %v", n)
	}
	for _, body := range []string{`{}`, `{"request_counts":{"total":-1}}`, `{"request_counts":{"total":0.1}}`} {
		if batchExpectedResults([]byte(body)) != nil {
			t.Errorf("trusted count in %s", body)
		}
	}
}
