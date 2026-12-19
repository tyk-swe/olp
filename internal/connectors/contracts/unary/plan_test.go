package unary

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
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
