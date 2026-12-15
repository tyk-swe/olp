package stdio

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/routing"
)

func TestNativeMCPExecutableNamesAgreeWithDiscovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	executables := New(dir)
	for _, tc := range []struct {
		name  string
		valid bool
	}{
		{"tool", true},
		{"Tool-1._", true},
		{strings.Repeat("a", 128), true},
		{"", false},
		{".hidden", false},
		{"tool name", false},
		{"dir/tool", false},
		{strings.Repeat("a", 129), false},
	} {
		if tc.name != "" && !strings.Contains(tc.name, "/") {
			if err := os.WriteFile(filepath.Join(dir, tc.name), []byte("fixture"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		file, err := executables.Describe(tc.name)
		binding := routing.MCPStdioBinding{Executable: tc.name, Digest: strings.Repeat("a", 64)}
		if (err == nil) != tc.valid || binding.Valid() != tc.valid {
			t.Errorf("executable %q, discovery error %v, binding valid %t", tc.name, err, binding.Valid())
		}
		if tc.valid && !(&routing.MCPStdioBinding{Executable: file.Name, Digest: file.Digest}).Valid() {
			t.Errorf("discovered executable %q cannot be bound", tc.name)
		}
	}
}
