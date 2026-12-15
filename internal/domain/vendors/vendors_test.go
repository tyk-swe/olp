package vendors

import "testing"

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
