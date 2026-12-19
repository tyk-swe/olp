//go:build integration

package integration_test

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/reports"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestSelectorSavingsRespectsSessionAttribution(t *testing.T) {
	t.Parallel()
	pool, _ := harness.Database(t)
	f := newUsageFixture(t, pool)
	for _, session := range []string{"east", "west"} {
		event := f.event(f.attempt(1))
		event.Attribution = map[string]string{"session": session}
		record, err := usage.NewAccountingEvent(event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.PersistEvent(t.Context(), pool, record); err != nil {
			t.Fatal(err)
		}
		mustExec(t, pool, `UPDATE olp.attempt_usage_facts SET selector='fast',baseline_cost=1 WHERE event_id=$1`, event.EventID)
	}
	report, err := reports.ReadSelectorSavings(t.Context(), pool, reports.Filters{
		Start: f.observedAt.Add(-time.Minute), End: f.observedAt.Add(time.Minute), Projects: reports.AllProjects(),
		AttributionKey: new("session"), AttributionValue: new("east"),
	})
	if err != nil || len(report.Items) != 1 || report.Items[0].Attempts != 1 {
		t.Fatalf("selector savings for one of two sessions = %+v, error %v", report, err)
	}
}
