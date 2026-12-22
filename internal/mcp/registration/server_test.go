package registration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

func validInput() Input {
	enabled := true
	return Input{Name: "tools", Enabled: &enabled}
}

func TestPrepareTrimsName(t *testing.T) {
	defaults, err := Prepare(Input{Name: "tools"}, &egress.Policy{})
	if err != nil || defaults.Enabled == nil || !*defaults.Enabled {
		t.Fatalf("enabled default = %v, %v", defaults.Enabled, err)
	}
	in := validInput()
	in.Name = "  tools  "
	prepared, err := Prepare(in, &egress.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Name != "tools" || in.Name != "  tools  " {
		t.Fatalf("prepared=%q input=%q", prepared.Name, in.Name)
	}

}

func TestPrepareRejections(t *testing.T) {
	price := func(v string) *string { return &v }
	limit := func(v int64) *int64 { return &v }
	cases := []struct {
		name   string
		mutate func(*Input)
		policy *egress.Policy
	}{
		{"blank name", func(in *Input) { in.Name = "   " }, &egress.Policy{}},
		{"missing egress policy", func(*Input) {}, nil},
		{"unknown transport", func(in *Input) { in.Transport = "carrier_pigeon" }, &egress.Policy{}},
		{"negative unit price", func(in *Input) { in.UnitPrice = price("-1") }, &egress.Policy{}},
		{"malformed unit price", func(in *Input) { in.UnitPrice = price("1.2.3") }, &egress.Policy{}},
		{"tool price with blank name", func(in *Input) { in.ToolPrices = map[string]string{"": "1"} }, &egress.Policy{}},
		{"calls above ceiling", func(in *Input) { in.CallsPerMinute = limit(routing.MaxToolCallsPerMinute + 1) }, &egress.Policy{}},
		{"zero calls limit", func(in *Input) { in.CallsPerMinute = limit(0) }, &egress.Policy{}},
		{"concurrency above ceiling", func(in *Input) { in.MaxConcurrency = limit(routing.MaxToolConcurrency + 1) }, &egress.Policy{}},
		{"stdio binding with endpoint", func(in *Input) {
			in.Stdio = &routing.MCPStdioBinding{Executable: "tool", Digest: strings.Repeat("0", 64)}
			in.Endpoint = "https://example.com/mcp"
		}, &egress.Policy{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.mutate(&in)
			if _, err := Prepare(in, tc.policy); err == nil {
				t.Fatalf("Prepare accepted %s", tc.name)
			}
		})
	}
}

func TestPrepareAcceptsPricedToolsAtCeilings(t *testing.T) {
	in := validInput()
	price := "0.25"
	calls := routing.MaxToolCallsPerMinute
	concurrency := routing.MaxToolConcurrency
	in.UnitPrice = &price
	in.ToolPrices = map[string]string{"lookup": "1.5"}
	in.CallsPerMinute = &calls
	in.MaxConcurrency = &concurrency
	if _, err := Prepare(in, &egress.Policy{}); err != nil {
		t.Fatalf("Prepare rejected values at the ceilings: %v", err)
	}
}

func TestPrepareRejectsTooManyToolPrices(t *testing.T) {
	in := validInput()
	in.ToolPrices = make(map[string]string, 129)
	for i := range 129 {
		in.ToolPrices[fmt.Sprintf("tool-%d", i)] = "1"
	}
	if _, err := Prepare(in, &egress.Policy{}); err == nil {
		t.Fatal("Prepare accepted more tool prices than the tool bound")
	}
}

func TestCredentialParsing(t *testing.T) {
	for _, raw := range []string{``, `null`, ` null `} {
		got, err := secrets.ParseBearer(json.RawMessage(raw))
		if err != nil || got != nil {
			t.Errorf("secrets.ParseBearer(%q) = %q, %v; want nil, nil", raw, got, err)
		}
	}
	got, err := secrets.ParseBearer(json.RawMessage(`"token"`))
	if err != nil || string(got) != "token" {
		t.Errorf("secrets.ParseBearer(string) = %q, %v", got, err)
	}
	for _, raw := range []string{`""`, `42`, `["token"]`, `"line\nbreak"`, `"` + strings.Repeat("a", 4097) + `"`} {
		if _, err := secrets.ParseBearer(json.RawMessage(raw)); err == nil {
			t.Errorf("Credential accepted %s", raw)
		}
	}
}

func TestServerSummaryPreservesMetadata(t *testing.T) {
	price, secret := "1.25", "private-id"
	for _, definition := range []Definition{
		{ID: "empty", ToolPrices: map[string]string{}},
		{
			ID: "server", ProjectID: "project", Name: "tools", Transport: "stdio", Enabled: true,
			Endpoint: "https://tools.example.com", HasCredential: true, ETag: "etag", RevisionID: "revision", Revision: 3,
			Catalog: &upstream.Catalog{Digest: "catalog-digest"}, CertifiedAt: time.Now().UTC(), RetiredAt: new(time.Now().UTC()),
			UnitPrice: &price, ToolPrices: map[string]string{"lookup": "2"}, CallsPerMinute: 42, MaxConcurrency: 4,
			PerKeyCallsPerMinute: 21, PerKeyMaxConcurrency: 2, OAuth: &routing.MCPOAuth{ClientID: "client"},
			Stdio: &routing.MCPStdioBinding{Executable: "tools", Digest: "executable-digest"}, Delegation: &routing.MCPDelegation{},
			CredentialID: &secret, DelegationKeyID: &secret, EntraClientSecretID: &secret,
		},
	} {
		t.Run(definition.ID, func(t *testing.T) {
			detail, err := json.Marshal(definition)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(summarize(definition))
			if err != nil {
				t.Fatal(err)
			}
			var fields, summary map[string]json.RawMessage
			if err := json.Unmarshal(detail, &fields); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &summary); err != nil {
				t.Fatal(err)
			}
			if len(summary) != len(fields)-1 || summary["catalog"] != nil {
				t.Fatalf("summary must omit only the catalog: %s", encoded)
			}
			for name, value := range fields {
				if name != "catalog" && string(summary[name]) != string(value) {
					t.Errorf("summary field %s = %s, want %s", name, summary[name], value)
				}
			}
		})
	}
}

func TestLimitsUpdateKeepsDisabledRegistration(t *testing.T) {
	t.Parallel()
	previous := &Definition{
		Name: "tools", Endpoint: "https://tools.invalid", Transport: string(routing.MCPStreamableHTTP), Enabled: false,
		CallsPerMinute: 42, MaxConcurrency: 4, PerKeyCallsPerMinute: 21, PerKeyMaxConcurrency: 2,
	}
	var input Input
	if err := json.Unmarshal([]byte(`{"max_concurrency":2}`), &input); err != nil {
		t.Fatal(err)
	}
	prepared, err := Prepare(mergeAbsentPricingAndLimits(input, previous), &egress.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if *prepared.Enabled || !limitsOnlyUpdate(prepared, previous) {
		t.Fatalf("limits update changed registration, enabled = %t", *prepared.Enabled)
	}
}

func TestCredentialAndDelegationRetention(t *testing.T) {
	t.Parallel()
	credID, keyID := "cred-1", "key-1"
	previous := &Definition{
		Endpoint:        "https://mcp.example/v1",
		CredentialID:    &credID,
		DelegationKeyID: &keyID,
		Delegation:      &routing.MCPDelegation{Issuer: "https://issuer.example", Audience: "mcp"},
	}
	if !CanRetainCredential(previous, "https://mcp.example/v1") {
		t.Fatal("expected credential retention when endpoint is unchanged")
	}
	if CanRetainCredential(previous, "https://attacker.example/v1") {
		t.Fatal("must not retain credential when endpoint changes")
	}
	s := &Server{}
	if _, err := s.saveCredential(t.Context(), nil, Input{Endpoint: "https://attacker.example/v1"}, previous, nil); err == nil {
		t.Fatal("saveCredential retained credential across endpoint change")
	}
	if got, err := s.saveCredential(t.Context(), nil, Input{Endpoint: "https://attacker.example/v1", Credential: json.RawMessage("null")}, previous, nil); err != nil || got != nil {
		t.Fatalf("explicit null credential on endpoint change = (%v, %v), want (nil, nil)", got, err)
	}
	if !CanRetainDelegationKey(previous, "https://mcp.example/v1", &routing.MCPDelegation{Issuer: "https://issuer.example", Audience: "mcp"}) {
		t.Fatal("expected delegation key retention when endpoint, issuer, and audience are unchanged")
	}
	for _, mutated := range []struct {
		endpoint string
		del      *routing.MCPDelegation
	}{
		{"https://attacker.example/v1", &routing.MCPDelegation{Issuer: "https://issuer.example", Audience: "mcp"}},
		{"https://mcp.example/v1", &routing.MCPDelegation{Issuer: "https://evil-issuer.example", Audience: "mcp"}},
		{"https://mcp.example/v1", &routing.MCPDelegation{Issuer: "https://issuer.example", Audience: "evil-aud"}},
	} {
		if CanRetainDelegationKey(previous, mutated.endpoint, mutated.del) {
			t.Fatalf("retained delegation key for mutated config %+v", mutated)
		}
		if _, err := s.saveDelegationKey(t.Context(), nil, Input{Endpoint: mutated.endpoint, Delegation: mutated.del}, previous); err == nil {
			t.Fatalf("saveDelegationKey retained key for mutated config %+v", mutated)
		}
	}
}
