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
