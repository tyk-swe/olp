package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/code/sessions/allowance"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/resources/batches/reconcile"
	"github.com/tyk-swe/olp/internal/resources/batches/upstream"
	retainedworker "github.com/tyk-swe/olp/internal/resources/worker"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/ingest"
	"github.com/tyk-swe/olp/internal/usage/retention"
)

func (r *running) startRecoveryPlane() func() {
	var wg sync.WaitGroup
	ctx := r.workers
	for _, run := range slices.Concat(
		r.accountingWorkers(),
		r.codeWorkers(),
		r.inferenceWorkers(),
		r.operationsWorkers(),
		r.providerWorkers(),
	) {
		wg.Go(r.supervise(func() { run(ctx) }))
	}
	return wg.Wait
}

func (r *running) accountingWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	managedExporter := &sinks.Worker{Pool: pool, Keys: core.keys, Installation: r.stores.installation, Egress: core.policy}
	return slices.Concat([]func(context.Context){
		func(ctx context.Context) { managedExporter.Run(ctx, r.log) },
		core.exporter.Run,
		core.focusWorker.Run,
		core.importer.Run,
		func(ctx context.Context) {
			runDebitReconciliation(ctx, pool, r.stores.debitStore, r.stores.limitState().Syncer, r.log)
		},
		func(ctx context.Context) { recoverWorkflowModels(ctx, r.stores.debitStore, r.log) },
		func(ctx context.Context) { completeness.RunEpochDetection(ctx, pool, r.log) },
	}, r.sharedStateAccountingWorkers())
}

func (r *running) sharedStateAccountingWorkers() []func(context.Context) {
	limiter := r.stores.limiter
	if limiter == nil {
		return nil
	}
	pool, region := r.stores.pool, r.config.Region
	return []func(context.Context){
		func(ctx context.Context) {
			consumer := ingest.Consumer{Pool: pool, Client: r.feed.reader, Stream: r.feed.stream, Name: ingest.ConsumerName(r.config.Hostname), Region: region, Limiter: limiter, Log: r.log}
			if err := consumer.Run(ctx); err != nil {
				r.log.Error("request metadata consumer stopped", "error", err)
			}
		},
		func(ctx context.Context) {
			connect := func(context.Context) (ledger.Installer, error) { return limiter, nil }
			ledger.Worker{Pool: pool, Region: region, Connect: connect, Checkpoint: costCheckpoint(pool, region), Log: r.log}.Run(ctx)
		},
	}
}

func (r *running) codeWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	allowanceReader := &allowance.Reader{
		Pool: pool, Store: sessions.New(pool),
		Authorizer: &accounts.Authorizer{Pool: pool, Credentials: core.rt, Plugins: core.pluginHost},
		Egress:     core.policy,
		NetworkSecret: func(ctx context.Context, providerID, credentialID string) ([]byte, error) {
			return core.rt.NetworkSecret(ctx, nil, providerID, credentialID)
		},
		Log: r.log,
	}
	return []func(context.Context){allowanceReader.Run}
}

func (r *running) inferenceWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	batchAuth := connectors.NewSigningAuth(core.policy, os.Getenv, core.pluginHost)
	batchWorker := reconcile.New(reconcile.Deps{
		Pool: pool, Store: batches.NewStore(pool),
		Resources: resources.New(pool),
		Contracts: resources.NewContractStore(pool, r.stores.installation, core.keys),
		Resolver:  resources.NewResolver(pool), Credentials: core.rt,
		DigestKey: core.auth, Readers: upstream.New(batchAuth, core.policy), Egress: core.policy,
		Client: core.policy.Client(5 * time.Minute), Connections: egress.NewConnectionClientCache(128),
		Limiter: r.stores.limiter, Log: r.log, Now: time.Now,
	})
	retained := &retainedworker.Worker{Store: resources.New(pool), Retained: resources.NewRetainedStore(pool), Settlements: resources.NewSettlementStore(pool), Resolver: resources.NewResolver(pool), Credentials: core.rt, Auth: batchAuth, Egress: core.policy, Connections: egress.NewConnectionClientCache(128), Log: r.log}
	return []func(context.Context){r.media.service.Run, batchWorker.Run, retained.Run}
}

func (r *running) operationsWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	return []func(context.Context){
		func(ctx context.Context) {
			notifications.RunDelivery(ctx, notifications.DeliveryConfig{
				Pool: pool, Keys: core.keys, Installation: r.stores.installation, Log: r.log,
				Sender: notifications.NewSender(*core.policy), Fleet: r.stores.limitState().Fleet, Catalog: r.reference,
				NewID: ids.New, Now: time.Now,
			})
		},
		func(ctx context.Context) { runMaintenance(ctx, pool, r.log) },
	}
}

func (r *running) providerWorkers() []func(context.Context) {
	refresher := &grants.Refresher{Pool: r.stores.pool, Keys: r.core.keys, Installation: r.stores.installation, Plugins: r.core.pluginHost, Egress: r.core.policy, Log: r.log}
	return []func(context.Context){refresher.Run}
}

// probeCheckpoint records how one health probe pass ended in the shared
// worker health table.
func probeCheckpoint(pool *pgxpool.Pool, log *slog.Logger, region string) func(context.Context, int, error) {
	return func(ctx context.Context, probed int, err error) {
		outcome := worker.OutcomeSuccess
		if err != nil {
			outcome = worker.OutcomeFailure
			log.Warn("health probes failed", "error", err.Error())
		}
		if err := worker.New(worker.TaskHealthProbes, region).Checkpoint(ctx, pool, outcome, probed > 0); err != nil {
			log.Warn("health probe checkpoint failed", "error", err.Error())
		}
	}
}

// costCheckpoint records how one cost reconciliation pass ended in the shared
// worker health table. The limiter and the metadata plane keep their own
// outcome vocabularies, so the two are translated here rather than aliased.
func costCheckpoint(pool *pgxpool.Pool, region string) func(context.Context, ledger.Outcome, bool) error {
	return func(ctx context.Context, outcome ledger.Outcome, progress bool) error {
		recorded := worker.OutcomeSuccess
		switch outcome {
		case ledger.OutcomeFailure:
			recorded = worker.OutcomeFailure
		case ledger.OutcomeSkipped:
			recorded = worker.OutcomeSkipped
		}
		return worker.New(worker.TaskCostReconciliation, region).Checkpoint(ctx, pool, recorded, progress)
	}
}

func runDebitReconciliation(ctx context.Context, pool *pgxpool.Pool, store *debits.Store, syncer *debits.Syncer, log *slog.Logger) {
	toolLedger := accounting.NewDurableLedger(pool, store, syncer, nil)
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 40*time.Second)
		reconcileErr := reconcileDebitPass(pass, store, syncer, toolLedger)
		cancel()
		expiry, expiryCancel := context.WithTimeout(ctx, 5*time.Second)
		_, expiryErr := toolLedger.DrainExpiredCallIdentities(expiry, 256)
		expiryCancel()
		err := errors.Join(reconcileErr, expiryErr)
		outcome := worker.OutcomeSuccess
		if err != nil {
			outcome = worker.OutcomeFailure
			log.Warn("execution debit reconciliation failed", "error", err)
		}
		checkpoint, checkpointCancel := context.WithTimeout(ctx, 5*time.Second)
		if checkpointErr := worker.New(worker.TaskExecutionDebits, "").Checkpoint(checkpoint, pool, outcome, err == nil); checkpointErr != nil && ctx.Err() == nil {
			log.Warn("execution debit checkpoint failed", "error", checkpointErr)
		}
		checkpointCancel()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func reconcileDebitPass(ctx context.Context, store *debits.Store, syncer *debits.Syncer, toolLedger *accounting.DurableLedger) error {
	if syncer == nil {
		if _, err := store.RecoverPrepared(ctx, 256); err != nil {
			return err
		}
	} else if err := syncer.ReconcileDebits(ctx); err != nil {
		return err
	}
	_, err := toolLedger.RecoverOrphanedDispatches(ctx, time.Now().Add(-accounting.OrphanDispatchAge), 256)
	return err
}

func recoverWorkflowModels(ctx context.Context, store *debits.Store, log *slog.Logger) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := store.RecoverOrphanedWorkflowModels(pass, 256)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Warn("workflow model recovery failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Composition supervises resource, batch-settlement and usage retention under
// the existing maintenance cadence and checkpoint.
func runMaintenance(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	ticker := time.NewTicker(retention.MaintenanceInterval)
	defer ticker.Stop()
	store := resources.New(pool)
	for {
		now := time.Now()
		resourceCtx, stopResource := context.WithTimeout(ctx, retention.MaintenanceInterval/2)
		_, resourceErr := store.Expire(resourceCtx, now)
		resourceErr = errors.Join(resourceErr, keys.ExpireKeyOverlaps(resourceCtx, pool), release.ExpireInstallStatus(resourceCtx, pool))
		stopResource()
		usageCtx, stopUsage := context.WithTimeout(ctx, retention.MaintenanceInterval/2)
		report, usageErr := retention.RunMaintenance(usageCtx, pool, now, retention.Purges{Enrollments: grants.PurgeExpiredEnrollments, TraceSpans: traces.PurgeExpiredSpans})
		var batchErr error
		if report.LockAcquired {
			batchStore := batches.NewStore(pool)
			_, batchErr = batchStore.PurgeClosedBefore(usageCtx, report.HistoryCutoff)
		}
		stopUsage()
		if ctx.Err() != nil {
			return
		}
		outcome, progress := worker.OutcomeSuccess, report.LockAcquired
		if resourceErr != nil || usageErr != nil || batchErr != nil {
			outcome, progress = worker.OutcomeFailure, false
			log.Error("maintenance pass failed", "resource_error_type", fmt.Sprintf("%T", resourceErr), "usage_error_type", fmt.Sprintf("%T", usageErr), "batch_error_type", fmt.Sprintf("%T", batchErr))
		} else if !report.LockAcquired {
			outcome = worker.OutcomeSkipped
		}
		if err := worker.New(worker.TaskMaintenance, "").Checkpoint(ctx, pool, outcome, progress); err != nil {
			log.Warn("maintenance health checkpoint failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
