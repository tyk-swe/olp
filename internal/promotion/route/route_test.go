package route

import (
	"bytes"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/contract"
)

func TestPortableRoutesAndTemplates(t *testing.T) {
	t.Parallel()

	template := Template{
		Name:             "chat",
		ProviderSelector: "provider:aaaaaaaa111141118111111111111111",
		ModelFilter:      "*",
		SlugPattern:      "{model}",
		OverallTimeoutMS: 1000,
		MaxAttempts:      1,
	}
	r := Route{Slug: " chat ", Project: new(" Main "), Targets: []Target{{Provider: " Source ", ProviderModel: " model "}}}
	entries, templates, err := Render(Configuration{Routes: []Route{r}, Templates: []Template{template}})
	if err != nil {
		t.Fatal(err)
	}
	provider := contract.ConfigurationProviderEntry{
		Name:    "source",
		Project: nullable.NewNullableWithValue("main"),
		Models:  []contract.ConfigurationModelEntry{{UpstreamModel: "model"}},
	}
	doc := contract.ConfigurationDocument{
		Providers: []contract.ConfigurationProviderEntry{provider},
		Routes:    entries,
		Templates: templates,
	}
	got, err := Parse(doc)
	if err != nil || len(got.Routes) != 1 || len(got.Templates) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	route := got.Routes[0]
	if route.Slug != "chat" || *route.Project != "Main" || route.Targets[0].Provider != "Source" ||
		route.Targets[0].ProviderModel != "model" {
		t.Errorf("route %+v", route)
	}
	if same, err := sameTemplate(got.Templates[0], template); err != nil || !same {
		t.Errorf("normalization caused change: %v", err)
	}
	template.AutoPublish = true
	if same, err := sameTemplate(got.Templates[0], template); err != nil || same {
		t.Errorf("publication change missed: %v", err)
	}
	missingModel, foreign := provider, provider
	missingModel.Models = nil
	foreign.Project = nullable.NewNullableWithValue("other")
	for name, invalid := range map[string]contract.ConfigurationDocument{
		"undeclared provider": {Routes: entries},
		"undeclared model":    {Routes: entries, Providers: []contract.ConfigurationProviderEntry{missingModel}},
		"foreign project":     {Routes: entries, Providers: []contract.ConfigurationProviderEntry{foreign}},
		"duplicate route":     {Routes: []contract.ConfigurationRouteEntry{entries[0], entries[0]}, Providers: doc.Providers},
		"duplicate template":  {Templates: &[]contract.ConfigurationTemplateEntry{(*templates)[0], (*templates)[0]}},
	} {
		if _, err := Parse(invalid); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestRouteDiffIgnoresPresentationOrder(t *testing.T) {
	t.Parallel()

	a := Route{
		Slug:    "chat",
		Targets: []Target{{Provider: "B", ProviderModel: "m", Tags: []string{"west", "fast"}}, {Provider: "a", ProviderModel: "n"}},
	}
	b := Route{
		Slug:       "chat",
		Operations: []string{"generation", "generation"},
		Targets:    []Target{{Provider: "a", ProviderModel: "n"}, {Provider: "b", ProviderModel: "m", Tags: []string{"fast", "west"}}},
	}
	encode := func(r Route) []byte {
		t.Helper()
		v, err := encodeRoute(r)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := encode(a)
	if !bytes.Equal(before, encode(b)) {
		t.Error("order, case or default operation changed route")
	}
	b.Targets[0].Weight = 2
	if bytes.Equal(before, encode(b)) {
		t.Error("weight change lost")
	}
}
