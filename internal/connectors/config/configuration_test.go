package config

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/network"
)

func TestIdentityRoundTripAndRuntimeCredentials(t *testing.T) {
	t.Parallel()
	id := Identity[string]{
		Kind:             connectors.KindOpenAI,
		AuthMode:         connectors.AuthAPIKey,
		Endpoint:         "https://example.invalid",
		Deployment:       "deployment",
		CloudProject:     "project",
		APIVersion:       "v",
		ProfileID:        "profile",
		ProfileRevision:  "rev",
		CredentialSource: "configured",
		BatchStorage:     &connectors.BatchStorage{InputURIPrefix: "in"},
	}
	pointers := id.PointerIdentity()
	round := pointers.StringIdentity()
	if pointers.CloudRegion != nil || !reflect.DeepEqual(round, id) {
		t.Fatalf("round trip %+v", round)
	}
	cfg := pointers.Connector(Options[string]{VendorID: "local", SemanticHeaders: map[string]string{"Flag": "on"}}.PointerOptions(), nil, "runtime", "principal")
	if cfg.CredentialSource != "runtime" || cfg.ObservedPrincipal != "principal" || cfg.ProfileID != id.ProfileID ||
		cfg.CloudRegion != "" || cfg.Endpoint != id.Endpoint || cfg.VendorID != "local" || cfg.SemanticHeaders["Flag"] != "on" {
		t.Fatal("runtime identity or options lost")
	}
	pointers.BatchStorage.InputURIPrefix = "out"
	*pointers.CloudProject = "other"
	if id.BatchStorage.InputURIPrefix != "in" || round.BatchStorage.InputURIPrefix != "in" || round.CloudProject != "project" {
		t.Fatal("identity conversions shared storage")
	}
}

func TestOptionsConversionsIsolateNestedValues(t *testing.T) {
	t.Parallel()
	fixture := func() Options[*string] {
		return Options[*string]{
			VendorID:                 new("local"),
			CredentialHeaders:        []string{"Header"},
			DocumentURIPrefixes:      []string{"docs"},
			TuningDatasetURIPrefixes: []string{"data"},
			Network:                  &network.Options{MaxIdleConns: new(3)},
			SemanticHeaders:          map[string]string{"flag": "on"},
			QuerySettings:            map[string]string{"q": "a"},
			PluginOptions:            map[string]string{"key": "value"},
			Models:                   map[string]json.RawMessage{"m": []byte("123")},
			OperationDefaults:        map[string]connectors.DefaultSet{"op": {Values: map[string]json.RawMessage{"n": []byte("2")}}},
			Bindings:                 map[string]connectors.Binding{"m": {Defaults: map[string]connectors.DefaultSet{"op": {NativeOptions: map[string]json.RawMessage{"n": []byte("4")}}}}},
		}
	}
	original := fixture()
	strings := original.StringOptions()
	pointers := strings.PointerOptions()
	for _, copy := range []Options[*string]{original.Clone(), pointers} {
		if !reflect.DeepEqual(copy, fixture()) {
			t.Fatal("options lost during conversion")
		}
		*copy.VendorID = "other"
		*copy.Network.MaxIdleConns = 5
		copy.CredentialHeaders[0] = "other"
		copy.DocumentURIPrefixes[0] = "other"
		copy.TuningDatasetURIPrefixes[0] = "other"
		copy.SemanticHeaders["flag"] = "off"
		delete(copy.QuerySettings, "q")
		delete(copy.PluginOptions, "key")
		copy.Models["m"][0] = '9'
		copy.OperationDefaults["op"].Values["n"][0] = '9'
		copy.Bindings["m"].Defaults["op"].NativeOptions["n"][0] = '9'
		if !reflect.DeepEqual(original, fixture()) || !reflect.DeepEqual(strings, fixture().StringOptions()) {
			t.Fatal("shared mutable options")
		}
	}
	strings.Models["m"][0] = '8'
	if !reflect.DeepEqual(original, fixture()) || (Options[string]{}).PointerOptions().VendorID != nil {
		t.Fatal("string conversion leaked state or invented vendor")
	}
}
