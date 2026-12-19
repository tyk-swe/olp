//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/cache"
	cacheadmin "github.com/tyk-swe/olp/internal/cache/admin"
	cachepolicy "github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/tests/harness"
)

var cachePolicy = cachepolicy.Policy{Mode: "exact", TTLSeconds: 60}

func keyRing(t *testing.T, key string) *secrets.KeyRing {
	t.Helper()
	ring, err := secrets.ParseRingWithUnwrapper(context.Background(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat(key, 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func newCache(t *testing.T) *cache.Store {
	t.Helper()
	installation := uuid.NewString()
	return &cache.Store{
		Client: harness.Valkey(t), Keys: keyRing(t, "01"), Installation: installation,
		Auth: secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), installation),
	}
}

func newSpace() cache.Space {
	return cache.Space{Project: uuid.NewString(), Route: uuid.NewString(), NamedRoute: uuid.NewString(), Scope: "key", Fingerprint: "caller"}
}

func remember(t *testing.T, store *cache.Store, space cache.Space, request, answer string) cache.Ticket {
	t.Helper()
	ticket, err := store.Begin(t.Context(), space, []byte(request))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(t.Context(), ticket, cache.Entry{Body: []byte(answer)}, cachePolicy, cachepolicy.Controls{}, nil); err != nil {
		t.Fatal(err)
	}
	return ticket
}

func recall(t *testing.T, store *cache.Store, space cache.Space, request string, controls cachepolicy.Controls) string {
	t.Helper()
	_, entry, err := store.Lookup(t.Context(), space, []byte(request), controls)
	if err != nil {
		t.Fatal(err)
	}
	if entry == nil {
		return ""
	}
	return string(entry.Body)
}

type purgeClient struct {
	*coordination.Client
	before func(context.Context) error
}

func (c purgeClient) Do(ctx context.Context, args ...string) (any, error) {
	if err := c.before(ctx); err != nil {
		return nil, err
	}
	return c.Client.Do(ctx, args...)
}

func TestCachePurgeRechecksMembershipAfterValkey(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	owner, project := keyOwner(t, pool)
	manager := uuid.NewString()
	mustExec(t, pool, `INSERT INTO olp.users(id,email,display_name,role,access_scope,etag)
		VALUES($1::uuid,$1::text||'@example.com','Project manager','operator','assigned',$1::uuid)`, manager)
	mustExec(t, pool, `INSERT INTO olp.project_members(project_id,user_id,role,added_by)
		VALUES($1,$2,'manager',$2),($1,$3,'manager',$2)`, project, owner, manager)
	store := newCache(t)
	var calls atomic.Int32
	store.Client = purgeClient{Client: harness.Valkey(t), before: func(ctx context.Context) error {
		calls.Add(1)
		_, err := pool.Exec(ctx, "UPDATE olp.project_members SET role='viewer' WHERE project_id=$1 AND user_id=$2", project, manager)
		return err
	}}
	client := managementHTTPAs(t, pool, manager, func(mux *http.ServeMux, s *access.Server, _ managementSecurity) {
		cacheadmin.NewAPI(s, store).Register(mux)
	})
	result := client.call(t, http.MethodPost, "/api/v1/cache/purge", "", fmt.Sprintf(`{"project_id":%q}`, project), "")
	expectStatus(t, "demoted during purge", result, http.StatusForbidden)
	if calls.Load() != 1 {
		t.Fatalf("purge calls = %d, want one", calls.Load())
	}
}

func TestPurgeMakesStoredEntriesUnreachable(t *testing.T) {
	t.Parallel()
	store := newCache(t)
	space := newSpace()
	assertGenerationLifetimes := func(ticket cache.Ticket) {
		t.Helper()
		if len(ticket.GenerationKeys) == 0 {
			t.Fatal("the ticket carries no generation keys")
		}
		for _, key := range ticket.GenerationKeys {
			lifetime, err := store.Client.Do(t.Context(), "TTL", key)
			if seconds, ok := lifetime.(int64); err != nil || !ok || seconds < 1 || seconds > 604800 {
				t.Errorf("got a generation lifetime of %v (%v) in Valkey, want between 1 and 604800 seconds", lifetime, err)
			}
		}
	}
	for name, purge := range map[string]struct{ kind, id string }{
		"the project":     {"project", space.Project},
		"the route":       {"route", space.Route},
		"the named route": {"route", space.NamedRoute},
	} {
		ticket := remember(t, store, space, "request", "answer")
		assertGenerationLifetimes(ticket)
		if err := store.Purge(t.Context(), "project", uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		if got := recall(t, store, space, "request", cachepolicy.Controls{}); got != "answer" {
			t.Fatalf("got %q after purging an unrelated project, want the stored answer", got)
		}
		if err := store.Purge(t.Context(), purge.kind, purge.id); err != nil {
			t.Fatal(err)
		}
		assertGenerationLifetimes(ticket)
		if got := recall(t, store, space, "request", cachepolicy.Controls{}); got != "" {
			t.Errorf("purging %s left the entry answering %q", name, got)
		}
	}
}
