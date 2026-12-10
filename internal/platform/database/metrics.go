package database

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type poolStat interface {
	AcquiredConns() int32
	IdleConns() int32
	ConstructingConns() int32
	MaxConns() int32
	AcquireCount() int64
	EmptyAcquireCount() int64
	AcquireDuration() time.Duration
}

type poolMetrics func() poolStat

var (
	connections       = prometheus.NewDesc("olp_db_pool_connections", "Current database connections by state.", []string{"state"}, nil)
	maxConnections    = prometheus.NewDesc("olp_db_pool_max_connections", "Configured maximum database connections.", nil, nil)
	acquireCount      = prometheus.NewDesc("olp_db_pool_acquire_count_total", "Successful database connection acquisitions.", nil, nil)
	emptyAcquireCount = prometheus.NewDesc("olp_db_pool_empty_acquire_count_total", "Successful acquisitions that waited for a database connection.", nil, nil)
	acquireDuration   = prometheus.NewDesc("olp_db_pool_acquire_duration_seconds_total", "Time spent acquiring database connections successfully.", nil, nil)
)

func PoolMetrics(poolName string, pool *pgxpool.Pool) prometheus.Collector {
	if pool == nil {
		return namedPoolMetrics(poolName, nil)
	}
	return namedPoolMetrics(poolName, func() poolStat { return pool.Stat() })
}

func namedPoolMetrics(name string, stat poolMetrics) prometheus.Collector {
	return prometheus.WrapCollectorWith(prometheus.Labels{"pool": name}, stat)
}

func (p poolMetrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- connections
	ch <- maxConnections
	ch <- acquireCount
	ch <- emptyAcquireCount
	ch <- acquireDuration
}

func (p poolMetrics) Collect(ch chan<- prometheus.Metric) {
	if p == nil {
		return
	}
	stat := p()
	ch <- prometheus.MustNewConstMetric(connections, prometheus.GaugeValue, float64(stat.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(connections, prometheus.GaugeValue, float64(stat.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(connections, prometheus.GaugeValue, float64(stat.ConstructingConns()), "constructing")
	ch <- prometheus.MustNewConstMetric(maxConnections, prometheus.GaugeValue, float64(stat.MaxConns()))
	ch <- prometheus.MustNewConstMetric(acquireCount, prometheus.CounterValue, float64(stat.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(emptyAcquireCount, prometheus.CounterValue, float64(stat.EmptyAcquireCount()))
	ch <- prometheus.MustNewConstMetric(acquireDuration, prometheus.CounterValue, stat.AcquireDuration().Seconds())
}
