package promotion

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
)

func TestBindingClaims(t *testing.T) {
	t.Parallel()

	reference := contract.ExternalCredentialReference{Store: "gcp", SecretId: "projects/p/secrets/key", Version: "7", Field: new("token")}
	req := contract.ConfigurationPromotionRequest{
		SecretBindings:             &map[string]string{"local": "value"},
		ExternalCredentialBindings: &map[string]contract.ExternalCredentialReference{"remote": reference},
	}
	b, err := ParseBindings(req)
	if err != nil || !b.HasExternal() || b["local"] != (Sealed{Secret: "value"}) {
		t.Fatalf("binding kinds: %v", err)
	}
	remote, ok := b["remote"].(External)
	if !ok || remote.Reference.Field != "token" || remote.Reference.Version != "7" || ValidateExternal(remote.Reference) != nil {
		t.Fatal("external reference lost its version or field")
	}
	claims := BearerClaims([]Ref{"local"})
	if Claimed(b, claims) == nil || Claimed(b, BearerClaims([]Ref{"remote"})) == nil {
		t.Fatal("accepted unclaimed or bearer-bound external reference")
	}
	allow := Claim{Ref: "remote", Accept: func(c Credential) error { return ValidateExternal(c.(External).Reference) }}
	if err := Claimed(b, append(claims, allow)); err != nil {
		t.Fatal(err)
	}
	if Claimed(b, []Claim{allow, {Ref: "remote", Accept: AcceptBearer}}) == nil {
		t.Error("ignored second consumer of shared reference")
	}
	req.SecretBindings = &map[string]string{"remote": "value"}
	if _, err := ParseBindings(req); err == nil {
		t.Error("accepted conflicting binding sources")
	}
	for _, value := range []string{"", "a\nb", "a\x00", strings.Repeat("x", 4097)} {
		if Claimed(Bindings{"local": Sealed{Secret: value}}, claims) == nil {
			t.Error("accepted invalid bearer")
		}
	}
}
