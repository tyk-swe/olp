package vendors

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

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

func TestBedrockExcludesReasoningParameters(t *testing.T) {
	t.Parallel()
	bedrock, ok := Lookup("amazon-bedrock")
	if !ok {
		t.Fatal("Lookup(amazon-bedrock) failed")
	}
	for _, excluded := range []string{"reasoning", "reasoning_effort"} {
		if slices.Contains(bedrock.Parameters, excluded) {
			t.Errorf("amazon-bedrock parameters unexpectedly include %q", excluded)
		}
	}
	for _, kept := range []string{"temperature", "tools", "response_format"} {
		if !slices.Contains(bedrock.Parameters, kept) {
			t.Errorf("amazon-bedrock parameters missing %q", kept)
		}
	}
}

func TestErrorFormatFor(t *testing.T) {
	t.Parallel()
	want := map[string]ErrorFormat{
		"amazon-bedrock":   ErrorFormatAWSSmithy,
		"amazon-sagemaker": ErrorFormatAWSSmithy,
		"cohere":           ErrorFormatCohere,
		"cohere-native-v2": ErrorFormatCohere,
		"mistral":          ErrorFormatMistral,
		"voyage":           ErrorFormatVoyage,
		"openai":           ErrorFormatOpenAI,
		"groq":             ErrorFormatOpenAI,
		"test-unknown":     ErrorFormatOpenAI,
	}
	for vendor, expected := range want {
		if got := ErrorFormatFor(vendor); got != expected {
			t.Errorf("ErrorFormatFor(%q) = %q, want %q", vendor, got, expected)
		}
	}
	for _, c := range All() {
		if got := ErrorFormatFor(c.ID); got != c.ErrorFormat {
			t.Errorf("ErrorFormatFor(%q) = %q, want contract value %q", c.ID, got, c.ErrorFormat)
		}
	}
}

func TestVendorErrorFormatDocs(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"../../../docs/operate/configuration.md", "../../../docs/use/routing.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		guide := string(raw)
		for _, vendor := range All() {
			if vendor.ErrorFormat == ErrorFormatOpenAI {
				continue
			}
			for _, name := range []string{vendor.ID, string(vendor.ErrorFormat)} {
				if !strings.Contains(guide, "`"+name+"`") {
					t.Errorf("%s missing %s for %s", path, name, vendor.ID)
				}
			}
		}
	}
}
