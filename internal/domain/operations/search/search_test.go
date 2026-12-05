package search

import (
	"encoding/json"
	"errors"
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

func searchResult(t *testing.T, dialectID, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	res, err := oif.NewResult(oif.Descriptor{
		Operation: identity("search"),
		Dialect:   identity(dialectID),
	}, doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return res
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

func mappingFor(t *testing.T, target string) operations.Mapping {
	t.Helper()
	for _, m := range Mappings() {
		if m.Source.ID == Perplexity && m.Target.ID == target {
			return m
		}
	}
	t.Fatalf("missing mapping for %s", target)
	return operations.Mapping{}
}

func TestRequestValidationAndBraveQueryEncoding(t *testing.T) {
	t.Parallel()
	valid := []struct {
		dialect string
		body    string
	}{
		{Perplexity, `{"query":"golang","max_results":5,"search_type":"web","country":"US","search_language_filter":["en"],"search_domain_filter":["golang.org","pkg.go.dev"],"search_after_date_filter":"01/15/2026"}`},
		{Perplexity, `{"query":"golang","search_domain_filter":["-spam.example","-.bad"]}`},
		{Tavily, `{"query":"golang","max_results":3}`},
		{Exa, `{"query":"golang","numResults":4,"contents":{"highlights":true},"includeDomains":["golang.org"]}`},
		{Parallel, `{"search_queries":["golang","rust"],"advanced_settings":{"max_results":5,"source_policy":{"exclude_domains":["spam.example"]}}}`},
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
	values, err := transport.Query(searchRequest(t, Brave, `{"q":"go generics","count":4,"offset":1,"freshness":"pm"}`))
	if err != nil {
		t.Fatalf("Brave Query returned error: %v", err)
	}
	if values.Get("q") != "go generics" || values.Get("count") != "4" || values.Get("offset") != "1" || values.Get("freshness") != "pm" || values.Get("result_filter") != "web" || values.Get("text_decorations") != "false" {
		t.Fatalf("Brave Query values = %v", values)
	}

	invalidCases := []struct {
		name    string
		dialect string
		body    string
	}{
		{"mixed allow and deny domain filter", Perplexity, `{"query":"q","search_domain_filter":["good.example","-bad.example"]}`},
		{"bare dash domain filter", Perplexity, `{"query":"q","search_domain_filter":["-"]}`},
		{"max_results above ceiling", Perplexity, `{"query":"q","max_results":21}`},
		{"invalid country length", Perplexity, `{"query":"q","country":"USA"}`},
		{"tavily extra field", Tavily, `{"query":"q","max_results":2,"search_depth":"advanced"}`},
		{"exa contents without highlights true", Exa, `{"query":"q","numResults":2,"contents":{"highlights":false}}`},
		{"exa contents extra field", Exa, `{"query":"q","numResults":2,"contents":{"highlights":true,"text":true}}`},
		{"parallel missing max_results", Parallel, `{"search_queries":["q"],"advanced_settings":{}}`},
		{"parallel empty queries", Parallel, `{"search_queries":[],"advanced_settings":{"max_results":1}}`},
		{"brave inverted freshness range", Brave, `{"q":"q","count":1,"freshness":"2026-03-01to2026-02-01"}`},
		{"brave non-web result_filter", Brave, `{"q":"q","count":1,"result_filter":"news"}`},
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

func TestResultValidationEnforcesRowBoundsAndRequiredFields(t *testing.T) {
	t.Parallel()
	perplexity := dialectByID(t, Perplexity)
	req := searchRequest(t, Perplexity, `{"query":"go","max_results":1}`)
	if _, err := perplexity.Result(req, searchResult(t, Perplexity, `{"id":"s1","results":[{"title":"Go","url":"https://go.dev","snippet":"doc"}]}`)); err != nil {
		t.Fatalf("Perplexity Result rejected valid response: %v", err)
	}
	if _, err := perplexity.Result(req, searchResult(t, Perplexity, `{"id":"s1","results":[{"title":"A","url":"https://a.dev","snippet":"1"},{"title":"B","url":"https://b.dev","snippet":"2"}]}`)); err == nil {
		t.Fatal("Perplexity Result accepted more rows than max_results")
	}
	if _, err := perplexity.Result(req, searchResult(t, Perplexity, `{"id":"s1","results":[{"title":"Go","url":"https://go.dev"}]}`)); err == nil {
		t.Fatal("Perplexity Result accepted row missing snippet")
	}

	brave := dialectByID(t, Brave)
	braveReq := searchRequest(t, Brave, `{"q":"go","count":1}`)
	if _, err := brave.Result(braveReq, searchResult(t, Brave, `{}`)); err != nil {
		t.Fatalf("Brave Result rejected empty web section: %v", err)
	}
	if _, err := brave.Result(braveReq, searchResult(t, Brave, `{"web":{"results":[{"url":"https://a.dev"},{"url":"https://b.dev"}]}}`)); err == nil {
		t.Fatal("Brave Result accepted more rows than count")
	}
}

func TestMappingsLowerControlsAndProjectNormalizedResultsWithoutUpstreamIDLeak(t *testing.T) {
	t.Parallel()
	perplexity := dialectByID(t, Perplexity)

	exaSource := searchRequest(t, Perplexity, `{"query":"kernels","max_results":2,"search_domain_filter":["-example.com"]}`)
	exaView, err := perplexity.Request(exaSource)
	if err != nil {
		t.Fatal(err)
	}
	exaLowered, _, err := mappingFor(t, Exa).Lower(exaSource, exaView)
	if err != nil {
		t.Fatalf("Exa Lower failed: %v", err)
	}
	var exaPayload struct {
		Query          string          `json:"query"`
		NumResults     int             `json:"numResults"`
		Contents       map[string]bool `json:"contents"`
		ExcludeDomains []string        `json:"excludeDomains"`
	}
	if err := json.Unmarshal(exaLowered.Bytes(), &exaPayload); err != nil {
		t.Fatal(err)
	}
	if exaPayload.Query != "kernels" || exaPayload.NumResults != 2 || !exaPayload.Contents["highlights"] || len(exaPayload.ExcludeDomains) != 2 || exaPayload.ExcludeDomains[0] != "example.com" || exaPayload.ExcludeDomains[1] != "*.example.com" {
		t.Fatalf("Exa lowered payload = %+v", exaPayload)
	}

	braveSource := searchRequest(t, Perplexity, `{"query":"kernels","max_results":2,"search_after_date_filter":"01/10/2026","search_before_date_filter":"02/20/2026"}`)
	braveView, err := perplexity.Request(braveSource)
	if err != nil {
		t.Fatal(err)
	}
	braveMap := mappingFor(t, Brave)
	braveLowered, _, err := braveMap.Lower(braveSource, braveView)
	if err != nil {
		t.Fatalf("Brave Lower failed: %v", err)
	}
	var bravePayload map[string]any
	if err := json.Unmarshal(braveLowered.Bytes(), &bravePayload); err != nil {
		t.Fatal(err)
	}
	if bravePayload["freshness"] != "2026-01-10to2026-02-20" || bravePayload["result_filter"] != "web" {
		t.Fatalf("Brave lowered payload = %+v", bravePayload)
	}

	braveNativeReq := searchRequest(t, Brave, string(braveLowered.Bytes()))
	braveRes := searchResult(t, Brave, `{"web":{"results":[{"title":"Go","url":"https://go.dev","description":"fast","page_age":"2026-01-15T10:00:00Z"}]}}`)
	targetView, err := dialectByID(t, Brave).Result(braveNativeReq, braveRes)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := braveMap.Project(braveSource, braveRes, targetView, "search-route")
	if err != nil {
		t.Fatalf("Brave Project failed: %v", err)
	}
	var projectedBody struct {
		ID      string `json:"id"`
		Results []struct {
			Title   string  `json:"title"`
			URL     string  `json:"url"`
			Snippet string  `json:"snippet"`
			Date    *string `json:"date"`
		} `json:"results"`
	}
	if err := json.Unmarshal(projected.Bytes(), &projectedBody); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(projectedBody.ID, "search_") || len(projectedBody.Results) != 1 || projectedBody.Results[0].Snippet != "fast" || projectedBody.Results[0].Date == nil || *projectedBody.Results[0].Date != "2026-01-15" {
		t.Fatalf("Brave projected body = %+v", projectedBody)
	}

	refusedLowerings := []struct {
		name   string
		target string
		body   string
	}{
		{"tavily refuses domain filter", Tavily, `{"query":"q","search_domain_filter":["go.dev"]}`},
		{"exa refuses path in domain filter", Exa, `{"query":"q","search_domain_filter":["go.dev/doc"]}`},
		{"parallel refuses date filter", Parallel, `{"query":"q","search_after_date_filter":"01/01/2026"}`},
		{"brave refuses unpaired after date", Brave, `{"query":"q","search_after_date_filter":"01/01/2026"}`},
		{"non-web search_type refused", Tavily, `{"query":"q","search_type":"news"}`},
		{"country control refused across mappings", Exa, `{"query":"q","country":"US"}`},
	}
	for _, tc := range refusedLowerings {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := searchRequest(t, Perplexity, tc.body)
			view, reqErr := perplexity.Request(src)
			if reqErr != nil {
				t.Fatalf("source request unexpectedly invalid: %v", reqErr)
			}
			if _, _, lowerErr := mappingFor(t, tc.target).Lower(src, view); lowerErr == nil {
				t.Fatalf("Lower(%s) accepted unmappable request: %s", tc.target, tc.body)
			}
		})
	}
}

func TestInputAndOutputTextEnforceFailClosedCoverage(t *testing.T) {
	t.Parallel()
	parallel := dialectByID(t, Parallel)
	inTexts, err := parallel.InputText(searchRequest(t, Parallel, `{"search_queries":["alpha","beta"],"advanced_settings":{"max_results":2}}`))
	if err != nil || len(inTexts) != 2 || inTexts[0].Pointer != "/search_queries/0" || inTexts[1].Value != "beta" {
		t.Fatalf("Parallel InputText = %+v, err=%v", inTexts, err)
	}

	exa := dialectByID(t, Exa)
	outTexts, err := exa.OutputText(searchResult(t, Exa, `{"requestId":"r1","costDollars":{"total":0},"results":[{"title":"T","url":"https://e.dev","highlights":["h1","h2"],"score":0.9,"extra_empty":[]}]}`))
	if err != nil || len(outTexts) != 4 {
		t.Fatalf("Exa OutputText = %+v, err=%v", outTexts, err)
	}

	var incompatible *oif.Incompatibility
	if _, err := exa.OutputText(searchResult(t, Exa, `{"results":[{"url":"https://e.dev","unreviewed_text":"secret"}]}`)); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("unreviewed row text error = %v, want policy_conflict", err)
	}

	brave := dialectByID(t, Brave)
	braveTexts, err := brave.OutputText(searchResult(t, Brave, `{"type":"search","query":{"original":"go"},"web":{"type":"search","results":[{"title":"Go","url":"https://go.dev","description":"lang","extra_snippets":["s1"],"profile":{"name":"Go"}}]}}`))
	if err != nil || len(braveTexts) != 6 {
		t.Fatalf("Brave OutputText = %+v, err=%v", braveTexts, err)
	}
	if _, err := brave.OutputText(searchResult(t, Brave, `{"web":{"results":[{"url":"https://go.dev"}]},"discussions":{"results":[{"text":"hidden"}]}}`)); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("unreviewed Brave section error = %v, want policy_conflict", err)
	}
}
