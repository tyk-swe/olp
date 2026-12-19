package plugins

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/plugin/abi"
)

func sampleManifest() abi.Manifest {
	return abi.Manifest{
		Name:        "sample-plugin",
		Version:     "1.0.0",
		Description: "Sample provider plugin",
		Origins:     []string{"https://api.example.test"},
		Profiles: []abi.Profile{{
			ID:      "sample-chat",
			Label:   "Sample chat",
			Dialect: "openai-chat",
			Hosting: abi.Hosting{
				Address: "https://api.example.test/v1",
				Headers: map[string]string{"Authorization": "Bearer {credential}"},
			},
		}},
	}
}

func mustMarshalManifest(t *testing.T, m abi.Manifest) []byte {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDecodeManifestAcceptsValidManifests(t *testing.T) {
	t.Parallel()
	if _, err := decodeManifest(mustMarshalManifest(t, sampleManifest())); err != nil {
		t.Fatalf("provider manifest rejected: %v", err)
	}

	guardrailOnly := abi.Manifest{
		Name:         "guard-plugin",
		Version:      "2.0.0",
		Origins:      []string{},
		Capabilities: abi.Capabilities{Guardrail: true},
	}
	if _, err := decodeManifest(mustMarshalManifest(t, guardrailOnly)); err != nil {
		t.Fatalf("guardrail-only manifest rejected: %v", err)
	}

	routePredicateOnly := abi.Manifest{
		Name:         "route-plugin",
		Version:      "2.0.0",
		Origins:      []string{},
		Capabilities: abi.Capabilities{RoutePredicate: true},
	}
	if _, err := decodeManifest(mustMarshalManifest(t, routePredicateOnly)); err != nil {
		t.Fatalf("route-predicate-only manifest rejected: %v", err)
	}

	grantFactAddress := sampleManifest()
	grantFactAddress.Profiles[0].Grant = &abi.GrantAuthentication{Facts: []string{"base_url"}}
	grantFactAddress.Profiles[0].Hosting.Address = "{grant.base_url}/v1"
	if _, err := decodeManifest(mustMarshalManifest(t, grantFactAddress)); err != nil {
		t.Fatalf("grant-fact address manifest rejected: %v", err)
	}
}

func TestValidOrigin(t *testing.T) {
	t.Parallel()
	accepted := []string{
		"https://api.example.test",
		"http://api.example.test",
		"https://api.example.test:8443",
		"http://api.example.test:8080",
	}
	for _, origin := range accepted {
		if !validOrigin(origin) {
			t.Errorf("validOrigin(%q) = false, want true", origin)
		}
	}

	rejected := []string{
		"",
		"ftp://api.example.test",
		"https://API.example.test",
		"https://api.example.test/",
		"https://api.example.test/v1",
		"https://api.example.test?a=1",
		"https://user:pass@api.example.test",
		"https://api.example.test:443",
		"http://api.example.test:80",
		"https://api.example.test:0443",
		"https://api.example.test:0",
		"https://api.example.test:70000",
	}
	for _, origin := range rejected {
		if validOrigin(origin) {
			t.Errorf("validOrigin(%q) = true, want false", origin)
		}
	}
}
