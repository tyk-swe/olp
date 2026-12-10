package database

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type testPoolStat struct{}

func (testPoolStat) AcquiredConns() int32           { return 3 }
func (testPoolStat) IdleConns() int32               { return 5 }
func (testPoolStat) ConstructingConns() int32       { return 2 }
func (testPoolStat) MaxConns() int32                { return 12 }
func (testPoolStat) AcquireCount() int64            { return 42 }
func (testPoolStat) EmptyAcquireCount() int64       { return 9 }
func (testPoolStat) AcquireDuration() time.Duration { return 1250 * time.Millisecond }

func TestPoolMetrics(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(
		PoolMetrics("absent", nil),
		namedPoolMetrics("primary", func() poolStat { return testPoolStat{} }),
		namedPoolMetrics("read", func() poolStat { return testPoolStat{} }),
	)
	if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
		t.Fatalf("lint problems %v, error %v", problems, err)
	}
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_db_pool_connections Current database connections by state.
# TYPE olp_db_pool_connections gauge
olp_db_pool_connections{pool="primary",state="acquired"} 3
olp_db_pool_connections{pool="primary",state="idle"} 5
olp_db_pool_connections{pool="primary",state="constructing"} 2
olp_db_pool_connections{pool="read",state="acquired"} 3
olp_db_pool_connections{pool="read",state="idle"} 5
olp_db_pool_connections{pool="read",state="constructing"} 2
# HELP olp_db_pool_max_connections Configured maximum database connections.
# TYPE olp_db_pool_max_connections gauge
olp_db_pool_max_connections{pool="primary"} 12
olp_db_pool_max_connections{pool="read"} 12
# HELP olp_db_pool_acquire_count_total Successful database connection acquisitions.
# TYPE olp_db_pool_acquire_count_total counter
olp_db_pool_acquire_count_total{pool="primary"} 42
olp_db_pool_acquire_count_total{pool="read"} 42
# HELP olp_db_pool_empty_acquire_count_total Successful acquisitions that waited for a database connection.
# TYPE olp_db_pool_empty_acquire_count_total counter
olp_db_pool_empty_acquire_count_total{pool="primary"} 9
olp_db_pool_empty_acquire_count_total{pool="read"} 9
# HELP olp_db_pool_acquire_duration_seconds_total Time spent acquiring database connections successfully.
# TYPE olp_db_pool_acquire_duration_seconds_total counter
olp_db_pool_acquire_duration_seconds_total{pool="primary"} 1.25
olp_db_pool_acquire_duration_seconds_total{pool="read"} 1.25
`)); err != nil {
		t.Fatal(err)
	}
}
