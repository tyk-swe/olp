use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use sha2::{Digest, Sha256};
use sqlx::{AssertSqlSafe, Connection, PgConnection, PgPool};
use tracing::{info, warn};

use crate::admission::Limiter;
use crate::ledger::snapshots;
use crate::scripts::BoxFuture;
use crate::types::{Basis, Installed, LimitsError, Snapshot};

pub const COST_RECONCILIATION_LOCK_ID: i64 = 0x4f4c_505f_4352;
const RECONCILIATION_INTERVAL: Duration = Duration::from_secs(60);
const RECONCILIATION_PASS_TIMEOUT: Duration = Duration::from_secs(120);
const LEADER_CLOSE_TIMEOUT: Duration = Duration::from_secs(5);

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Report {
    pub lock_acquired: bool,
    pub keys_reconciled: i64,
    pub daily_windows_reconciled: i64,
    pub monthly_windows_reconciled: i64,
}

impl Report {
    fn counting(self, installed: Installed) -> Self {
        Self {
            lock_acquired: self.lock_acquired,
            keys_reconciled: self.keys_reconciled + i64::from(installed.daily || installed.monthly),
            daily_windows_reconciled: self.daily_windows_reconciled + i64::from(installed.daily),
            monthly_windows_reconciled: self.monthly_windows_reconciled
                + i64::from(installed.monthly),
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ReconcileOutcome {
    Success,
    Failure,
    Skipped,
}

pub trait SnapshotInstaller: Send + Sync {
    fn install_snapshot_batch<'a>(
        &'a self,
        snapshots: &'a [Snapshot],
    ) -> BoxFuture<'a, Vec<Result<Installed, LimitsError>>>;
}

impl SnapshotInstaller for Limiter {
    fn install_snapshot_batch<'a>(
        &'a self,
        snapshots: &'a [Snapshot],
    ) -> BoxFuture<'a, Vec<Result<Installed, LimitsError>>> {
        Box::pin(async move { self.install_snapshot_batch(snapshots).await })
    }
}

pub fn lock_id(region: &str) -> i64 {
    if region.is_empty() {
        return COST_RECONCILIATION_LOCK_ID;
    }
    let digest = Sha256::digest(format!("openllmproxy:cost-reconciliation:{region}").as_bytes());
    let mut buf = [0_u8; 8];
    buf.copy_from_slice(&digest[..8]);
    i64::from_be_bytes(buf)
}

pub struct Leader {
    conn: PgConnection,
}

impl Leader {
    pub async fn try_acquire(pool: &PgPool, region: &str) -> Result<Option<Self>, LimitsError> {
        let pooled = pool.acquire().await?;
        let mut conn = pooled.detach();
        let timeout_ms = RECONCILIATION_PASS_TIMEOUT.as_millis();
        let set_timeout = format!("SET statement_timeout = {timeout_ms}");
        if let Err(err) = sqlx::query(AssertSqlSafe(set_timeout))
            .execute(&mut conn)
            .await
        {
            close_leader_conn(conn).await;
            return Err(err.into());
        }
        let held: Result<bool, sqlx::Error> = sqlx::query_scalar("SELECT pg_try_advisory_lock($1)")
            .bind(lock_id(region))
            .fetch_one(&mut conn)
            .await;
        match held {
            Ok(true) => Ok(Some(Self { conn })),
            Ok(false) => {
                close_leader_conn(conn).await;
                Ok(None)
            }
            Err(err) => {
                close_leader_conn(conn).await;
                Err(err.into())
            }
        }
    }

    pub async fn reconcile(
        &mut self,
        installer: &dyn SnapshotInstaller,
        now: DateTime<Utc>,
    ) -> Result<Report, LimitsError> {
        let snaps = snapshots(&mut self.conn, now).await?;
        let report = reconcile_snapshots(installer, &snaps).await?;
        self.conn.ping().await?;
        Ok(report)
    }

    pub async fn close(self) {
        close_leader_conn(self.conn).await;
    }
}

async fn close_leader_conn(conn: PgConnection) {
    let _ = tokio::time::timeout(LEADER_CLOSE_TIMEOUT, conn.close()).await;
}

pub async fn reconcile_snapshots(
    installer: &dyn SnapshotInstaller,
    snaps: &[Snapshot],
) -> Result<Report, LimitsError> {
    let results = installer.install_snapshot_batch(snaps).await;
    let mut report = Report {
        lock_acquired: true,
        ..Report::default()
    };
    let mut first_err: Option<LimitsError> = None;
    for (snapshot, res) in snaps.iter().zip(results) {
        match res {
            Ok(applied) => {
                if snapshot.basis.normalized() == Basis::Cost {
                    report = report.counting(applied);
                }
            }
            Err(err) => {
                if first_err.is_none() {
                    first_err = Some(err);
                }
            }
        }
    }
    match first_err {
        Some(err) => Err(err),
        None => Ok(report),
    }
}

pub struct ReconciliationWorker<C, K> {
    pub pool: PgPool,
    pub region: String,
    pub connect: C,
    pub checkpoint: K,
}

impl<C, CFut, K, KFut> ReconciliationWorker<C, K>
where
    C: Fn() -> CFut + Send + Sync,
    CFut: std::future::Future<Output = Result<Arc<dyn SnapshotInstaller>, LimitsError>> + Send,
    K: Fn(ReconcileOutcome, bool) -> KFut + Send + Sync,
    KFut: std::future::Future<Output = Result<(), LimitsError>> + Send,
{
    pub async fn run(&self, mut shutdown: tokio::sync::watch::Receiver<bool>) {
        let mut leader: Option<Leader> = None;
        let mut ticker = tokio::time::interval(RECONCILIATION_INTERVAL);
        loop {
            if *shutdown.borrow() {
                break;
            }
            let (outcome, progress) = self.pass(&mut leader).await;
            if *shutdown.borrow() {
                break;
            }
            if let Err(err) = (self.checkpoint)(outcome, progress).await {
                warn!(error = %err, "cost reconciliation checkpoint failed");
            }
            tokio::select! {
                _ = shutdown.changed() => break,
                _ = ticker.tick() => {}
            }
        }
        if let Some(held) = leader {
            held.close().await;
        }
    }

    async fn pass(&self, leader: &mut Option<Leader>) -> (ReconcileOutcome, bool) {
        let run = async {
            if leader.is_none() {
                match Leader::try_acquire(&self.pool, &self.region).await {
                    Ok(Some(acquired)) => *leader = Some(acquired),
                    Ok(None) => return (ReconcileOutcome::Skipped, false),
                    Err(err) => {
                        warn!(error = %err, "cost reconciliation could not elect a leader");
                        return (ReconcileOutcome::Failure, false);
                    }
                }
            }
            let installer = match (self.connect)().await {
                Ok(i) => i,
                Err(err) => {
                    warn!(error = %err, "cost reconciliation could not reach Valkey");
                    if let Some(held) = leader.take() {
                        held.close().await;
                    }
                    return (ReconcileOutcome::Failure, false);
                }
            };
            let Some(held) = leader.as_mut() else {
                return (ReconcileOutcome::Skipped, false);
            };
            match held.reconcile(installer.as_ref(), Utc::now()).await {
                Ok(report) => {
                    if report.keys_reconciled > 0 {
                        info!(
                            keys = report.keys_reconciled,
                            daily_windows = report.daily_windows_reconciled,
                            monthly_windows = report.monthly_windows_reconciled,
                            "reconciled cost budgets"
                        );
                    }
                    (ReconcileOutcome::Success, report.keys_reconciled > 0)
                }
                Err(err) => {
                    warn!(error = %err, "cost reconciliation pass failed");
                    if let Some(dropped) = leader.take() {
                        dropped.close().await;
                    }
                    (ReconcileOutcome::Failure, false)
                }
            }
        };
        if let Ok(outcome) = tokio::time::timeout(RECONCILIATION_PASS_TIMEOUT, run).await {
            outcome
        } else {
            warn!("cost reconciliation pass timed out");
            if let Some(dropped) = leader.take() {
                dropped.close().await;
            }
            (ReconcileOutcome::Failure, false)
        }
    }
}
