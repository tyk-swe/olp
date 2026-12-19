package interaction

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func parseWireRequest(t *testing.T, family wire.Format, route, body string) *wire.Request {
	t.Helper()
	req, err := protocols.Parse(family, []byte(body), route)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
