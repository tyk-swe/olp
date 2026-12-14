package protocol

import (
	"slices"
	"strings"
	"testing"
)

func TestRegistry(t *testing.T) {
	t.Parallel()
	const index = `{"plugins":[
		{"package":"@magpie-community/sample","kind":"provider"},
		{"package":"external","community":true},
		{"package":"@magpie-community-extra/sample","community":true},
		{"package":"middleware","kind":"middleware"}
	]}`
	digest := Digest([]byte(index))
	if names, err := providers(strings.NewReader(index+" "), digest); err == nil || len(names) != 0 {
		t.Fatal("accepted changed registry")
	}
	names, err := providers(strings.NewReader(index), digest)
	if err != nil || !slices.Equal(names, []string{"@magpie-community/sample", "external", "@magpie-community-extra/sample"}) {
		t.Fatalf("providers = %v, %v", names, err)
	}
}
