use std::time::Duration;

use chrono::Utc;
use olp_domain::agent::{CallbackAttempt, Draft as AgentDraft};
use olp_domain::ids;
use olp_limits::{Lease, LimitsError};
use sqlx::{PgConnection, Row};

use crate::a2a::tasks::{
    MonitorTasks, RemoteTask, SendIntent, SendOutcome, TaskError, task_deadline_seconds,
};
use crate::a2a::tasks_pg::{PgTaskStore, TaskReservation};
use crate::auth::BoxFuture;

impl PgTaskStore {
    pub(crate) async fn release(&self, res: &TaskReservation) {
        let Ok(Ok(())) = tokio::time::timeout(
            Duration::from_secs(5),
            self.debits
                .release_undispatched(&res.dispatch_id, &res.claim_id),
        )
        .await
        else {
            return;
        };
        let _ = sqlx::query(
            "WITH capabilities AS (DELETE FROM olp.a2a_task_capabilities WHERE dispatch_id=$1::uuid),
             removed AS (DELETE FROM olp.a2a_task_admissions WHERE dispatch_id=$1::uuid RETURNING task_id)
             UPDATE olp.a2a_tasks SET continuations=GREATEST(continuations-1,0) WHERE id=(SELECT task_id FROM removed)",
        )
        .bind(&res.dispatch_id)
        .execute(&self.pool)
        .await;
    }

    pub(crate) async fn unknown(&self, res: &TaskReservation) {
        let _ = tokio::time::timeout(
            Duration::from_secs(5),
            self.debits.mark_unknown(&res.dispatch_id, &res.claim_id),
        )
        .await;
        let _ = sqlx::query(
            "UPDATE olp.a2a_tasks SET state='outcome_unknown'
             WHERE id=(SELECT task_id FROM olp.a2a_task_admissions WHERE dispatch_id=$1::uuid) AND state='active'",
        )
        .bind(&res.dispatch_id)
        .execute(&self.pool)
        .await;
    }

    pub async fn remote(&self, id: &str) -> Result<RemoteTask, TaskError> {
        let row = sqlx::query(
            "SELECT t.id::text,t.project_id::text,t.publication_id::text,t.revision_id::text,t.upstream_id,COALESCE(t.oauth_binding_digest,''),v.definition
             FROM olp.a2a_tasks t JOIN olp.agent_publication_revisions v ON v.id=t.revision_id AND v.publication_id=t.publication_id
             WHERE t.id=$1::uuid",
        )
        .bind(id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(TaskError::NotFound)?;
        let def_val: serde_json::Value = row.try_get(6)?;
        let definition: AgentDraft =
            serde_json::from_value(def_val).map_err(|_| TaskError::Conflict)?;
        Ok(RemoteTask {
            id: row.try_get(0)?,
            key_id: String::new(),
            project_id: row.try_get(1)?,
            publication_id: row.try_get(2)?,
            revision_id: row.try_get(3)?,
            upstream_id: row.try_get(4)?,
            deadline: Utc::now(),
            workload_revision: String::new(),
            caller_expires_at: None,
            definition,
            binding: row.try_get(5)?,
            delegation: String::new(),
        })
    }
}

pub(crate) async fn settle_task_tx(
    conn: &mut PgConnection,
    res: &TaskReservation,
    intent: &SendIntent,
    project_id: &str,
    outcome: &SendOutcome,
) -> Result<String, TaskError> {
    if outcome.upstream_id.is_empty() {
        return Ok(String::new());
    }
    let Some(agent_def) = intent.revision.definition.agent.as_ref() else {
        return Err(TaskError::Conflict);
    };
    let id = ids::new_uuid_v7();
    sqlx::query(
        "INSERT INTO olp.a2a_tasks(id,api_key_id,project_id,publication_id,revision_id,dispatch_id,upstream_id,upstream_context_id,deadline_at,caller_workload_revision_id,caller_expires_at,state,oauth_binding_digest,delegation_pair_digest,delegation_agent_id,delegation_member_id,delegation_token_digest)
         VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,$6::uuid,$7,$8,(SELECT created_at FROM olp.a2a_task_admissions WHERE dispatch_id=$6::uuid)+$9*interval '1 second',NULLIF($10,'')::uuid,$11,$12,NULLIF($13,''),$14,NULLIF($15,'')::uuid,NULLIF($16,'')::uuid,$17)
         ON CONFLICT DO NOTHING",
    )
    .bind(&id)
    .bind(&intent.authority.id)
    .bind(project_id)
    .bind(&intent.revision.publication_id)
    .bind(&intent.revision.id)
    .bind(&res.dispatch_id)
    .bind(&outcome.upstream_id)
    .bind(&outcome.context_id)
    .bind(task_deadline_seconds(agent_def))
    .bind(&intent.authority.workload_revision)
    .bind(intent.authority.expires_at)
    .bind(outcome.state.as_str())
    .bind(&intent.binding)
    .bind(&intent.authority.delegation_pair_digest)
    .bind(&intent.authority.delegation_agent_id)
    .bind(&intent.authority.delegation_member_id)
    .bind(&intent.authority.delegation_token_digest)
    .execute(&mut *conn)
    .await?;
    let row = sqlx::query(
        "SELECT t.id::text,t.revision_id::text,t.dispatch_id::text,COALESCE(a.task_id::text,''),COALESCE(t.oauth_binding_digest,'')
         FROM olp.a2a_tasks t JOIN olp.a2a_task_admissions a ON a.dispatch_id=$5::uuid
         WHERE t.project_id=$2::uuid AND t.publication_id=$3::uuid AND t.upstream_id=$4
           AND (($6='' AND t.api_key_id=$1::uuid AND t.delegation_pair_digest='') OR ($6<>'' AND t.delegation_pair_digest=$6))",
    )
    .bind(&intent.authority.id)
    .bind(project_id)
    .bind(&intent.revision.publication_id)
    .bind(&outcome.upstream_id)
    .bind(&res.dispatch_id)
    .bind(&intent.authority.delegation_pair_digest)
    .fetch_one(&mut *conn)
    .await?;
    let public_id: String = row.try_get(0)?;
    let pinned: String = row.try_get(1)?;
    let task_dispatch: String = row.try_get(2)?;
    let expected: String = row.try_get(3)?;
    let stored_binding: String = row.try_get(4)?;
    if pinned != intent.revision.id
        || stored_binding != intent.binding
        || (expected.is_empty() && task_dispatch != res.dispatch_id)
        || (!expected.is_empty() && expected != public_id)
    {
        return Err(TaskError::Conflict);
    }
    Ok(public_id)
}

impl MonitorTasks for PgTaskStore {
    fn horizon(&self) -> BoxFuture<'_, Result<String, TaskError>> {
        Box::pin(async move {
            let val: Option<String> =
                sqlx::query_scalar("SELECT id::text FROM olp.a2a_tasks ORDER BY id DESC LIMIT 1")
                    .fetch_optional(&self.pool)
                    .await?;
            Ok(val.unwrap_or_default())
        })
    }

    fn page<'a>(
        &'a self,
        cursor: &'a str,
        horizon: &'a str,
    ) -> BoxFuture<'a, Result<Vec<RemoteTask>, TaskError>> {
        Box::pin(async move {
            let rows = sqlx::query(
                "SELECT t.id::text,t.api_key_id::text,t.project_id::text,t.publication_id::text,t.revision_id::text,t.upstream_id,t.deadline_at,COALESCE(t.caller_workload_revision_id::text,''),t.caller_expires_at,v.definition,COALESCE(t.oauth_binding_digest,''),t.delegation_token_digest
                 FROM olp.a2a_tasks t JOIN olp.agent_publication_revisions v ON v.id=t.revision_id
                 WHERE t.state IN ('active','outcome_unknown') AND (t.cancel_claimed_until IS NULL OR t.cancel_claimed_until<=now())
                   AND t.id>COALESCE(NULLIF($1,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid) AND t.id<=$2::uuid
                 ORDER BY t.id LIMIT 128",
            )
            .bind(cursor)
            .bind(horizon)
            .fetch_all(&self.pool)
            .await?;
            let mut out = Vec::with_capacity(rows.len());
            for row in rows {
                let def_val: serde_json::Value = row.try_get(9)?;
                let definition: AgentDraft =
                    serde_json::from_value(def_val).map_err(|_| TaskError::Conflict)?;
                out.push(RemoteTask {
                    id: row.try_get(0)?,
                    key_id: row.try_get(1)?,
                    project_id: row.try_get(2)?,
                    publication_id: row.try_get(3)?,
                    revision_id: row.try_get(4)?,
                    upstream_id: row.try_get(5)?,
                    deadline: row.try_get(6)?,
                    workload_revision: row.try_get(7)?,
                    caller_expires_at: row.try_get(8)?,
                    definition,
                    binding: row.try_get(10)?,
                    delegation: row.try_get(11)?,
                });
            }
            Ok(out)
        })
    }

    fn claim<'a>(&'a self, task_id: &'a str) -> BoxFuture<'a, Result<bool, TaskError>> {
        Box::pin(async move {
            let res = sqlx::query(
                "UPDATE olp.a2a_tasks SET cancel_claimed_until=now()+interval '30 seconds'
                 WHERE id=$1::uuid AND state IN ('active','outcome_unknown') AND (cancel_claimed_until IS NULL OR cancel_claimed_until<=now())",
            )
            .bind(task_id)
            .execute(&self.pool)
            .await?;
            Ok(res.rows_affected() == 1)
        })
    }
}

pub async fn count_callback_tx(
    conn: &mut PgConnection,
    attempt: &CallbackAttempt,
) -> Result<bool, sqlx::Error> {
    let counted: Option<i32> = if attempt.task_id.is_empty() {
        sqlx::query_scalar(
            "UPDATE olp.a2a_task_admissions SET callback_attempts=callback_attempts+1
             WHERE dispatch_id=$1::uuid AND callback_attempts<$2 RETURNING callback_attempts",
        )
        .bind(&attempt.dispatch_id)
        .bind(attempt.limit)
        .fetch_optional(&mut *conn)
        .await?
    } else {
        sqlx::query_scalar(
            "UPDATE olp.a2a_tasks SET continuations=continuations+1,callback_attempts=callback_attempts+1
             WHERE id=$1::uuid AND state='active' AND deadline_at>now() AND continuations<$2 RETURNING continuations",
        )
        .bind(&attempt.task_id)
        .bind(attempt.limit)
        .fetch_optional(&mut *conn)
        .await?
    };
    if counted.is_none() {
        return Ok(false);
    }
    sqlx::query(
        "INSERT INTO olp.a2a_task_callback_accounting(dispatch_id,kind,accounting_id)
         VALUES($1::uuid,$2,$3::uuid) ON CONFLICT(dispatch_id,kind,accounting_id) DO NOTHING",
    )
    .bind(&attempt.dispatch_id)
    .bind(&attempt.kind)
    .bind(&attempt.accounting_id)
    .execute(conn)
    .await?;
    Ok(true)
}

pub(crate) async fn finish_rate(leases: &[Lease], dispatched: bool) {
    for lease in leases {
        if dispatched {
            let _ = lease.settle(None).await;
        } else {
            let _ = lease.refund().await;
        }
    }
}

pub(crate) const fn map_task_limits(err: &LimitsError) -> TaskError {
    match err {
        LimitsError::Exceeded(_) => TaskError::RateLimit,
        LimitsError::Conflict | LimitsError::State => TaskError::Conflict,
        _ => TaskError::Authority,
    }
}
