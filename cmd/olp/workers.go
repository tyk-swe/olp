package main

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/code/sessions/allowance"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/identity/keys"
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
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	pricebookadmin "github.com/tyk-swe/olp/internal/usage/pricebook/admin"
	reportsexports "github.com/tyk-swe/olp/internal/usage/reports/exports"
	"github.com/tyk-swe/olp/internal/usage/retention"
)

func (r *running) startRecoveryPlane() {
	for _, run := range slices.Concat(
		r.accountingWorkers(),
		r.codeWorkers(),
		r.inferenceWorkers(),
		r.operationsWorkers(),
		r.providerWorkers(),
	) {
		r.startTask(&r.workers, run)
	}
}

func (r *running) accountingWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	store, syncer := r.stores.debitStore, r.stores.syncer
	toolLedger := accounting.NewDurableLedger(pool, store, syncer, nil)
	managedExporter := &sinks.Worker{Pool: pool, Keys: core.keys, Installation: r.stores.installation, Egress: core.policy}
	pricingSync := &pricebookadmin.SyncWorker{
		Pool:        pool,
		Egress:      core.policy,
		Catalog:     r.reference,
		CatalogKeys: r.catalogKeys,
		Normalizer:  pricebook.NewNormalizer(vendors.Kind),
		Log:         r.log,
	}
	requestExporter := &reportsexports.Worker{
		Pool:      pool,
		Store:     reportsexports.NewStore(pool),
		Artifacts: reportsexports.NewPostgresStore(pool),
		Log:       r.log,
		Now:       time.Now,
	}
	return slices.Concat([]func(context.Context){
		func(ctx context.Context) { managedExporter.Run(ctx, r.log) },
		core.exporter.Run,
		core.focusWorker.Run,
		core.importer.Run,
		pricingSync.Run,
		requestExporter.Run,
		func(ctx context.Context) {
			store.RunReconciliation(ctx, syncer, toolLedger, accounting.OrphanDispatchAge, r.log)
		},
		func(ctx context.Context) { store.RunWorkflowModelRecovery(ctx, r.log) },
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
		Authorizer:        &accounts.Authorizer{Pool: pool, Credentials: core.rt, Plugins: core.pluginHost},
		CredentialRefused: core.rt.CredentialRefused,
		Egress:            core.policy,
		TransportPool:     core.codePool,
		CodexPacer:        core.codexPacer,
		NetworkSecret: func(ctx context.Context, providerID, credentialID string) ([]byte, error) {
			return core.rt.NetworkSecret(ctx, nil, providerID, credentialID)
		},
		Log: r.log,
	}
	return []func(context.Context){allowanceReader.Run, core.runners.Orchestrator.Run}
}

func (r *running) inferenceWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	batchAuth := transport.NewSigningAuth(core.policy, os.Getenv, core.pluginHost)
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
	keyRotator := &keys.RotationWorker{
		Pool:         pool,
		Auth:         core.auth,
		Keys:         core.keys,
		Installation: r.stores.installation,
		AdvanceAuthority: func(ctx context.Context, tx pgx.Tx, keyID string) error {
			_, err := release.AdvanceKeyAuthority(ctx, tx, keyID)
			return err
		},
		Log: r.log,
	}
	return []func(context.Context){
		func(ctx context.Context) {
			notifications.RunDelivery(ctx, notifications.DeliveryConfig{
				Pool: pool, Keys: core.keys, Installation: r.stores.installation, Log: r.log,
				Sender: notifications.NewSender(*core.policy), Fleet: r.stores.fleet, Catalog: r.reference,
				NewID: ids.New, Now: time.Now,
			})
		},
		keyRotator.Run,
		func(ctx context.Context) {
			exportCleaner := &reportsexports.Worker{
				Pool:      pool,
				Store:     reportsexports.NewStore(pool),
				Artifacts: reportsexports.NewPostgresStore(pool),
				Log:       r.log,
				Now:       time.Now,
			}
			retention.RunWorker(ctx, pool, retention.MaintenanceTasks{
				ExpireResources:      resources.New(pool).Expire,
				ExpireKeyOverlaps:    keys.ExpireKeyOverlaps,
				ExpireInstallStatus:  release.ExpireInstallStatus,
				ExpireRequestExports: exportCleaner.ExpireArtifacts,
				PurgeClosedBatches:   batches.NewStore(pool).PurgeClosedBefore,
				Purges:               retention.Purges{Enrollments: grants.PurgeExpiredEnrollments, TraceSpans: traces.PurgeExpiredSpans},
			}, r.log)
		},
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
