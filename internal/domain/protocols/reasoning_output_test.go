package protocols

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func outObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func outArray(value any) []any {
	array, _ := value.([]any)
	return array
}

func decodedJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUnaryReasoningStaysWithinItsCandidate(t *testing.T) {
	t.Parallel()
	body := []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"one plan","thought":true},{"text":"one"}]},"finishReason":"STOP"},{"index":1,"content":{"role":"model","parts":[{"text":"two plan","thought":true},{"text":"two"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}`)
	completion, err := Decode(wire.Gemini, wire.Chat, body, "route", "")
	if err != nil {
		t.Fatal(err)
	}
	choices := outArray(decodedJSON(t, completion.Body)["choices"])
	for i, want := range [][2]string{{"one plan", "one"}, {"two plan", "two"}} {
		message := outObject(outObject(choices[i])["message"])
		if message["reasoning_content"] != want[0] || message["content"] != want[1] {
			t.Fatalf("choice %d message=%v", i, message)
		}
	}
}
