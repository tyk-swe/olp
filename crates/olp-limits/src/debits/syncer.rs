use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex};

use chrono::Utc;
use olp_domain::ids;
use sqlx::{PgConnection, Row};

use crate::admission::DurableSyncer;
use crate::debits::State;
use crate::debits::store::{Store, lock_owners, owners_tx};
use crate::ledger;
use crate::owners::{Owner, OwnerKind};
use crate::scripts::{BoxFuture, CostCaps, Durable, Runner};
use crate::types::{Basis, Boundary, CostBudget, LimitsError, Snapshot, Windows};

const VERSION_CACHE_SIZE: usize = 8192;
const RECONCILE_BATCH: i64 = 128;
const FIRST_OWNER: &str = "00000000-0000-0000-0000-000000000000";

#[derive(Default)]
struct VersionCache {
    seen: Mutex<HashMap<String, i64>>,
}

impl VersionCache {
    fn is_current(&self, owner: &str, version: i64) -> bool {
        if version == 0 {
            return true;
        }
        let guard = self
            .seen
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        guard.get(owner).copied() == Some(version)
    }

    fn record(&self, owner: &str, version: i64) {
        if version == 0 {
            return;
        }
        let mut guard = self
            .seen
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if !guard.contains_key(owner) && guard.len() >= VERSION_CACHE_SIZE {
            let evicted = guard.keys().next().cloned();
            if let Some(key) = evicted {
                guard.remove(&key);
            }
        }
        guard.insert(owner.to_owned(), version);
    }
}

pub struct Syncer {
    store: Arc<Store>,
    scripts: Runner,
    versions: VersionCache,
    reconcile_after: tokio::sync::Mutex<String>,
}

impl Syncer {
    pub fn new(store: Arc<Store>, scripts: Runner) -> Self {
        Self {
            store,
            scripts,
            versions: VersionCache::default(),
            reconcile_after: tokio::sync::Mutex::new(FIRST_OWNER.to_owned()),
        }
    }

    pub async fn sync_owner(&self, owner: &str) -> Result<(), LimitsError> {
        if !ids::valid(owner) {
            return Err(LimitsError::Authority);
        }
        let mut tx = self.store.pool().begin().await?;
        lock_owners(&mut tx, &[Owner::new(owner, OwnerKind::Key, Basis::Cost)]).await?;
        self.sync_owner_tx(&mut tx, owner).await?;
        tx.commit().await?;
        Ok(())
    }

    async fn sync_owner_tx(&self, conn: &mut PgConnection, owner: &str) -> Result<(), LimitsError> {
        let windows = ledger::current_budget_windows(&mut *conn, Utc::now()).await?;
        let version: i64 = sqlx::query_scalar(
            "SELECT COALESCE((SELECT version FROM olp.execution_debit_versions WHERE owner_id=$1::uuid),0)",
        )
        .bind(owner)
        .fetch_one(&mut *conn)
        .await?;
        for basis in [Basis::Cost, Basis::Charge] {
            let row = sqlx::query(
                "SELECT COALESCE(sum(GREATEST(0,o.bound-CASE WHEN o.basis='charge' THEN d.observed_charge ELSE d.observed_cost END)),0)::text,COALESCE(bool_or(d.bound_violation OR d.state='conflict'),false)
                 FROM olp.execution_debit_owners o JOIN olp.execution_debits d ON d.id=o.dispatch_id
                 WHERE o.owner_id=$1::uuid AND o.basis=$2 AND d.closed_at IS NULL",
            )
            .bind(owner)
            .bind(basis.as_str())
            .fetch_one(&mut *conn)
            .await?;
            let durable = Durable {
                version,
                open: row.try_get(0)?,
                blocked: row.try_get(1)?,
            };
            let snapshot = spend_tx(
                &mut *conn,
                &Owner::new(owner, OwnerKind::Key, basis),
                &windows,
            )
            .await?;
            let _ = self
                .scripts
                .install_snapshot(&snapshot, Some(&durable))
                .await?;
        }
        self.versions.record(owner, version);
        Ok(())
    }

    pub async fn check_owner_accounting(&self, owner: &str) -> Result<(), LimitsError> {
        let row = sqlx::query(
            "SELECT olp.has_pending_resource_usage($1::uuid),COALESCE((SELECT version FROM olp.execution_debit_versions WHERE owner_id=$1::uuid),0)",
        )
        .bind(owner)
        .fetch_one(self.store.pool())
        .await?;
        let pending: bool = row.try_get(0)?;
        let version: i64 = row.try_get(1)?;
        if pending {
            return Err(LimitsError::UninitializedCost);
        }
        if self.versions.is_current(owner, version) {
            return Ok(());
        }
        self.sync_owner(owner).await
    }

    pub async fn check_owners_accounting(&self, owners: &[String]) -> Result<(), LimitsError> {
        let unique = unique_owners(owners);
        if unique.is_empty() {
            return Ok(());
        }
        if unique.len() == 1 {
            return self.check_owner_accounting(&unique[0]).await;
        }
        let rows = sqlx::query(
            "SELECT u.owner::text,olp.has_pending_resource_usage(u.owner),COALESCE(v.version,0)
             FROM unnest($1::uuid[]) AS u(owner)
             LEFT JOIN olp.execution_debit_versions v ON v.owner_id=u.owner",
        )
        .bind(&unique)
        .fetch_all(self.store.pool())
        .await?;
        let mut statuses = Vec::with_capacity(rows.len());
        for row in rows {
            let owner: String = row.try_get(0)?;
            let pending: bool = row.try_get(1)?;
            let version: i64 = row.try_get(2)?;
            if pending {
                return Err(LimitsError::UninitializedCost);
            }
            statuses.push((owner, version));
        }
        for (owner, version) in statuses {
            if !self.versions.is_current(&owner, version) {
                self.sync_owner(&owner).await?;
            }
        }
        Ok(())
    }

    pub async fn admit(
        &self,
        id: &str,
        claim: &str,
        boundaries: &[Boundary],
    ) -> Result<(), LimitsError> {
        let mut tx = self.store.pool().begin().await?;
        let state_raw: Option<String> = sqlx::query_scalar(
            "SELECT state FROM olp.execution_debits WHERE id=$1::uuid AND claim_id=$2::uuid AND prepared_until>clock_timestamp() FOR UPDATE",
        )
        .bind(id)
        .bind(claim)
        .fetch_optional(&mut *tx)
        .await?;
        if state_raw.and_then(|s| State::parse(&s)) != Some(State::Prepared) {
            return Err(LimitsError::State);
        }
        let owners = owners_tx(&mut tx, id).await?;
        if boundaries.len() * 2 != owners.len() {
            return Err(LimitsError::Conflict);
        }
        lock_owners(&mut tx, &owners).await?;
        let mut kinds: HashMap<(&str, Basis), OwnerKind> = HashMap::with_capacity(owners.len());
        for owner in &owners {
            kinds.insert((owner.id.as_str(), owner.basis), owner.kind);
        }
        let mut seen = HashSet::with_capacity(boundaries.len());
        for boundary in boundaries {
            let Some(&kind) = kinds.get(&(
                boundary.owner.id.as_str(),
                boundary.owner.basis.normalized(),
            )) else {
                return Err(LimitsError::Conflict);
            };
            if !seen.insert(boundary.owner.id.as_str()) {
                return Err(LimitsError::Conflict);
            }
            if let Some(budget) = &boundary.budget {
                let owner = Owner::new(&boundary.owner.id, kind, boundary.owner.basis);
                self.admit_tx(&mut tx, &owner, budget).await?;
            }
        }
        sqlx::query("UPDATE olp.execution_debits SET state='ready' WHERE id=$1::uuid")
            .bind(id)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        Ok(())
    }

    async fn admit_tx(
        &self,
        conn: &mut PgConnection,
        owner: &Owner,
        budget: &CostBudget,
    ) -> Result<(), LimitsError> {
        if budget.owner.id != owner.id
            || budget.owner.basis.normalized() != owner.basis.normalized()
            || !ids::valid(&owner.id)
            || budget.validate().is_err()
        {
            return Err(LimitsError::Conflict);
        }
        self.sync_fresh_tx(conn, owner).await?;
        self.scripts
            .verify_cost(&CostCaps::from_budget(budget))
            .await
    }

    async fn sync_fresh_tx(
        &self,
        conn: &mut PgConnection,
        owner: &Owner,
    ) -> Result<(), LimitsError> {
        match self.sync_owner_tx(&mut *conn, &owner.id).await {
            Err(LimitsError::UninitializedCost) => {
                ledger::open_fresh_owner(&mut *conn, owner.kind, &owner.id).await?;
                self.sync_owner_tx(conn, &owner.id).await
            }
            other => other,
        }
    }

    pub async fn reconcile_debits(&self) -> Result<(), LimitsError> {
        let mut cursor = self.reconcile_after.lock().await;
        let _ = self.store.recover_prepared(256).await?;
        let owners: Vec<String> = sqlx::query_scalar(
            "SELECT owner_id::text FROM olp.execution_debit_versions WHERE owner_id>$1::uuid ORDER BY owner_id LIMIT $2",
        )
        .bind(cursor.as_str())
        .bind(RECONCILE_BATCH)
        .fetch_all(self.store.pool())
        .await?;
        for owner in &owners {
            let res = self.sync_owner(owner).await;
            (*cursor).clone_from(owner);
            if let Err(err) = res
                && !matches!(err, LimitsError::UninitializedCost)
            {
                return Err(err);
            }
        }
        if i64::try_from(owners.len()).unwrap_or(i64::MAX) < RECONCILE_BATCH {
            FIRST_OWNER.clone_into(&mut cursor);
        }
        Ok(())
    }
}

impl DurableSyncer for Syncer {
    fn sync_owner<'a>(&'a self, owner_id: &'a str) -> BoxFuture<'a, Result<(), LimitsError>> {
        Box::pin(async move { Self::sync_owner(self, owner_id).await })
    }
}

async fn spend_tx(
    conn: &mut PgConnection,
    owner: &Owner,
    w: &Windows,
) -> Result<Snapshot, LimitsError> {
    let rows = sqlx::query(
        "SELECT window_kind,sum(CASE WHEN $2='charge' THEN charged ELSE accrued END)::text,
         sum(CASE WHEN $2='charge' THEN uncharged_attempts ELSE unpriced_attempts END)::bigint
         FROM olp.execution_owner_spend WHERE owner_id=$1::uuid AND ((window_kind='day' AND window_id=$3) OR (window_kind='month' AND window_id=$4) OR (window_kind='week' AND window_id=$5)) GROUP BY window_kind",
    )
    .bind(&owner.id)
    .bind(owner.basis.as_str())
    .bind(w.daily_id)
    .bind(w.monthly_id)
    .bind(w.weekly_id)
    .fetch_all(conn)
    .await?;
    let mut by_kind: HashMap<String, (String, i64)> = HashMap::with_capacity(rows.len());
    for row in rows {
        let kind: String = row.try_get(0)?;
        let total: String = row.try_get(1)?;
        let missing: i64 = row.try_get(2)?;
        by_kind.insert(kind, (total, missing));
    }
    let Some((day_total, _)) = by_kind.remove("day") else {
        return Err(LimitsError::UninitializedCost);
    };
    let Some((week_total, _)) = by_kind.remove("week") else {
        return Err(LimitsError::UninitializedCost);
    };
    let Some((month_total, month_missing)) = by_kind.remove("month") else {
        return Err(LimitsError::UninitializedCost);
    };
    Ok(Snapshot {
        owner_id: owner.id.clone(),
        basis: owner.basis,
        windows: w.clone(),
        daily_accrued: day_total,
        weekly_accrued: week_total,
        monthly_accrued: month_total,
        unpriced_attempts: month_missing,
        request_id: String::new(),
    })
}

fn unique_owners(owners: &[String]) -> Vec<String> {
    let mut seen = HashSet::with_capacity(owners.len());
    owners
        .iter()
        .filter(|id| seen.insert(id.as_str()))
        .cloned()
        .collect()
}
