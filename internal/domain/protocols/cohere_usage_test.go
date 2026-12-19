package protocols

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestCohereUsageBillsTheBilledUnits(t *testing.T) {
	t.Parallel()
	body := `{"id":"cohere-1","finish_reason":"COMPLETE","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]},"usage":{"billed_units":{"input_tokens":11.0,"output_tokens":7},"tokens":{"input_tokens":213,"output_tokens":7}}}`
	c, err := Decode(wire.CohereChat, wire.Chat, []byte(body), "route", "")
	if err != nil {
		t.Fatal(err)
	}
	assertUsageJSON(t, c.Usage, `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`)
	for _, usage := range []string{`{}`, `{"tokens":{"input_tokens":1,"output_tokens":1}}`, `{"billed_units":{"input_tokens":1}}`} {
		invalid := `{"id":"cohere-1","finish_reason":"COMPLETE","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]},"usage":` + usage + `}`
		if _, err := Decode(wire.CohereChat, wire.Chat, []byte(invalid), "route", ""); err == nil {
			t.Fatalf("accepted usage without billed units: %s", usage)
		}
	}
}
