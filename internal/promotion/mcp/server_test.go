package mcp

import (
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestPortableStdioServer(t *testing.T) {
	t.Parallel()

	s := Server{
		Name:          "search",
		Project:       "main",
		Enabled:       true,
		CatalogDigest: strings.Repeat("a", 64),
		Transport:     Stdio{Binding: routing.MCPStdioBinding{Executable: "search", Digest: strings.Repeat("b", 64)}},
		UnitPrice:     new("0.25"),
		ToolPrices:    map[string]string{"lookup": "0"},
		Limits:        routing.ToolLimits{CallsPerMinute: 30, MaxConcurrency: 5, PerKeyCallsPerMinute: 10, PerKeyMaxConcurrency: 2},
	}
	entries, err := Render([]Server{s})
	if err != nil {
		t.Fatal(err)
	}
	parse := func(entries ...contract.ConfigurationMCPServer) ([]Server, error) {
		return Parse(contract.ConfigurationDocument{McpServers: &entries}, &egress.Policy{})
	}
	entry := (*entries)[0]
	if got, err := parse(entry); err != nil || !reflect.DeepEqual(got, []Server{s}) {
		t.Fatalf("round trip %+v %v", got, err)
	}
	duplicate, badDigest, credential, endpoint, limit := entry, entry, entry, entry, entry
	duplicate.Name = " SEARCH "
	badDigest.CatalogDigest = strings.ToUpper(entry.CatalogDigest)
	credential.CredentialRef = new(string(refOf(s.key())))
	endpoint.Endpoint = new("https://example.test")
	limit.MaxConcurrency = new(-1)
	for _, set := range [][]contract.ConfigurationMCPServer{{entry, duplicate}, {badDigest}, {credential}, {endpoint}, {limit}} {
		if _, err := parse(set...); err == nil {
			t.Errorf("accepted %+v", set)
		}
	}
}

func TestHTTPBearerBoundToServerAndProject(t *testing.T) {
	t.Parallel()

	ref := refOf(keyOf("main", "lookup"))
	entry := contract.ConfigurationMCPServer{
		Project: " Main ", Name: "Lookup", Transport: "streamable_http", Endpoint: new("https://example.test/mcp"),
		CatalogDigest: strings.Repeat("c", 64), CredentialRef: new(string(ref)), Enabled: true,
	}
	parse := func(e contract.ConfigurationMCPServer) ([]Server, error) {
		return Parse(contract.ConfigurationDocument{McpServers: &[]contract.ConfigurationMCPServer{e}}, &egress.Policy{Strict: true})
	}
	got, err := parse(entry)
	if err != nil || len(got) != 1 {
		t.Fatalf("HTTP server %+v %v", got, err)
	}
	rendered, err := Render(got)
	if err != nil || (*rendered)[0].Project != "Main" || *(*rendered)[0].CredentialRef != string(ref) ||
		*(*rendered)[0].Endpoint != *entry.Endpoint {
		t.Errorf("HTTP export %v %v", rendered, err)
	}
	entry.Project = "other"
	if _, err := parse(entry); err == nil {
		t.Fatal("bearer reference reused across projects")
	}
}

func TestOpenAPIPromotionRequiresMatchingLocalBinding(t *testing.T) {
	t.Parallel()
	entry := contract.ConfigurationMCPServer{
		Project: "Demo", Name: "API", Transport: "openapi", Endpoint: new("https://example.test/v1"), Enabled: true, CatalogDigest: strings.Repeat("b", 64),
	}
	parsed, err := Parse(contract.ConfigurationDocument{McpServers: &[]contract.ConfigurationMCPServer{entry}}, &egress.Policy{Strict: true})
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(parsed)
	if err != nil || (*rendered)[0].Transport != "openapi" {
		t.Fatalf("transport lost on export: %v", err)
	}
	if !missingOpenAPIBinding(flatten(parsed[0].Transport), parsed[0], nil) {
		t.Fatal("promotion admitted an uncertified binding")
	}
}
