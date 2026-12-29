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

func TestPublishedSchemaMatchesCatalogValidation(t *testing.T) {
	t.Parallel()
	schema, err := jsonschema.NewCompiler().Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		factor Decimal
		price  Price
		valid  bool
	}{
		{"zero factor", "0", Price{PerRequest: new(Decimal("1"))}, false},
		{"metered tool", "1.18", Price{ToolCalls: map[string]Decimal{"Web.Search:v2-beta": "0.01"}}, true},
		{"invalid tool", "1.18", Price{ToolCalls: map[string]Decimal{"Web Search": "0.01"}}, false},
		{"no rates", "1.18", Price{}, false},
		{"cached text without input", "1.18", Price{TokenRates: TokenRates{CachedInputPerMillion: new(Decimal("1"))}}, false},
		{"cached audio", "1.18", Price{TokenRates: TokenRates{CachedAudioInputPerMillion: new(Decimal("1"))}}, true},
		{"cached image", "1.18", Price{TokenRates: TokenRates{CachedImageInputPerMillion: new(Decimal("1"))}}, true},
		{"batch multiplier", "1.18", Price{BatchMultiplier: new(Decimal("0.5"))}, true},
	} {
		c, err := decodeFixture("testdata/valid/complete.json")
		if err != nil {
			t.Fatal(err)
		}
		c.Estimation[0].Factor = tc.factor
		price := &c.Vendors[0].Models[0].Prices[0]
		tc.price.Operation = price.Operation
		tc.price.Provenance = price.Provenance
		tc.price.Unrepresentable = []Unrepresentable{}
		*price = tc.price
		raw, err := Encode(c)
		if err != nil {
			t.Fatal(err)
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if runtimeErr, schemaErr := c.Validate(), schema.Validate(value); (runtimeErr == nil) != tc.valid || (schemaErr == nil) != tc.valid {
			t.Errorf("%s: want valid=%v, catalog error=%v, schema error=%v", tc.name, tc.valid, runtimeErr, schemaErr)
		}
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

func TestReferencePriceView(t *testing.T) {
	t.Parallel()

	signed, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}

	gen := signed.ReferencePrice("amazon-bedrock", "amazon.nova-2-lite-v1:0")
	if gen == nil {
		t.Fatal("expected reference price for amazon.nova-2-lite-v1:0")
	}
	if gen.Currency != "USD" || gen.Operation != "generation" {
		t.Fatalf("unexpected currency/operation: %+v", gen)
	}
	if gen.InputPerMillion == nil || *gen.InputPerMillion != "0.33" {
		t.Fatalf("unexpected input_per_million: %+v", gen.InputPerMillion)
	}
	if gen.OutputPerMillion == nil || *gen.OutputPerMillion != "2.75" {
		t.Fatalf("unexpected output_per_million: %+v", gen.OutputPerMillion)
	}
	if gen.CachedInputPerMillion == nil || *gen.CachedInputPerMillion != "0.0825" {
		t.Fatalf("unexpected cached_input_per_million: %+v", gen.CachedInputPerMillion)
	}

	embed := signed.ReferencePrice("amazon-bedrock", "amazon.nova-2-multimodal-embeddings-v1:0")
	if embed == nil {
		t.Fatal("expected reference price for embeddings model")
	}
	if embed.Operation != "embeddings" || embed.InputPerMillion == nil || *embed.InputPerMillion != "0.135" || embed.OutputPerMillion != nil {
		t.Fatalf("unexpected embeddings price: %+v", embed)
	}

	if unmatched := signed.ReferencePrice("amazon-bedrock", "custom-unlisted-model"); unmatched != nil {
		t.Fatalf("expected nil for unmatched model, got %+v", unmatched)
	}

	unit := Decimal("0.04")
	nonTokenModel := &Model{
		ID:     "image-only",
		Prices: []Price{{Operation: "image_generation", UnitPrice: &unit}},
	}
	if got := nonTokenModel.ReferencePriceView("USD"); got != nil {
		t.Fatalf("expected nil for non-token priced model, got %+v", got)
	}

	inEmbed, inGen, outGen := Decimal("0.10"), Decimal("2.50"), Decimal("10.00")
	multiOpModel := &Model{
		ID: "multi-op",
		Prices: []Price{
			{Operation: "embeddings", TokenRates: TokenRates{InputPerMillion: &inEmbed}},
			{Operation: "generation", TokenRates: TokenRates{InputPerMillion: &inGen, OutputPerMillion: &outGen}},
		},
	}
	got := multiOpModel.ReferencePriceView("USD")
	if got == nil || got.Operation != "generation" || got.InputPerMillion == nil || *got.InputPerMillion != "2.50" {
		t.Fatalf("expected generation price to be preferred, got %+v", got)
	}
}
