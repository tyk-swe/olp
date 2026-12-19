package cache

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseControlsReadsEachDirectiveOnce(t *testing.T) {
	sixty, zero := 60, 0
	for raw, want := range map[string]Controls{
		"":                                {},
		" No-Cache , max-age = 60, ttl=0": {NoCache: true, MaxAge: &sixty, TTL: &zero},
		"no-store,,":                      {NoStore: true},
	} {
		if got, err := ParseControls(raw); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"no-cache, NO-CACHE",
		"max-age=1, max-age=2",
		"no-store=true",
		"max-age",
		"max-age=",
		"ttl=-1",
		"ttl=604801",
		"ttl=1.5",
		"private",
		"no-cache" + strings.Repeat(" ", 512),
	} {
		if got, err := ParseControls(raw); err == nil {
			t.Errorf("%.40q was accepted as %+v", raw, got)
		}
	}
}
