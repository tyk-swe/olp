package duplex

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
)

func xaiProvider() connectors.Config {
	return connectors.Config{
		Kind:            connectors.KindOpenAICompatible,
		VendorID:        "xai",
		ProfileID:       "xai-realtime",
		ProfileRevision: connectors.ProfileRevision,
		AuthMode:        connectors.AuthAPIKey,
		Endpoint:        "https://api.x.ai/v1",
	}
}

func vertexProvider() connectors.Config {
	return connectors.Config{
		Kind:            connectors.KindVertexAI,
		VendorID:        "google-vertex",
		ProfileID:       "vertex-realtime",
		ProfileRevision: connectors.ProfileRevision,
		AuthMode:        connectors.AuthServiceAccount,
		Endpoint:        "https://us-central1-aiplatform.googleapis.com",
		CloudProject:    "demo-project",
		CloudRegion:     "us-central1",
	}
}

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

func TestCompileRejectsNonDuplexProfilesHandshakeOverridesAndRealtimeDefaults(t *testing.T) {
	t.Parallel()
	for _, cfg := range []Config{
		{Provider: xaiProvider(), Model: "grok-voice"},
		{Provider: vertexProvider(), Model: "gemini-live-2.5"},
		{Provider: bedrockProvider(), Model: "amazon.nova-sonic-v1:0"},
	} {
		if _, err := Compile(cfg); err != nil {
			t.Fatalf("Compile(%s) rejected valid duplex config: %v", cfg.Provider.ProfileID, err)
		}
	}

	withHeader := xaiProvider()
	withHeader.SemanticHeaders = map[string]string{"X-Custom": "1"}
	if _, err := Compile(Config{Provider: withHeader, Model: "grok-voice"}); err == nil {
		t.Fatal("Compile accepted SemanticHeaders on native duplex profile")
	}

	withDefaults := xaiProvider()
	withDefaults.OperationDefaults = map[string]connectors.DefaultSet{
		"realtime": {Values: map[string]json.RawMessage{"temperature": json.RawMessage("0.5")}},
	}
	if _, err := Compile(Config{Provider: withDefaults, Model: "grok-voice"}); err == nil {
		t.Fatal("Compile accepted OperationDefaults on opaque duplex events")
	}
}

func TestXAIObserverTracksTurnBoundariesDurationBillingAndTextItems(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{Provider: xaiProvider(), Model: "grok-voice"})
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := Lookup(XAIRealtime)
	txSetup, err := InspectProfileSetup(profile, []byte(`{"type":"session.update","session":{"type":"transcription"}}`), 4096)
	if err != nil || !txSetup.TranscriptionOnly {
		t.Fatalf("InspectProfileSetup transcription = (%+v, %v)", txSetup, err)
	}
	if err := AdmitProfileSetup(profile, txSetup); err == nil {
		t.Fatal("AdmitProfileSetup admitted transcription-only session on profile without declaration")
	}

	obs := tmpl.Observer(4096)
	if err := tmpl.ObserveSetupFrame(obs, []byte(`{"type":"session.update","session":{"turn_detection":null}}`)); err != nil {
		t.Fatal(err)
	}
	if err := obs.ClientFrame([]byte(`{"type":"input_audio_buffer.append","audio":"AAAA"}`)); err != nil {
		t.Fatal(err)
	}
	if err := obs.ClientFrame([]byte(`{"type":"response.create"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"type":"response.created","response":{"id":"resp_1"}}`)); err != nil {
		t.Fatal(err)
	}
	if !obs.PendingResponse() || obs.Complete() {
		t.Fatal("observer should report pending and incomplete before response.done")
	}
	if _, err := obs.ServerFrame([]byte(`{"type":"response.done","response":{"id":"resp_1","usage":{"input_tokens":10,"output_tokens":15,"billable_audio_seconds":2.5}}}`)); err != nil {
		t.Fatal(err)
	}
	if !obs.Complete() {
		t.Fatal("observer should be complete after turn-billed response.done covers input")
	}
	usage := obs.Usage()
	if usage == nil || usage.InputTokens != 10 || usage.OutputTokens != 15 || usage.TotalTokens != 25 || usage.MediaUnits == nil || *usage.MediaUnits != "2.5" {
		t.Fatalf("xAI usage = %+v", usage)
	}

	if err := obs.ClientFrame([]byte(`{"type":"conversation.item.create","item":{"type":"message","content":[{"type":"input_text","text":"unmetered"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if obs.Complete() {
		t.Fatal("observer remained complete after billable client text item")
	}
}

func TestVertexSetupAndObserverEnforceAliasesModelBindingAndDelayedTurnUsage(t *testing.T) {
	t.Parallel()
	tmpl, err := Compile(Config{Provider: vertexProvider(), Model: "gemini-live-2.5"})
	if err != nil {
		t.Fatal(err)
	}
	if !tmpl.SetupAck() {
		t.Fatal("VertexRealtime must require SetupAck")
	}
	profile, _ := Lookup(VertexRealtime)

	setupFrame := []byte(`{"setup":{"model":"projects/p/locations/us-central1/publishers/google/models/gemini-live-2.5","inputAudioTranscription":{},"generationConfig":{"responseModalities":[]}}}`)
	setup, err := InspectProfileSetup(profile, setupFrame, 4096)
	if err != nil || setup.Model != "gemini-live-2.5" || !setup.TranscriptionOnly {
		t.Fatalf("InspectProfileSetup Vertex = (%+v, %v)", setup, err)
	}
	bound, err := tmpl.BindSetup(setupFrame, "projects/demo-project/locations/us-central1/publishers/google/models/gemini-live-2.5")
	if err != nil {
		t.Fatalf("BindSetup failed: %v", err)
	}
	var decoded struct {
		Setup struct {
			Model string `json:"model"`
		} `json:"setup"`
	}
	if err := json.Unmarshal(bound, &decoded); err != nil || decoded.Setup.Model != "projects/demo-project/locations/us-central1/publishers/google/models/gemini-live-2.5" {
		t.Fatalf("BindSetup model = %+v, err=%v", decoded, err)
	}

	invalidSetups := map[string]string{
		"ambiguous camel and snake aliases":    `{"setup":{"model":"gemini-live-2.5","generationConfig":{},"generation_config":{}}}`,
		"session resumption handle supplied":   `{"setup":{"model":"gemini-live-2.5","sessionResumption":{"handle":"tok"}}}`,
		"transcription alongside audio output": `{"setup":{"model":"gemini-live-2.5","inputAudioTranscription":{},"generationConfig":{"responseModalities":["AUDIO"]}}}`,
	}
	for name, raw := range invalidSetups {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := InspectProfileSetup(profile, []byte(raw), 4096); err == nil {
				t.Fatalf("InspectProfileSetup accepted invalid setup: %s", name)
			}
		})
	}

	obs := tmpl.Observer(8192)
	sf, err := obs.ServerFrame([]byte(`{"setupComplete":{}}`))
	if err != nil || !sf.SetupComplete {
		t.Fatalf("first setupComplete = (%+v, %v)", sf, err)
	}
	if _, err := obs.ServerFrame([]byte(`{"setupComplete":{}}`)); err == nil {
		t.Fatal("duplicate setupComplete accepted")
	}

	if err := obs.ClientFrame([]byte(`{"clientContent":{"turns":[{"role":"user","parts":[{"text":"hi"}]}],"turnComplete":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := obs.ServerFrame([]byte(`{"serverContent":{"modelTurn":{"parts":[{"text":"hello"}]},"turnComplete":true}}`)); err != nil {
		t.Fatal(err)
	}
	if obs.Complete() {
		t.Fatal("Vertex observer reported complete before delayed usageMetadata arrived")
	}
	if _, err := obs.ServerFrame([]byte(`{"usageMetadata":{"promptTokenCount":8,"CandidatesTokenCount":0,"responseTokenCount":12,"thoughtsTokenCount":3,"totalTokenCount":23,"promptTokensDetails":[{"modality":"AUDIO","tokenCount":4}]}}`)); err != nil {
		t.Fatalf("delayed usageMetadata frame failed: %v", err)
	}
	if !obs.Complete() {
		t.Fatal("Vertex observer should be complete once delayed turn usage flushes")
	}
	u := obs.Usage()
	if u == nil || u.InputTokens != 8 || u.OutputTokens != 15 || u.TotalTokens != 23 || u.AudioInputTokens == nil || *u.AudioInputTokens != 4 {
		t.Fatalf("Vertex usage = %+v", u)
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
