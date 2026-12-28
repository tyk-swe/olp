package providers

import (
	"encoding/json"
	"testing"
)

func TestSlotReplyMarshalsUnsetSupplyFieldsAsNull(t *testing.T) {
	t.Parallel()

	reply := slotRow{
		ID:       "018f1f77-9823-7b8a-b847-3658e91e4d03",
		Name:     "primary",
		Enabled:  true,
		Priority: 10,
		Weight:   1,
	}.reply()

	raw, err := json.Marshal(reply)
	if err != nil {
		t.Fatalf("json.Marshal(slotReply) returned error: %v", err)
	}

	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal returned error: %v", err)
	}

	for _, field := range []string{"daily_cost_limit", "monthly_cost_limit", "priority_shares", "saturation_percent"} {
		val, ok := decoded[field]
		if !ok {
			t.Fatalf("expected JSON key %q to be present in %s", field, raw)
		}
		if string(val) != "null" {
			t.Fatalf("expected JSON key %q to be null, got %s", field, val)
		}
	}

	if string(decoded["id"]) != `"018f1f77-9823-7b8a-b847-3658e91e4d03"` || string(decoded["name"]) != `"primary"` {
		t.Fatalf("expected promoted slotFields id/name in %s", raw)
	}
}
