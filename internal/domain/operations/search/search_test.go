package search

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func searchRequest(t *testing.T, dialectID, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity("search"),
		Dialect:   identity(dialectID),
	}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func dialectByID(t *testing.T, id string) operations.Dialect {
	t.Helper()
	for _, d := range Definitions() {
		if d.Identity.ID == id {
			return d
		}
	}
	t.Fatalf("missing dialect %s", id)
	return operations.Dialect{}
}

func TestRequestValidationAndBraveQueryEncoding(t *testing.T) {
	t.Parallel()
	valid := []struct {
		dialect string
		body    string
	}{
		{Perplexity, `{"query":"golang","max_results":5,"search_type":"web","country":"USA","search_language_filter":["en"],"search_domain_filter":["golang.org","pkg.go.dev"],"search_after_date_filter":"01/15/2026"}`},
		{Perplexity, `{"query":"golang","search_domain_filter":["-spam.example","-.bad"]}`},
		{Tavily, `{"query":"golang","max_results":3,"search_depth":"advanced"}`},
		{Exa, `{"query":"golang","numResults":4,"contents":{"highlights":false,"text":true},"includeDomains":["golang.org"]}`},
		{Parallel, `{"search_queries":["golang","rust"],"advanced_settings":{"source_policy":{"exclude_domains":["spam.example"]}}}`},
		{Brave, `{"q":"golang","count":5,"offset":2,"freshness":"2026-01-01to2026-02-01","result_filter":"web"}`},
		{Brave, `{"q":"golang","count":1,"freshness":"pw"}`},
	}
	for _, tc := range valid {
		d := dialectByID(t, tc.dialect)
		if _, err := d.Request(searchRequest(t, tc.dialect, tc.body)); err != nil {
			t.Errorf("%s rejected valid request %s: %v", tc.dialect, tc.body, err)
		}
		probeDoc := searchRequest(t, tc.dialect, string(d.Probe("m")))
		if _, err := d.Request(probeDoc); err != nil {
			t.Errorf("%s probe failed request validation: %v", tc.dialect, err)
		}
	}

	brave := dialectByID(t, Brave)
	transport, ok := brave.Transport.(operations.QueryTransport)
	if !ok {
		t.Fatal("brave transport is not query")
	}
	values, err := transport.Query(searchRequest(t, Brave, `{"q":"go generics","count":4,"offset":1,"freshness":"pm","result_filter":"news","country":"US"}`))
	if err != nil {
		t.Fatalf("Brave Query returned error: %v", err)
	}
	if values.Get("q") != "go generics" || values.Get("count") != "4" || values.Get("offset") != "1" || values.Get("freshness") != "pm" || values.Get("result_filter") != "news" || values.Get("country") != "US" || values.Get("text_decorations") != "false" {
		t.Fatalf("Brave Query values = %v", values)
	}
	nullValues, err := transport.Query(searchRequest(t, Brave, `{"q":"go generics","count":null,"offset":null,"freshness":null,"result_filter":null,"text_decorations":null}`))
	if err != nil {
		t.Fatalf("Brave Query with null fields returned error: %v", err)
	}
	if nullValues.Get("q") != "go generics" || nullValues.Has("count") || nullValues.Has("offset") || nullValues.Has("freshness") || nullValues.Get("result_filter") != "web" || nullValues.Get("text_decorations") != "false" {
		t.Fatalf("Brave Query null values = %v", nullValues)
	}
	zeroOffsetValues, err := transport.Query(searchRequest(t, Brave, `{"q":"go generics","count":null,"offset":0,"freshness":null,"result_filter":null,"text_decorations":null}`))
	if err != nil {
		t.Fatalf("Brave Query with zero offset and null fields returned error: %v", err)
	}
	if zeroOffsetValues.Get("q") != "go generics" || zeroOffsetValues.Has("count") || zeroOffsetValues.Has("freshness") || zeroOffsetValues.Get("offset") != "0" || zeroOffsetValues.Get("result_filter") != "web" || zeroOffsetValues.Get("text_decorations") != "false" {
		t.Fatalf("Brave Query zero offset values = %v", zeroOffsetValues)
	}

	invalidCases := []struct {
		name    string
		dialect string
		body    string
	}{
		{"mixed allow and deny domain filter", Perplexity, `{"query":"q","search_domain_filter":["good.example","-bad.example"]}`},
		{"bare dash domain filter", Perplexity, `{"query":"q","search_domain_filter":["-"]}`},
		{"max_results above ceiling", Perplexity, `{"query":"q","max_results":21}`},
		{"parallel empty queries", Parallel, `{"search_queries":[],"advanced_settings":{"max_results":1}}`},
		{"brave offset above 9", Brave, `{"q":"q","count":1,"offset":10}`},
		{"brave oversized query", Brave, `{"q":"` + strings.Repeat("x", 601) + `","count":1}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := dialectByID(t, tc.dialect)
			if _, err := d.Request(searchRequest(t, tc.dialect, tc.body)); err == nil {
				t.Fatalf("%s accepted invalid request: %s", tc.dialect, tc.body)
			}
		})
	}
}
