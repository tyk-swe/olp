package unary

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func TestNativeIdentityDefaultsSemanticHeadersAndModelBinding(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindOpenAI,
			VendorID:        "openai",
			ProfileID:       "openai-moderation",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://api.openai.com/v1",
		},
		ProviderID: "prov-1",
		RevisionID: "rev-1",
		Model:      "omni-moderation-2026",
		Operation:  "moderation",
	})
	if err != nil {
		t.Fatalf("Compile moderation failed: %v", err)
	}

	req, err := Parse("openai-moderation", []byte(`{"model":"moderation-route","input":"check this text"}`), 4096)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	plan, err := tmpl.Bind(req, Context{Route: "moderation-route"})
	if err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	if plan.Method() != http.MethodPost || plan.Estimate() < 1 {
		t.Fatalf("Method=%s Estimate=%d", plan.Method(), plan.Estimate())
	}
	var sent map[string]any
	if err := json.Unmarshal(plan.WireBody(), &sent); err != nil || sent["model"] != "omni-moderation-2026" {
		t.Fatalf("bound wire body = %s, err=%v", plan.WireBody(), err)
	}

	decoded, err := plan.Decode([]byte(`{"id":"modr-1","model":"omni-moderation-2026","results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"hate":0.01}}]}`))
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	var clientBody map[string]any
	if err := json.Unmarshal(decoded.Body, &clientBody); err != nil || clientBody["model"] != "moderation-route" {
		t.Fatalf("client result model = %v, want moderation-route", clientBody["model"])
	}

	if _, err := tmpl.Bind(req, Context{Route: "other-route"}); err == nil {
		t.Fatal("Bind accepted source model disagreeing with selected route")
	}

	headers := http.Header{}
	headers.Set("Idempotency-Key", "idem-1")
	headers.Set("OpenAI-Project", "proj-caller")
	if _, err := tmpl.Bind(req, Context{Route: "moderation-route", Headers: headers}); err != nil {
		t.Fatalf("Bind rejected standard SDK headers: %v", err)
	}
}

func TestQualifiedCrossDialectMappingGetQueryTransportAndDualGuardrailInspection(t *testing.T) {
	t.Parallel()
	braveTmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindOpenAICompatible,
			VendorID:        "brave",
			ProfileID:       "brave-search",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://api.search.brave.com",
		},
		ProviderID: "prov-brave",
		RevisionID: "rev-brave",
		Model:      "brave-web",
		Operation:  "search",
	})
	if err != nil {
		t.Fatalf("Compile brave-search failed: %v", err)
	}

	source, err := Parse("perplexity-search", []byte(`{"query":"distributed consensus","max_results":2}`), 4096)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := braveTmpl.Bind(source, Context{Route: "web-search"})
	if err != nil {
		t.Fatalf("Bind Perplexity->Brave failed: %v", err)
	}
	if plan.Receipt().Class != "qualified_interaction" || plan.Method() != http.MethodGet || plan.WireBody() != nil {
		t.Fatalf("Receipt.Class=%s Method=%s WireBody=%v", plan.Receipt().Class, plan.Method(), plan.WireBody())
	}
	reqURL, err := plan.RequestURL()
	if err != nil || !strings.Contains(reqURL, "q=distributed+consensus") || !strings.Contains(reqURL, "count=2") {
		t.Fatalf("RequestURL = %q, err=%v", reqURL, err)
	}

	inTexts, err := plan.GuardrailInput()
	if err != nil || len(inTexts) != 2 {
		t.Fatalf("mapped GuardrailInput = %+v, err=%v (want target + source query texts)", inTexts, err)
	}

	res, err := plan.Decode([]byte(`{"web":{"results":[{"title":"Raft","url":"https://raft.github.io","description":"consensus algorithm"}]}}`))
	if err != nil {
		t.Fatalf("Decode Brave->Perplexity failed: %v", err)
	}
	outTexts, err := plan.GuardrailOutput(res)
	if err != nil || len(outTexts) < 4 {
		t.Fatalf("mapped GuardrailOutput = %+v, err=%v", outTexts, err)
	}
	var projected struct {
		ID      string `json:"id"`
		Results []struct {
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal(res.Body, &projected); err != nil || !strings.HasPrefix(projected.ID, "search_") || len(projected.Results) != 1 || projected.Results[0].Snippet != "consensus algorithm" {
		t.Fatalf("projected Perplexity body = %s", res.Body)
	}
}

func TestDocumentEgressStorageScopeAndSameOriginPollLocationEnforcement(t *testing.T) {
	t.Parallel()
	vertexTmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:                connectors.KindVertexAI,
			VendorID:            "google-vertex",
			ProfileID:           "vertex-document-processing-ocr",
			ProfileRevision:     connectors.ProfileRevision,
			AuthMode:            connectors.AuthServiceAccount,
			CloudProject:        "demo-proj",
			CloudRegion:         "us",
			DocumentURIPrefixes: []string{"gs://allowed-bucket/docs/"},
		},
		ProviderID: "prov-vocr",
		RevisionID: "rev-vocr",
		Model:      "proc-1",
		Operation:  "ocr",
	})
	if err != nil {
		t.Fatalf("Compile Vertex OCR failed: %v", err)
	}
	outsideGCS, err := Parse("vertex-document-processing-ocr", []byte(`{"gcsDocument":{"gcsUri":"gs://evil-bucket/doc.pdf","mimeType":"application/pdf"}}`), 4096)
	if err != nil {
		t.Fatal(err)
	}
	var incompatible *oif.Incompatibility
	if _, err := vertexTmpl.Bind(outsideGCS, Context{Route: "vocr-route"}); !errors.As(err, &incompatible) || incompatible.Code != "storage_scope" {
		t.Fatalf("disallowed GCS prefix error = %v, want storage_scope", err)
	}

	ocrTmpl, err := Compile(Config{
		Provider: connectors.Config{
			Kind:            connectors.KindOpenAICompatible,
			VendorID:        "azure-document-intelligence",
			ProfileID:       "azure-document-intelligence-ocr",
			ProfileRevision: connectors.ProfileRevision,
			AuthMode:        connectors.AuthAPIKey,
			Endpoint:        "https://docintel.cognitiveservices.azure.com",
		},
		ProviderID:                    "prov-ocr",
		RevisionID:                    "rev-ocr",
		Model:                         "prebuilt-read",
		Operation:                     "ocr",
		AllowProviderFetchedDocuments: false,
	})
	if err != nil {
		t.Fatalf("Compile Azure OCR failed: %v", err)
	}

	fetchedURI, err := Parse("azure-document-intelligence-ocr", []byte(`{"model":"ocr-route","urlSource":"https://allowed.blob.core.windows.net/docs/invoice.pdf"}`), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ocrTmpl.Bind(fetchedURI, Context{Route: "ocr-route"}); !errors.As(err, &incompatible) || incompatible.Code != "content_egress" {
		t.Fatalf("provider-fetched disabled error = %v, want content_egress", err)
	}

	enabledCfg := ocrTmpl.config
	enabledCfg.AllowProviderFetchedDocuments = true
	enabledTmpl, err := Compile(enabledCfg)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := enabledTmpl.Bind(fetchedURI, Context{Route: "ocr-route"})
	if err != nil {
		t.Fatalf("Bind allowed OCR URL failed: %v", err)
	}
	if plan.Transport() != operations.TransportPoll202 {
		t.Fatalf("Transport = %s, want poll_202", plan.Transport())
	}

	submitURL := "https://docintel.cognitiveservices.azure.com/documentintelligence/documentModels/prebuilt-read:analyze?api-version=2024-11-30"
	goodHeaders := http.Header{}
	goodHeaders.Set("Operation-Location", "https://docintel.cognitiveservices.azure.com/documentintelligence/documentModels/prebuilt-read/analyzeResults/op-1?api-version=2024-11-30")
	if loc, err := plan.PollLocation(submitURL, goodHeaders); err != nil || loc == "" {
		t.Fatalf("same-origin PollLocation failed: (%q, %v)", loc, err)
	}

	crossOrigin := http.Header{}
	crossOrigin.Set("Operation-Location", "https://attacker.example/analyzeResults/op-1")
	if _, err := plan.PollLocation(submitURL, crossOrigin); err == nil {
		t.Fatal("PollLocation accepted cross-origin Operation-Location header")
	}

	withFragment := http.Header{}
	withFragment.Set("Operation-Location", (&url.URL{Scheme: "https", Host: "docintel.cognitiveservices.azure.com", Path: "/op", Fragment: "frag"}).String())
	if _, err := plan.PollLocation(submitURL, withFragment); err == nil {
		t.Fatal("PollLocation accepted URL with fragment")
	}
}
