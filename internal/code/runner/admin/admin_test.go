package admin

import (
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
