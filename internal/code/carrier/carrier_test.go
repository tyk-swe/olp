package carrier_test

import (
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code/carrier"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type digester struct{}

func (digester) Digest(p secrets.DigestPurpose, owner string) []byte {
	sum := sha256.Sum256([]byte(p.String() + owner))
	return sum[:]
}

func TestReasoningCarrier(t *testing.T) {
	key := func(route, apiKey, adapter string) cipher.AEAD {
		t.Helper()
		aead, err := carrier.Key(digester{}, route, apiKey, adapter)
		if err != nil {
			t.Fatal(err)
		}
		return aead
	}
	aead := key("route", "key", "adapter")
	payload := carrier.Payload{Account: "account", Model: "model", Items: []carrier.Item{{Native: json.RawMessage(`{"type":"reasoning"}`), Before: "call"}}}
	envelope, ok := carrier.Seal(aead, payload)
	if !ok {
		t.Fatal("seal failed")
	}
	got, ok := carrier.Open(aead, envelope)
	if !ok || !reflect.DeepEqual(got, payload) {
		t.Fatalf("opened %+v, ok=%t", got, ok)
	}
	for _, other := range []cipher.AEAD{key("other", "key", "adapter"), key("route", "other", "adapter"), key("route", "key", "other")} {
		if _, ok := carrier.Open(other, envelope); ok {
			t.Fatal("opened for another owner")
		}
	}
	pos := len(envelope) / 2
	replacement := "A"
	if envelope[pos] == 'A' {
		replacement = "B"
	}
	for _, invalid := range []string{envelope[:pos] + replacement + envelope[pos+1:], envelope[:pos]} {
		if _, ok := carrier.Open(aead, invalid); ok {
			t.Fatal("opened damaged envelope")
		}
	}
	if _, ok := carrier.Seal(aead, carrier.Payload{Account: strings.Repeat("a", carrier.MaxPayload), Items: payload.Items}); ok {
		t.Fatal("sealed oversized payload")
	}
}
