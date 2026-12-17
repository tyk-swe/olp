package protocol

import (
	"slices"
	"strings"
	"testing"
)

func TestRegistry(t *testing.T) {
	t.Parallel()
	const index = `{"plugins":[
		{"package":"@magpie-community/sample","kind":"provider","name":"Sample","summary":{"en":"English","fr":"French"},"providers":["one","two"]},
		{"package":"external","community":true},
		{"package":"@magpie-community-extra/sample","community":true},
		{"package":"page","kind":"page"},
		{"package":"middleware","kind":"middleware"}
	]}`
	digest := Digest([]byte(index))
	if names, err := providers(strings.NewReader(index+" "), digest); err == nil || len(names) != 0 {
		t.Fatal("accepted changed registry")
	}
	entries, err := providers(strings.NewReader(index), digest)
	names := entries.Packages()
	if err != nil || !slices.Equal(names, []string{"@magpie-community/sample", "external", "@magpie-community-extra/sample"}) {
		t.Fatalf("providers = %v, %v", names, err)
	}
	entry := entries[0]
	if entry.Name != "Sample" || entry.Summary.En != "English" || !slices.Equal(entry.Providers, []string{"one", "two"}) {
		t.Fatalf("registry metadata = %+v", entry)
	}
}
