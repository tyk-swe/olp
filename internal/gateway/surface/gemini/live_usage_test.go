package gemini

import (
	"errors"
	"math"
	"testing"

	"github.com/coder/websocket"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestModalitySharesSaturateOnOverflow(t *testing.T) {
	overflowing := &wire.Usage{}
	geminiLiveModality(overflowing, &gemini.LiveUsage{PromptDetails: []gemini.LiveUsageDetail{
		{Modality: "IMAGE", TokenCount: math.MaxInt64},
		{Modality: "VIDEO", TokenCount: math.MaxInt64},
	}})
	if overflowing.ImageInputTokens == nil || *overflowing.ImageInputTokens <= 0 {
		t.Errorf("overflowing image share = %v, want a saturated positive share", overflowing.ImageInputTokens)
	}
}

func TestStrictLiveRelayKeepsPolicyFailureWhenDeliveryStops(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
	st := liveRelay{x: x}
	_, complete, err := st.finalize(duplex.Result{
		FirstErr:       duplex.ErrAuthority,
		CloseCode:      websocket.StatusPolicyViolation,
		DeliveryFailed: true,
	})
	if complete || !errors.Is(err, duplex.ErrAuthority) {
		t.Fatalf("session complete = %v, error = %v, want policy failure", complete, err)
	}
}

func TestLiveSessionWithUnrecordedSearchesStaysUncertain(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{}
	st := liveRelay{x: x, maxBytes: 1 << 12}
	for _, frame := range []string{
		`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":3,"responseTokenCount":2,"totalTokenCount":5}}`,
		`{"serverContent":{"groundingMetadata":{"webSearchQueries":["a"]}}}`,
	} {
		if _, _, err := st.providerPayload([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	usage, complete, err := st.finalize(duplex.Result{CloseCode: websocket.StatusNormalClosure})
	if err != nil || usage == nil || complete {
		t.Fatalf("usage = %+v, complete = %v, error = %v, want incomplete observed usage", usage, complete, err)
	}
}

func TestUnmeteredCompletedTurnKeepsLiveSessionUsagePartial(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict}}
	st := liveRelay{x: x, maxBytes: 4096}
	metered := `{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":3,"responseTokenCount":2}}`
	for _, frame := range []string{metered, `{"serverContent":{"modelTurn":{"parts":[{"text":"answer"}]},"turnComplete":true}}`, metered} {
		if _, _, err := st.providerPayload([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	u, complete, err := st.finalize(duplex.Result{CloseCode: websocket.StatusNormalClosure})
	if err != nil || u == nil || u.InputTokens != 6 || u.OutputTokens != 4 || complete {
		t.Fatalf("usage %+v, complete %v, error %v", u, complete, err)
	}
}

func TestLiveRelayMergesSearchUsageAcrossTurns(t *testing.T) {
	t.Parallel()
	x := &kernel.Run{}
	x.Plan.Leg.Route = &routing.Route{}
	relay := liveRelay{x: x, maxBytes: 4096}
	for _, frame := range []string{
		`{"serverContent":{"groundingMetadata":{"webSearchQueries":["a","b"]}}}`,
		`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":3,"responseTokenCount":2}}`,
		`{"serverContent":{"groundingMetadata":{"webSearchQueries":["c"]},"turnComplete":true},"usageMetadata":{"promptTokenCount":4,"responseTokenCount":1}}`,
	} {
		if _, _, err := relay.providerPayload([]byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	got, complete, err := relay.finalize(duplex.Result{CloseCode: websocket.StatusNormalClosure})
	if err != nil || !complete || got == nil || got.InputTokens != 7 || got.OutputTokens != 3 ||
		got.ToolCalls["google_search_query"] != 3 || got.ToolCalls["google_search_prompt"] != 1 {
		t.Fatalf("merged usage %+v complete %t %v", got, complete, err)
	}
	if _, _, err := relay.providerPayload([]byte(`{"setupComplete":{}}`)); !errors.Is(err, duplex.ErrProtocol) {
		t.Fatalf("repeated setup %v", err)
	}
}
