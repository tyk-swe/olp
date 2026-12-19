package catalog

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestEmbeddedCatalogMatchesPublishedSchema(t *testing.T) {
	t.Parallel()
	schema, err := jsonschema.NewCompiler().Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedCatalogIsFormatted(t *testing.T) {
	formatted, err := Format(document)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(formatted, document) {
		t.Fatal("catalog.json is not formatted; run make catalog")
	}
}

func TestValidFixturesDecodeAndValidate(t *testing.T) {
	paths := fixturePaths(t, "testdata/valid")
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			catalog, err := decodeFixture(path)
			if err != nil {
				t.Fatalf("valid fixture does not decode: %v", err)
			}
			if err := catalog.Validate(); err != nil {
				t.Fatalf("valid fixture does not validate: %v", err)
			}
		})
	}
}

func TestInvalidFixturesAreRejected(t *testing.T) {
	paths := fixturePaths(t, "testdata/invalid")
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Format(raw); err == nil {
				t.Fatal("invalid fixture can be formatted")
			}
		})
	}
}

func fixturePaths(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no fixtures under %s", dir)
	}
	return paths
}

func decodeFixture(path string) (*Catalog, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Decode(raw)
}
