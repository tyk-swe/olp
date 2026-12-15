package bundles_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/bundles"
)

func TestDetectOriginHints(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put(t, dir, "src/client.js", `fetch("https://api.example.org/v1"); fetch("https://auth.example.org/token")`)
	put(t, dir, "src/models.mjs", `"https://models.example.org:8443" "https://docs.example.org/start"`)
	put(t, dir, "src/stream.ts", `"https://stream.example.org" "https://user:pass@private.example.org" "https://invalid.example.org:99999"`)
	put(t, dir, "package.json", `{"url":"https://data.example.org/v2","$schema":"https://json.schemastore.org/package","repo":"https://github.com/org/repo","registry":"https://registry.npmjs.org/pkg"}`)
	put(t, dir, "node_modules/pkg/index.js", "https://dependency.example.org")
	put(t, dir, "README.md", "https://readme.example.org")
	put(t, dir, "large.js", strings.Repeat(" ", 1<<20)+"https://late.example.org")
	outside := put(t, t.TempDir(), "external.js", "https://outside.example.org")
	if err := os.Symlink(outside, filepath.Join(dir, "link.js")); err != nil {
		t.Fatal(err)
	}
	providers := []bundles.ProviderEndpoints{{API: "https://API.example.org:443/v1", ModelURLs: []string{"https://models.example.org:8443/model?q=1", "http://insecure.example.org", "https://api.example.org/model", "https://discovered.example.org"}}}
	hints, err := bundles.DetectOriginHints(t.Context(), dir, providers)
	if err != nil {
		t.Fatal(err)
	}
	var origins []string
	for _, hint := range hints {
		if hint.Reason == "" || hint.Confidence == "" {
			t.Fatalf("missing evidence for %q", hint.Origin)
		}
		if hint.Origin == "https://api.example.org" && hint.Confidence != "high" {
			t.Fatalf("static match displaced provider metadata: %+v", hint)
		}
		origins = append(origins, hint.Origin)
	}
	slices.Sort(origins)
	want := []string{"https://api.example.org", "https://auth.example.org", "https://data.example.org", "https://discovered.example.org", "https://models.example.org:8443", "https://stream.example.org"}
	if !slices.Equal(origins, want) {
		t.Fatalf("got %v, want %v", origins, want)
	}
}
