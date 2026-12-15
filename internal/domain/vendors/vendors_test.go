package vendors

import (
	"reflect"
	"slices"
	"testing"
)

func TestSoleSpeakerNamesNoVendorForADialectAnotherVendorSpeaks(t *testing.T) {
	t.Parallel()
	for _, c := range All() {
		for _, dialect := range c.Dialects {
			if sole, named := SoleSpeaker(dialect); named && sole != c.ID {
				t.Errorf("SoleSpeaker(%q) = %q, and %s speaks it too", dialect, sole, c.ID)
			}
		}
	}
}

func TestCatalogQueriesIsolateInternalState(t *testing.T) {
	t.Parallel()
	for _, c := range All() {
		if len(c.Headers) > 0 {
			headers := HeadersFor(c.ID)
			headers["X-Test-Mutated"] = "1"
			if _, leaked := HeadersFor(c.ID)["X-Test-Mutated"]; leaked {
				t.Fatalf("HeadersFor(%q) leaked mutation back into catalog", c.ID)
			}
			looked, ok := Lookup(c.ID)
			if !ok {
				t.Fatalf("Lookup(%q) failed", c.ID)
			}
			looked.Headers["X-Test-Mutated-Lookup"] = "1"
			if _, leaked := HeadersFor(c.ID)["X-Test-Mutated-Lookup"]; leaked {
				t.Fatalf("Lookup(%q).Headers leaked mutation back into catalog", c.ID)
			}
			break
		}
	}
	for _, c := range All() {
		if len(c.MediaWires) > 0 {
			looked, _ := Lookup(c.ID)
			looked.MediaWires["x_test_mutated"] = "mutated"
			if got := MediaWire(c.ID, "x_test_mutated"); got != "" {
				t.Fatalf("Lookup(%q).MediaWires leaked mutation back into catalog: %q", c.ID, got)
			}
			break
		}
	}
	for _, c := range All() {
		if len(c.ErrorClasses) > 0 {
			original := c.ErrorClasses[0].Class
			looked, _ := Lookup(c.ID)
			looked.ErrorClasses[0].Class = "mutated"
			if got := ErrorClassesFor(c.ID)[0].Class; got != original {
				t.Fatalf("Lookup(%q).ErrorClasses leaked mutation: got %q, want %q", c.ID, got, original)
			}
			break
		}
	}
	for _, c := range All() {
		if c.Credential != nil {
			original := c.Credential.Header
			looked, _ := Lookup(c.ID)
			looked.Credential.Header = "X-Mutated"
			if got, _ := CredentialFor(c.ID); got.Header != original {
				t.Fatalf("Lookup(%q).Credential leaked mutation: got %q, want %q", c.ID, got.Header, original)
			}
			break
		}
	}
	for _, c := range All() {
		if c.BatchWindow != nil {
			original := c.BatchWindow.MaxHours
			looked, _ := Lookup(c.ID)
			looked.BatchWindow.MaxHours = 9999
			if got, _ := BatchWindowFor(c.ID); got.MaxHours != original {
				t.Fatalf("Lookup(%q).BatchWindow leaked mutation: got %d, want %d", c.ID, got.MaxHours, original)
			}
			break
		}
	}
}

func TestCatalogCapabilitiesAndShapes(t *testing.T) {
	t.Parallel()
	for _, c := range All() {
		if kind, ok := Kind(c.ID); !ok || kind != c.Connector || c.KindDefault && DefaultFor(kind) != c.ID {
			t.Errorf("connector mismatch for %s", c.ID)
		}
		for _, op := range append(slices.Clone(c.Operations), "unregistered-operation") {
			name, shape, ok := Shape(c.ID, op)
			want := c.Requests[op]
			want.Unsupported = slices.Concat(c.Unsupported, want.Unsupported)
			if !ok || name != c.Name || !reflect.DeepEqual(shape, want) || Serves(c.ID, op) != slices.Contains(c.Operations, op) {
				t.Errorf("shape or availability mismatch %s/%s", c.ID, op)
			}
		}
		for _, dialect := range c.Dialects {
			if !Speaks(c.ID, dialect) {
				t.Errorf("missing dialect %s/%s", c.ID, dialect)
			}
		}
		api, hasAPI := BatchAPIFor(c.ID)
		refusal, refused := BatchRefusalFor(c.ID)
		if api != c.BatchAPI || hasAPI != (api != "") || refused != (refusal != "") || refusal != c.BatchRefusal || !slices.Equal(BatchEndpointsFor(c.ID), c.BatchEndpoints) {
			t.Errorf("batch mismatch for %s", c.ID)
		}
	}
	const unknown = "test-unregistered"
	if _, _, reviewed := Shape(unknown, "op"); reviewed || !Serves(unknown, "op") || !Speaks(unknown, "dialect") || DefaultFor(unknown) != unknown {
		t.Fatal("unknown connector lost passthrough behavior")
	}
}

func TestContractValidationRejectsConflictingDeclarations(t *testing.T) {
	t.Parallel()
	base := Contract{ID: "fixture", Name: "Fixture", Connector: "local", Operations: []string{"read", "batch"}, Documentation: Link{Label: "docs", URL: "https://example.invalid"}}
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
	for name, invalid := range map[string]Contract{
		"probe":           {ProbeOperation: "write"},
		"shape":           {Requests: map[string]RequestShape{"write": {}}},
		"endpoint":        {OperationEndpoints: map[string]string{"read": "http://example.invalid"}},
		"credential":      {Credential: &Credential{Header: "Authorization", Scheme: "bad\nvalue"}},
		"static auth":     {Headers: map[string]string{"Authorization": "value"}},
		"status":          {ErrorClasses: []ErrorClass{{Status: 200, Class: "credential"}}},
		"class":           {ErrorClasses: []ErrorClass{{Status: 400, Class: "unknown"}}},
		"account":         {AccountProbe: "../private"},
		"batch refusal":   {BatchRefusal: "disabled"},
		"batch operation": {BatchAPI: "jobs", BatchDocumentation: base.Documentation.URL, BatchOperations: []string{"write"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := invalid
			c.ID, c.Name, c.Connector = base.ID, base.Name, base.Connector
			c.Operations, c.Documentation = base.Operations, base.Documentation
			if c.validate() == nil {
				t.Fatal("accepted conflicting contract")
			}
		})
	}
}
