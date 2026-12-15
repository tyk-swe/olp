package canonical

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestCanonicalEncodingPreservesExactNumbersAndArrayOrder(t *testing.T) {
	t.Parallel()
	const want = `{"a":[{"b":"é","z":true},null,9007199254740993,1.00,1e+0,-0],"q\"":{}}`
	for _, raw := range []string{want, ` { "q\"":{}, "\u0061": [ {"z": true, "b":"\u00e9"}, null, 9007199254740993,1.00,1e+0,-0 ] } `} {
		doc, err := oif.ParseJSONString(raw, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		first := doc.Root().MemberAt(0).Name
		if got := string(Encode(doc.Root())); got != want {
			t.Errorf("encoded %s, want %s", got, want)
		}
		if doc.Root().MemberAt(0).Name != first || doc.Raw() != raw {
			t.Fatal("encoding reordered source")
		}
	}
}
