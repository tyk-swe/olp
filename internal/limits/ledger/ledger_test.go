package ledger

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/limits"
)

const testID = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"

func TestAddDeltaDoesNotEchoInvalidOwnerID(t *testing.T) {
	t.Parallel()
	const ownerID = "private-owner-value"
	_, err := AddDelta(t.Context(), nil, limits.OwnerKey, ownerID, Delta{Cost: "0", Charge: "0"})
	if err == nil || strings.Contains(err.Error(), ownerID) {
		t.Fatal("expected an invalid owner ID error without the original value")
	}
}

type unavailable struct {
	pgx.Tx
	err error
}

func (tx unavailable) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, tx.err
}

func TestAggregateDeltasRefuseUnavailableAccounting(t *testing.T) {
	down := errors.New("ledger unavailable")
	attempt := testID
	snapshots, err := AddAggregateDeltas(t.Context(), unavailable{err: down}, AggregateEvent{EventID: testID, AttemptID: &attempt, KeyID: testID, Route: "test", At: time.Now()})
	if !errors.Is(err, down) || len(snapshots) != 0 {
		t.Fatalf("unavailable attempt accounting was accepted: %v %v", snapshots, err)
	}
}

type fakeBatchInstaller struct {
	installed []limits.Installed
	errs      []error
}

func (f *fakeBatchInstaller) InstallSnapshotBatch(_ context.Context, snapshots []limits.Snapshot) ([]limits.Installed, []error) {
	return f.installed[:len(snapshots)], f.errs[:len(snapshots)]
}

func TestReconciliationCountsSuccessfulCostWindowsDespiteErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("valkey timeout")
	installer := &fakeBatchInstaller{
		installed: []limits.Installed{
			{Daily: true, Monthly: true},
			{Daily: true, Monthly: false},
			{Daily: false, Monthly: true},
			{Daily: true, Monthly: true},
			{Daily: true, Monthly: true},
		},
		errs: []error{boom, nil, nil, errors.New("later failure"), nil},
	}
	snapshots := []limits.Snapshot{
		{OwnerID: testID, Basis: limits.BasisCost},
		{OwnerID: testID, Basis: limits.BasisCost},
		{OwnerID: testID, Basis: limits.BasisCharge},
		{OwnerID: testID, Basis: limits.BasisCost},
		{OwnerID: testID, Basis: limits.BasisCost},
	}
	report, err := reconcileSnapshots(t.Context(), installer, snapshots)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if report.KeysReconciled != 2 || report.DailyWindowsReconciled != 2 || report.MonthlyWindowsReconciled != 1 {
		t.Fatalf("report = %+v, want two daily and one monthly cost windows", report)
	}
}
