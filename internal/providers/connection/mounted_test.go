package connection

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestLoadMountedExample(t *testing.T) {
	t.Parallel()
	example, err := os.ReadFile("../../../deploy/connectors.example.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"openai_api_key", "azure_openai_api_key", "aws_bedrock_credentials.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"key":"example"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mounted := filepath.Join(dir, "connectors.json")
	document := bytes.ReplaceAll(example, []byte("/run/secrets/"), []byte(filepath.ToSlash(dir)+"/"))
	if err := os.WriteFile(mounted, document, 0o600); err != nil {
		t.Fatal(err)
	}
	providers, err := LoadMounted(mounted, &egress.Policy{})
	if err != nil || len(providers) == 0 {
		t.Fatalf("loading the mounted connector example returned %d providers, err %v", len(providers), err)
	}
}
