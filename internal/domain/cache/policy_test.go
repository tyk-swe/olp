package cache

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseControlsReadsEachDirectiveOnce(t *testing.T) {
	sixty, zero := 60, 0
	maxNS := strings.Repeat("a", maxNamespaceLength)
	for raw, want := range map[string]Controls{
		"":                                 {},
		" No-Cache , max-age = 60, ttl=0":  {NoCache: true, MaxAge: &sixty, TTL: &zero},
		"no-store,,":                       {NoStore: true},
		"namespace=a":                      {Namespace: "a"},
		"NAMESPACE = Tenant/Prod:v1.2_3-4": {Namespace: "Tenant/Prod:v1.2_3-4"},
		"namespace=" + maxNS:               {Namespace: maxNS},
		"no-cache, max-age=60, ttl=0, namespace=OrgA:User_1/exp-2": {NoCache: true, MaxAge: &sixty, TTL: &zero, Namespace: "OrgA:User_1/exp-2"},
		"no-store, namespace=tenant-a":                             {NoStore: true, Namespace: "tenant-a"},
	} {
		if got, err := ParseControls(raw); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %+v, %v", raw, got, err)
		}
	}
	upper, err := ParseControls("namespace=TenantA")
	if err != nil {
		t.Fatal(err)
	}
	lower, err := ParseControls("namespace=tenanta")
	if err != nil {
		t.Fatal(err)
	}
	if upper.Namespace == lower.Namespace || upper.Namespace != "TenantA" || lower.Namespace != "tenanta" {
		t.Errorf("namespace case was not preserved: upper=%q lower=%q", upper.Namespace, lower.Namespace)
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
		"namespace",
		"namespace=",
		"namespace=   ",
		"namespace=a, namespace=b",
		"namespace=a, NAMESPACE=a",
		"namespace=" + strings.Repeat("a", maxNamespaceLength+1),
		"namespace=tenant a",
		"namespace=tenant=a",
		"namespace=tenant@a",
		"namespace=tenant*a",
		"namespace=tenant?a",
		"namespace=café",
	} {
		if got, err := ParseControls(raw); err == nil {
			t.Errorf("%.40q was accepted as %+v", raw, got)
		}
	}
}
