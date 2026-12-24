//go:build integration

package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestPricingSyncPreservesManualRevisionWhenCatalogIsUnchanged(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	config := pool.Config()
	config.MaxConns = 1
	limited, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer limited.Close()
	signed, err := catalog.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	normalizer := pricebook.NewNormalizer(vendors.Kind)
	for _, want := range []bool{true, false} {
		seeded, err := admin.BootstrapCatalog(t.Context(), limited, signed, normalizer, nil)
		if err != nil || seeded != want {
			t.Fatalf("bootstrap = %v, %v, want seeded=%v", seeded, err, want)
		}
	}

	// A later operator-authored revision must survive the next scheduled check.
	manual := newUsageFixture(t, pool)
	mustExec(t, pool, "UPDATE olp.pricing_sources SET next_sync_at = now()")
	worker := admin.SyncWorker{Pool: limited, Catalog: signed, Normalizer: normalizer}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if ok, err := worker.RunOnce(ctx); err != nil || !ok || ctx.Err() != nil {
		t.Fatalf("scheduled sync = %v, %v (context %v)", ok, err, ctx.Err())
	}
	var status, owner string
	err = pool.QueryRow(t.Context(), `SELECT last_sync_status,
   (SELECT coalesce(created_by::text, 'system') FROM olp.pricing_revisions ORDER BY revision DESC LIMIT 1)
   FROM olp.pricing_sources WHERE next_sync_at>now()`).Scan(&status, &owner)
	if err != nil || status != admin.SyncStatusUnchanged || owner != manual.ownerID {
		t.Fatalf("sync status=%q latest author=%q error=%v, want unchanged and author %q", status, owner, err, manual.ownerID)
	}
}
