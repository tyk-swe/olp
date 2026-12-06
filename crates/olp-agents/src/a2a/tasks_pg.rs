use std::sync::Arc;
use std::time::Duration;

use chrono::Utc;
use olp_domain::agent::Revision as AgentRevision;
use olp_domain::authority::Authority;
use olp_domain::ids;
use olp_limits::debits::{
    Affinity, Kind as DebitKind, ResultRecord, State as DebitState, Store as DebitStore,
    Syncer as DebitSyncer, settle_agent_tx,
};
use olp_limits::{Intent, Lease, Limiter};
use olp_platform::secrets::{AuthKey, DigestPurpose, random_token};
use olp_usage::pricebook::store::installation_currency;
use sha2::{Digest, Sha256};
use sqlx::{PgPool, Row};

use crate::a2a::runs::{ensure_boundary_accounts_tx, prepare_step_tx, start_run_tx};
use crate::a2a::tasks::{
    MAX_ACTIVE_TASKS_PER_KEY, SendIntent, SendOutcome, TaskDispatch, TaskError, TaskRecord,
    TaskStateRecord, TaskStates, TaskStore, agent_rate_requests, max_task_continuations,
    task_deadline_seconds,
};
use crate::a2a::tasks_sql::{finish_rate, map_task_limits, settle_task_tx};
use crate::auth::{BoxFuture, cost_boundaries_for};

#[derive(Debug, Clone)]
pub(crate) struct TaskReservation {
    pub(crate) dispatch_id: String,
    pub(crate) claim_id: String,
    pub(crate) run_id: String,
    pub(crate) step_id: String,
    pub(crate) event_id: String,
    pub(crate) price: String,
}

impl TaskReservation {
    fn new(price: String) -> Self {
        Self {
            dispatch_id: ids::new_uuid_v7(),
            claim_id: ids::new_uuid_v7(),
            run_id: ids::new_uuid_v7(),
            step_id: ids::new_uuid_v7(),
            event_id: ids::new_uuid_v7(),
            price,
        }
    }
}

pub struct PgTaskStore {
    pub(crate) pool: PgPool,
    pub(crate) debits: Arc<DebitStore>,
    syncer: Arc<DebitSyncer>,
    limiter: Arc<Limiter>,
    auth: Arc<AuthKey>,
}

impl PgTaskStore {
    pub fn new(
        pool: PgPool,
        debits: Arc<DebitStore>,
        syncer: Arc<DebitSyncer>,
        limiter: Arc<Limiter>,
        auth: Arc<AuthKey>,
    ) -> Arc<Self> {
        Arc::new(Self {
            pool,
            debits,
            syncer,
            limiter,
            auth,
        })
    }

    async fn reserve(
        &self,
        authority: &Authority,
        revision: &AgentRevision,
        release_id: &str,
    ) -> Result<TaskReservation, TaskError> {
        let Some(project_id) = authority.project_id.as_deref() else {
            return Err(TaskError::Authority);
        };
        let Some(agent_def) = revision.definition.agent.as_ref() else {
            return Err(TaskError::Authority);
        };
        if agent_def.message_price.is_empty() || release_id.is_empty() {
            return Err(TaskError::Authority);
        }
        let boundaries = cost_boundaries_for(authority, "");
        if !boundaries.resolved {
            return Err(TaskError::Authority);
        }
        let currency = installation_currency(&self.pool)
            .await
            .map_err(|_| TaskError::Authority)?;
        if currency.is_empty() {
            return Err(TaskError::Authority);
        }
        let res = TaskReservation::new(agent_def.message_price.clone());
        let intent = Intent {
            id: res.dispatch_id.clone(),
            api_key_id: authority.id.clone(),
            project_id: project_id.to_owned(),
            run_id: res.run_id.clone(),
            step_id: res.step_id.clone(),
            kind: DebitKind::Agent,
            claim_id: res.claim_id.clone(),
            affinity: Affinity {
                release_id: release_id.to_owned(),
                revision_id: revision.id.clone(),
                pricing_revision_id: agent_def.pricing_revision_id.clone(),
                ..Affinity::default()
            },
            currency,
            cost_bound: agent_def.message_price.clone(),
            charge_bound: agent_def.message_price.clone(),
            prepared_until: Utc::now() + chrono::Duration::seconds(90),
        };
        let mut tx = self.pool.begin().await?;
        start_run_tx(
            &mut tx,
            &self.auth,
            authority,
            &res.run_id,
            "agents",
            &revision.publication_id,
            &revision.id,
        )
        .await
        .map_err(|e| map_task_limits(&e))?;
        ensure_boundary_accounts_tx(&mut tx, authority, &boundaries)
            .await
            .map_err(|e| map_task_limits(&e))?;
        let state = prepare_step_tx(&mut tx, authority, &intent, 0, &boundaries.owners())
            .await
            .map_err(|e| map_task_limits(&e))?;
        if state != DebitState::Prepared {
            return Err(TaskError::Conflict);
        }
        tx.commit().await?;
        if let Err(err) = self
            .syncer
            .admit(&res.dispatch_id, &res.claim_id, &boundaries.admissions())
            .await
        {
            let _ = tokio::time::timeout(
                Duration::from_secs(5),
                self.debits
                    .release_undispatched(&res.dispatch_id, &res.claim_id),
            )
            .await;
            return Err(map_task_limits(&err));
        }
        Ok(res)
    }

    async fn admit_task(
        &self,
        res: &TaskReservation,
        authority: &Authority,
        task_id: &str,
        revision: &AgentRevision,
    ) -> Result<String, TaskError> {
        let Some(def) = revision.definition.agent.as_ref() else {
            return Err(TaskError::Authority);
        };
        let token = format!("olpt_{}", random_token());
        let delegation_digest =
            hex::decode(&authority.delegation_token_digest).map_err(|_| TaskError::Conflict)?;
        let mut tx = self.pool.begin().await?;
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1,0))")
            .bind(format!("a2a-task:{}", authority.id))
            .execute(&mut *tx)
            .await?;
        if task_id.is_empty() {
            let count: i64 = sqlx::query_scalar(
                "SELECT (SELECT count(*) FROM olp.a2a_tasks WHERE api_key_id=$1::uuid AND state IN ('active','outcome_unknown'))
                 + (SELECT count(*) FROM olp.a2a_task_admissions a JOIN olp.execution_debits d ON d.id=a.dispatch_id WHERE a.api_key_id=$1::uuid AND a.task_id IS NULL AND d.state NOT IN ('settled','released','not_accepted'))",
            )
            .bind(&authority.id)
            .fetch_one(&mut *tx)
            .await?;
            if count >= MAX_ACTIVE_TASKS_PER_KEY {
                return Err(TaskError::TaskLimit);
            }
        } else {
            let updated = sqlx::query(
                "UPDATE olp.a2a_tasks SET continuations=continuations+1
                 WHERE id=$1::uuid AND (($4='' AND api_key_id=$2::uuid AND delegation_pair_digest='') OR ($4<>'' AND delegation_pair_digest=$4))
                   AND state='active' AND deadline_at>now() AND continuations<$3",
            )
            .bind(task_id)
            .bind(&authority.id)
            .bind(max_task_continuations(def))
            .bind(&authority.delegation_pair_digest)
            .execute(&mut *tx)
            .await?;
            if updated.rows_affected() != 1 {
                return Err(TaskError::TaskLimit);
            }
        }
        sqlx::query(
            "INSERT INTO olp.a2a_task_admissions(dispatch_id,api_key_id,task_id) VALUES($1::uuid,$2::uuid,NULLIF($3,'')::uuid)",
        )
        .bind(&res.dispatch_id)
        .bind(&authority.id)
        .bind(task_id)
        .execute(&mut *tx)
        .await?;
        let token_digest = self.auth.digest(DigestPurpose::TaskCapability, &token);
        sqlx::query(
            "INSERT INTO olp.a2a_task_capabilities(dispatch_id,token_digest,publication_id,revision_id,task_id,expires_at,caller_workload_revision_id,caller_expires_at,end_user_digest,delegation_token_digest)
             SELECT $1::uuid,$2,$3::uuid,$4::uuid,NULLIF($5,'')::uuid,LEAST(a.created_at+$6*interval '1 second',COALESCE(t.deadline_at,'infinity'::timestamptz),COALESCE($8::timestamptz,'infinity'::timestamptz)),NULLIF($7,'')::uuid,$8,$9,$10
             FROM olp.a2a_task_admissions a LEFT JOIN olp.a2a_tasks t ON t.id=a.task_id WHERE a.dispatch_id=$1::uuid",
        )
        .bind(&res.dispatch_id)
        .bind(token_digest.as_slice())
        .bind(&revision.publication_id)
        .bind(&revision.id)
        .bind(task_id)
        .bind(task_deadline_seconds(def))
        .bind(&authority.workload_revision)
        .bind(authority.expires_at)
        .bind(&authority.end_user_digest)
        .bind(&delegation_digest)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(token)
    }

    async fn admit_rate(&self, authority: &Authority) -> Result<Vec<Lease>, TaskError> {
        let reqs = agent_rate_requests(authority);
        let mut leases = Vec::with_capacity(reqs.len());
        for req in &reqs {
            if let Ok(lease) = self.limiter.reserve(req).await {
                leases.push(lease);
            } else {
                finish_rate(&leases, false).await;
                return Err(TaskError::RateLimit);
            }
        }
        Ok(leases)
    }

    async fn settle(
        &self,
        res: &TaskReservation,
        intent: &SendIntent,
        outcome: &SendOutcome,
    ) -> Result<String, TaskError> {
        let Some(project_id) = intent.authority.project_id.as_deref() else {
            return Err(TaskError::Conflict);
        };
        if outcome.upstream_id.len() > 1024
            || outcome.context_id.len() > 1024
            || outcome.upstream_id.contains('\0')
            || outcome.context_id.contains('\0')
        {
            return Err(TaskError::Conflict);
        }
        let mut tx = self.pool.begin().await?;
        sqlx::query(
            "SELECT 1 FROM olp.a2a_task_capabilities WHERE dispatch_id=$1::uuid FOR UPDATE",
        )
        .bind(&res.dispatch_id)
        .execute(&mut *tx)
        .await?;
        let task_id = settle_task_tx(&mut tx, res, intent, project_id, outcome).await?;
        let result_digest =
            Sha256::digest(format!("olp:a2a-result:{}", res.dispatch_id).as_bytes()).to_vec();
        let evidence_digest =
            Sha256::digest(format!("olp:a2a-settled:{}", res.dispatch_id).as_bytes()).to_vec();
        let record = ResultRecord {
            dispatch_id: res.dispatch_id.clone(),
            result_digest,
            evidence_digest,
            event_id: res.event_id.clone(),
            cost: res.price.clone(),
            charge: res.price.clone(),
            final_result: true,
            complete: true,
            unpriced: false,
            observed_at: Some(Utc::now()),
            resolves_result_digests: Vec::new(),
        };
        settle_agent_tx(&mut tx, &record)
            .await
            .map_err(|e| map_task_limits(&e))?;
        if task_id.is_empty() {
            sqlx::query("DELETE FROM olp.a2a_task_capabilities WHERE dispatch_id=$1::uuid")
                .bind(&res.dispatch_id)
                .execute(&mut *tx)
                .await?;
        } else {
            sqlx::query(
                "UPDATE olp.a2a_tasks t SET continuations=t.continuations+a.callback_attempts,callback_attempts=t.callback_attempts+a.callback_attempts
                 FROM olp.a2a_task_admissions a WHERE a.dispatch_id=$1::uuid AND a.task_id IS NULL AND t.id=$2::uuid",
            )
            .bind(&res.dispatch_id)
            .bind(&task_id)
            .execute(&mut *tx)
            .await?;
            sqlx::query(
                "UPDATE olp.a2a_task_capabilities SET task_id=$2::uuid WHERE dispatch_id=$1::uuid",
            )
            .bind(&res.dispatch_id)
            .bind(&task_id)
            .execute(&mut *tx)
            .await?;
            sqlx::query(
                "UPDATE olp.a2a_tasks SET state=CASE WHEN state='outcome_unknown' AND $2='active' THEN state ELSE $2 END
                 WHERE id=$1::uuid AND (state IN ('active','outcome_unknown') OR state=$2)",
            )
            .bind(&task_id)
            .bind(outcome.state.as_str())
            .execute(&mut *tx)
            .await?;
        }
        sqlx::query("DELETE FROM olp.a2a_task_admissions WHERE dispatch_id=$1::uuid")
            .bind(&res.dispatch_id)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        Ok(task_id)
    }
}

struct PgTaskDispatch {
    store: Arc<PgTaskStore>,
    reservation: TaskReservation,
    intent: SendIntent,
    capability: String,
    leases: Vec<Lease>,
}

impl TaskDispatch for PgTaskDispatch {
    fn capability(&self) -> &str {
        &self.capability
    }

    fn mark_dispatched(&self) -> BoxFuture<'_, Result<(), TaskError>> {
        Box::pin(async move {
            self.store
                .debits
                .mark_dispatched(&self.reservation.dispatch_id, &self.reservation.claim_id)
                .await
                .map_err(|e| map_task_limits(&e))
        })
    }

    fn settle(&self, outcome: SendOutcome) -> BoxFuture<'_, Result<String, TaskError>> {
        Box::pin(async move {
            self.store
                .settle(&self.reservation, &self.intent, &outcome)
                .await
        })
    }

    fn abort(&self) -> BoxFuture<'_, ()> {
        Box::pin(async move {
            self.store.release(&self.reservation).await;
            finish_rate(&self.leases, false).await;
        })
    }

    fn unknown(&self) -> BoxFuture<'_, ()> {
        Box::pin(async move { self.store.unknown(&self.reservation).await })
    }

    fn finish(&self) -> BoxFuture<'_, ()> {
        Box::pin(async move { finish_rate(&self.leases, true).await })
    }
}

impl TaskStates for PgTaskStore {
    fn record_state<'a>(
        &'a self,
        task_id: &'a str,
        state: TaskStateRecord,
    ) -> BoxFuture<'a, Result<(), TaskError>> {
        Box::pin(async move {
            if task_id.is_empty() {
                return Ok(());
            }
            let res = sqlx::query(
                "UPDATE olp.a2a_tasks SET state=CASE WHEN state='outcome_unknown' AND $2='active' THEN state ELSE $2 END
                 WHERE id=$1::uuid AND (state IN ('active','outcome_unknown') OR state=$2)",
            )
            .bind(task_id)
            .bind(state.as_str())
            .execute(&self.pool)
            .await?;
            if res.rows_affected() != 1 {
                return Err(TaskError::NotFound);
            }
            Ok(())
        })
    }
}

impl TaskStore for Arc<PgTaskStore> {
    fn find<'a>(
        &'a self,
        authority: &'a Authority,
        publication_id: &'a str,
        raw_id: &'a str,
    ) -> BoxFuture<'a, Result<TaskRecord, TaskError>> {
        Box::pin(async move {
            let Some(project_id) = authority.project_id.as_deref() else {
                return Err(TaskError::NotFound);
            };
            if !ids::valid(raw_id) {
                return Err(TaskError::NotFound);
            }
            let row = sqlx::query(
                "SELECT id::text,upstream_id,upstream_context_id,revision_id::text,COALESCE(oauth_binding_digest,'')
                 FROM olp.a2a_tasks
                 WHERE id=$1::uuid AND project_id=$3::uuid AND publication_id=$4::uuid
                   AND (($5='' AND api_key_id=$2::uuid AND delegation_pair_digest='') OR ($5<>'' AND delegation_pair_digest=$5))",
            )
            .bind(raw_id)
            .bind(&authority.id)
            .bind(project_id)
            .bind(publication_id)
            .bind(&authority.delegation_pair_digest)
            .fetch_optional(&self.pool)
            .await?
            .ok_or(TaskError::NotFound)?;
            Ok(TaskRecord {
                id: row.try_get(0)?,
                upstream_id: row.try_get(1)?,
                context_id: row.try_get(2)?,
                revision_id: row.try_get(3)?,
                binding: row.try_get(4)?,
            })
        })
    }

    fn prepare(
        &self,
        intent: SendIntent,
    ) -> BoxFuture<'_, Result<Box<dyn TaskDispatch>, TaskError>> {
        Box::pin(async move {
            let res = self
                .reserve(&intent.authority, &intent.revision, &intent.release_id)
                .await?;
            let Ok(capability) = self
                .admit_task(&res, &intent.authority, &intent.task_id, &intent.revision)
                .await
            else {
                self.release(&res).await;
                return Err(TaskError::TaskLimit);
            };
            let Ok(leases) = self.admit_rate(&intent.authority).await else {
                self.release(&res).await;
                return Err(TaskError::RateLimit);
            };
            Ok(Box::new(PgTaskDispatch {
                store: Arc::clone(self),
                reservation: res,
                intent,
                capability,
                leases,
            }) as Box<dyn TaskDispatch>)
        })
    }
}

impl TaskStates for Arc<PgTaskStore> {
    fn record_state<'a>(
        &'a self,
        task_id: &'a str,
        state: TaskStateRecord,
    ) -> BoxFuture<'a, Result<(), TaskError>> {
        PgTaskStore::record_state(self.as_ref(), task_id, state)
    }
}
