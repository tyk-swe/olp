//go:build !wasip1

package plugin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/plugin/abi"
)

func TestManifestRequiresDeclaredCapabilities(t *testing.T) {
	tests := []struct {
		name   string
		plugin Plugin
	}{
		{
			name:   "guardrail without Guardrail interface",
			plugin: manifestOnly{manifest: Manifest{Name: "g", Version: "1.0.0", Capabilities: Capabilities{Guardrail: true}}},
		},
		{
			name:   "route_predicate without RoutePredicate interface",
			plugin: manifestOnly{manifest: Manifest{Name: "r", Version: "1.0.0", Capabilities: Capabilities{RoutePredicate: true}}},
		},
		{
			name:   "signing profile without Signer interface",
			plugin: manifestOnly{manifest: Manifest{Name: "s", Version: "1.0.0", Profiles: []Profile{{ID: "p", Signing: true}}}},
		},
		{
			name:   "grant profile without GrantEnroller interface",
			plugin: manifestOnly{manifest: Manifest{Name: "gr", Version: "1.0.0", Profiles: []Profile{{ID: "p", Grant: &GrantAuthentication{}}}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp := callPlugin(t, tc.plugin, abi.Request{Method: abi.MethodManifest})
			if resp.Error == nil || resp.Error.Code != CodeInternal {
				t.Fatalf("got %+v, want internal error", resp)
			}
		})
	}
}

func TestOptionsPassedDirectlyToProviderMethods(t *testing.T) {
	p := &optionsEcho{}
	params, err := json.Marshal(SignRequest{Profile: "acme", Options: map[string]string{"region": "eu"}, Method: "POST", URL: "https://api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	resp := callPlugin(t, p, abi.Request{Method: abi.MethodSign, Params: params})
	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
	var signed SignResult
	if err := json.Unmarshal(resp.Result, &signed); err != nil {
		t.Fatal(err)
	}
	if got := signed.Headers["X-Region"]; got != "eu" {
		t.Fatalf("got region %q, want eu", got)
	}
}

func callPlugin(t *testing.T, p Plugin, req abi.Request) abi.Response {
	t.Helper()
	previous := registered
	registered = p
	defer func() { registered = previous }()
	return handle(t.Context(), req)
}

type manifestOnly struct{ manifest Manifest }

func (m manifestOnly) Manifest() Manifest { return m.manifest }

type optionsEcho struct{}

func (*optionsEcho) Manifest() Manifest {
	return Manifest{Name: "echo", Version: "1.0.0", Profiles: []Profile{{ID: "acme", Signing: true}}}
}

func (*optionsEcho) Sign(_ context.Context, req SignRequest) (SignResult, error) {
	return SignResult{Headers: map[string]string{"X-Region": req.Options["region"]}}, nil
}
