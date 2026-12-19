package interaction

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func toolTemplate(t *testing.T) *Template {
	t.Helper()
	provider := connectors.Config{
		Kind:              connectors.KindAnthropic,
		AuthMode:          connectors.AuthAPIKey,
		ProfileID:         "anthropic-messages",
		ProfileRevision:   connectors.ProfileRevision,
		OperationDefaults: map[string]connectors.DefaultSet{"generation": {Dialect: "anthropic-messages", Values: map[string]json.RawMessage{"max_tokens": []byte("256")}}},
	}
	tmpl, err := Compile(Config{Provider: provider, Model: "served"})
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func wantFailure(t *testing.T, err error, code, requirement string) {
	t.Helper()
	var failure *oif.Incompatibility
	if !errors.As(err, &failure) || failure.Code != code || failure.Requirement != requirement {
		t.Errorf("expected %s/%s, got %#v", code, requirement, err)
	}
}

const toolRequest = `{"model":"route","tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","minimum":1.00}}}],"messages":[{"role":"user","content":"find"}]}`

func toolContext(prior *Continuation) Context {
	return Context{AllowProviderState: true, DurableContinuation: true, ContinuationVersion: ContinuationV1, Continuation: prior}
}

func TestToolContractPreservesStrictness(t *testing.T) {
	t.Parallel()
	tmpl := toolTemplate(t)
	for _, value := range []string{"true", "false", `"true"`} {
		body := strings.Replace(toolRequest, `"parameters":`, `"strict":`+value+`,"parameters":`, 1)
		plan, err := tmpl.Bind(parseWireRequest(t, wire.Chat, "route", body), toolContext(nil))
		if value == `"true"` {
			wantFailure(t, err, "state_carrier", "exact_function_schema")
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := plan.Prepared().Document().Lookup("/tools/0/strict"); !ok || got.Raw() != value {
			t.Errorf("strict = %s, want %s", got.Raw(), value)
		}
	}
}
