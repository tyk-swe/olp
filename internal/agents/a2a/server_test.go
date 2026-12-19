package a2a_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/tyk-swe/olp/inference"
)

func TestGeneratedA2ANumericIDsRoundTrip(t *testing.T) {
	for _, id := range []string{"16777217", "9007199254740993", "123.456789123456789"} {
		t.Run(id, func(t *testing.T) {
			data := []byte(`{"jsonrpc":"2.0","id":` + id + `}`)
			var request inference.A2ARequest
			if err := json.Unmarshal(data, &request); err != nil {
				t.Fatal(err)
			}
			requestID, err := request.Id.AsA2ARequestId1()
			if err != nil {
				t.Fatal(err)
			}
			var outgoing inference.A2ARequest_Id
			if err := outgoing.FromA2ARequestId1(requestID); err != nil {
				t.Fatal(err)
			}
			wireID, err := json.Marshal(outgoing)
			if err != nil || string(wireID) != id {
				t.Errorf("encoded request ID = %s, error = %v, want %s", wireID, err, id)
			}
			var response inference.A2AResponse
			if err := json.Unmarshal(data, &response); err != nil {
				t.Fatal(err)
			}
			responseID, err := response.Id.AsA2AResponseId1()
			if err != nil || fmt.Sprint(responseID) != id {
				t.Errorf("decoded response ID = %v, error = %v, want %s", responseID, err, id)
			}
		})
	}
}
