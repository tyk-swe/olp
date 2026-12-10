package saml

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/identity"
)

func TestSAMLSignInRoleValidation(t *testing.T) {
	cfg := samlConfiguration{
		SAMLDefinition: SAMLDefinition{
			Enabled:         true,
			EmailAttribute:  "mail",
			GroupsAttribute: "memberOf",
			GroupMappings:   []identity.RoleMapping{{ClaimValue: "owners", Role: "owner"}},
		},
	}
	marshalFacts := func(f samlFacts) []byte {
		t.Helper()
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	validFacts := marshalFacts(samlFacts{
		Email:           "ada@example.com",
		Groups:          []string{"owners"},
		EmailAttribute:  "mail",
		GroupsAttribute: "memberOf",
	})

	if role := samlSignInRole(cfg, "saml", "viewer", validFacts); role != "owner" {
		t.Fatalf("SAML-managed role = %q, want owner", role)
	}
	if role := samlSignInRole(cfg, "local", "operator", validFacts); role != "operator" {
		t.Fatalf("locally-managed role = %q, want operator", role)
	}

	disabled := cfg
	disabled.Enabled = false
	if role := samlSignInRole(disabled, "local", "owner", validFacts); role != "" {
		t.Errorf("disabled SAML: got %q, want empty", role)
	}

	for name, raw := range map[string][]byte{
		"empty facts":     nil,
		"malformed JSON":  []byte("not-json"),
		"email attr diff": marshalFacts(samlFacts{Email: "ada@example.com", Groups: []string{"owners"}, EmailAttribute: "email", GroupsAttribute: "memberOf"}),
		"group attr diff": marshalFacts(samlFacts{Email: "ada@example.com", Groups: []string{"owners"}, EmailAttribute: "mail", GroupsAttribute: "groups"}),
		"no mapped group": marshalFacts(samlFacts{Email: "ada@example.com", Groups: []string{"other"}, EmailAttribute: "mail", GroupsAttribute: "memberOf"}),
	} {
		if role := samlSignInRole(cfg, "saml", "owner", raw); role != "" {
			t.Errorf("%s: got %q, want empty", name, role)
		}
	}
}
