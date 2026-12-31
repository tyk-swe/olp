package duplex

import (
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
)

func bedrockProvider() connectors.Config {
	return connectors.Config{
		Kind:            connectors.KindBedrock,
		VendorID:        "amazon-bedrock",
		ProfileID:       "bedrock-realtime",
		ProfileRevision: connectors.ProfileRevision,
		AuthMode:        connectors.AuthStatic,
		CloudRegion:     "us-east-1",
	}
}

func TestBedrockSetupAndObserverEnforceEventAllowlistAndUsageOrder(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{Provider: bedrockProvider(), Model: "amazon.nova-sonic-v1:0"})
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := Lookup(BedrockRealtime)
	if _, err := InspectProfileSetup(profile, []byte(`{"event":{"promptStart":{}}}`), 4096); err == nil {
		t.Fatal("Bedrock accepted initial frame other than sessionStart")
	}
	if _, err := InspectProfileSetup(profile, []byte(`{"event":{"sessionStart":{}}}`), 4096); err != nil {
		t.Fatalf("Bedrock rejected sessionStart: %v", err)
	}

	obs := tmpl.Observer(4096)
	if err := obs.ClientFrame([]byte(`{"event":{"unregisteredEvent":{}}}`)); err == nil {
		t.Fatal("Bedrock accepted unregistered client event")
	}
	if err := obs.ClientFrame([]byte(`{"event":{"audioInput":{"content":"AAAA"}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"event":{"completionStart":{}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"event":{"usageEvent":{"totalInputTokens":20,"totalOutputTokens":30,"totalTokens":50,"details":{"total":{"input":{"speechTokens":18},"output":{"speechTokens":25}}}}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"event":{"completionEnd":{}}}`)); err != nil {
		t.Fatal(err)
	}
	if !obs.Complete() {
		t.Fatal("Bedrock observer should be complete after completionStart -> usageEvent -> completionEnd")
	}
	u := obs.Usage()
	if u == nil || u.TotalTokens != 50 || u.AudioInputTokens == nil || *u.AudioInputTokens != 18 || u.AudioOutputTokens == nil || *u.AudioOutputTokens != 25 {
		t.Fatalf("Bedrock usage = %+v", u)
	}

	if err := obs.ClientFrame([]byte(`{"event":{"textInput":{"content":"more"}}}`)); err != nil {
		t.Fatal(err)
	}
	if obs.Complete() {
		t.Fatal("Bedrock observer stayed complete after uncovered client input following usageEvent")
	}
}

func vertexProvider() connectors.Config {
	return connectors.Config{
		Kind:            connectors.KindVertexAI,
		VendorID:        "google-vertex",
		ProfileID:       "vertex-realtime",
		ProfileRevision: connectors.ProfileRevision,
		Endpoint:        "https://us-central1-aiplatform.googleapis.com/v1/projects/audit-project/locations/us-central1/publishers/google",
		CloudRegion:     "us-central1",
		CloudProject:    "audit-project",
		AuthMode:        connectors.AuthServiceAccount,
	}
}

func TestVertexObserverZeroOutputTurnsCompleteAccounting(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{Provider: vertexProvider(), Model: "gemini-live-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	obs := tmpl.Observer(4096)

	if _, err := obs.ServerFrame([]byte(`{"setupComplete":{}}`)); err != nil {
		t.Fatal(err)
	}
	if err := obs.ClientFrame([]byte(`{"clientContent":{"turns":[{"role":"user","parts":[{"text":"hi"}]}],"turnComplete":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":10,"totalTokenCount":10}}`)); err != nil {
		t.Fatal(err)
	}
	if !obs.Complete() {
		t.Fatal("Vertex observer should be complete after zero-output turn")
	}
	u := obs.Usage()
	if u == nil || u.InputTokens != 10 || u.OutputTokens != 0 || u.TotalTokens != 10 {
		t.Fatalf("Vertex zero-output usage = %+v, want in=10 out=0 total=10", u)
	}

	// Second turn: thinking-only zero-output turn where usageMetadata follows turnComplete.
	if err := obs.ClientFrame([]byte(`{"clientContent":{"turns":[{"role":"user","parts":[{"text":"think"}]}],"turnComplete":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"serverContent":{"turnComplete":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":5,"toolUsePromptTokenCount":4,"thoughtsTokenCount":7,"totalTokenCount":31,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":12}]}}`)); err != nil {
		t.Fatal(err)
	}
	if !obs.Complete() {
		t.Fatal("Vertex observer should be complete after thinking-only zero-output turn")
	}
	u = obs.Usage()
	if u == nil || u.InputTokens != 34 || u.OutputTokens != 7 || u.TotalTokens != 41 {
		t.Fatalf("Vertex accumulated usage = %+v, want in=34 out=7 total=41", u)
	}
	if u.CachedInputTokens == nil || *u.CachedInputTokens != 5 {
		t.Fatalf("CachedInputTokens = %v, want 5", u.CachedInputTokens)
	}
	if u.ReasoningTokens == nil || *u.ReasoningTokens != 7 {
		t.Fatalf("ReasoningTokens = %v, want 7", u.ReasoningTokens)
	}
	if u.AudioInputTokens == nil || *u.AudioInputTokens != 12 {
		t.Fatalf("AudioInputTokens = %v, want 12", u.AudioInputTokens)
	}
}
