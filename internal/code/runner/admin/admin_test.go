package admin

import (
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func TestPairedCommandsExcludeLocalSignIn(t *testing.T) {
	t.Parallel()
	target := commandTarget{placement: protocol.Paired, online: true}
	for _, kind := range []protocol.CommandKind{protocol.KindStart, protocol.KindAnswer, protocol.KindCancel} {
		if err := target.allow(protocol.Command{Kind: kind}); err == nil {
			t.Errorf("accepted remote %s", kind)
		}
	}
	if err := target.allow(protocol.Command{Kind: protocol.KindInspect}); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryItems(t *testing.T) {
	t.Parallel()
	entry := protocol.RegistryEntry{
		Package: "@magpie-community/provider-sample", Name: "Sample service",
		Summary: struct{ En string }{"English summary"}, Providers: []string{"first", "second"},
	}
	items := registryItems(protocol.Registry{entry})
	if len(items) != 1 || items[0].Source != "community:"+entry.Package || items[0].Name != entry.Name || items[0].Description != entry.Summary.En || !slices.Equal(items[0].Providers, entry.Providers) {
		t.Fatalf("catalog items = %+v", items)
	}
}
