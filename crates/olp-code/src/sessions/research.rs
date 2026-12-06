use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::authority::Authority;
use olp_domain::code::{Allowance, AllowanceEvidence, Refusal, Route};
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_routing::{CodeTransport, Configuration};
use sqlx::{AssertSqlSafe, Executor, Postgres, Row};

use crate::contract::{Account, Operation, ResearchSessionBinding};
use crate::plans::ZAI_PROFILE;
use crate::sessions::allowance::{DueAccount, READ_FRESH_FOR};
use crate::sessions::authority::{AuthorityOperation, code_authority_document};
use crate::sessions::{Admission, SessionError, Store};

const FRESH_ACTIVE_WINDOW_SQL: &str = "EXISTS(SELECT 1 \
FROM jsonb_array_elements(CASE WHEN jsonb_typeof(a.allowance->'windows')='array' THEN a.allowance->'windows' ELSE '[]'::jsonb END) w \
WHERE w->>'evidence'='active' \
AND CASE WHEN w->>'observed_at' ~ '^\\d{4}-\\d{2}-\\d{2}T' THEN (w->>'observed_at')::timestamptz > $1::timestamptz ELSE false END)";

pub async fn research_account<'e, E>(executor: E, route: &Route) -> Result<Account, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    research_account_inner(executor, route, true).await
}

async fn research_account_inner<'e, E>(
    executor: E,
    route: &Route,
    draft: bool,
) -> Result<Account, SessionError>
where
    E: Executor<'e, Database = Postgres>,
{
    let Some(tools) = &route.tools else {
        return Err(Refusal::new(404, "code_research_disabled").into());
    };
    let maybe_row = sqlx::query(
        "SELECT a.id::text,a.project_id::text,a.provider_id::text,a.credential_id::text,a.principal,a.name,a.enabled \
        FROM olp.code_accounts a JOIN olp.code_pool_accounts pa ON pa.account_id=a.id \
        JOIN olp.code_pools pool ON pool.id=pa.pool_id \
        JOIN olp.providers p ON p.id=a.provider_id \
        JOIN olp.provider_credentials c ON c.id=a.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id \
        WHERE a.id=$1::uuid AND pa.pool_id=$2::uuid AND pool.project_id=$3::uuid AND a.project_id=$3::uuid AND p.project_id=$3::uuid \
        AND a.enabled AND p.state<>'disabled' AND c.provider_id=a.provider_id AND c.principal=a.principal \
        AND c.profile_id=$4 AND c.revoked_at IS NULL AND g.lapsed_at IS NULL AND g.expires_at IS NULL AND g.refresh_token_id IS NULL \
        AND (NOT $5 OR (p.configuration->>'kind'='plugin' AND p.configuration->>'auth_mode'='grant' AND p.configuration->>'profile_id'=$4))",
    )
    .bind(&tools.account_id)
    .bind(&route.pool_id)
    .bind(&route.project_id)
    .bind(ZAI_PROFILE)
    .bind(draft)
    .fetch_optional(executor)
    .await?;
    let Some(row) = maybe_row else {
        return Err(Problem::invalid(
            "tools",
            "Choose an enabled, enrolled Z.ai global account in this project's route pool.",
        )
        .into());
    };
    Ok(Account {
        id: row.try_get(0)?,
        project_id: row.try_get(1)?,
        provider_id: row.try_get(2)?,
        credential_id: row.try_get(3)?,
        principal: row.try_get(4)?,
        name: row.try_get(5)?,
        enabled: row.try_get(6)?,
        ..Account::default()
    })
}

impl Store {
    pub async fn authorize_research(
        &self,
        route: &Route,
        key: &str,
        service: &str,
    ) -> Result<(Authority, Account), SessionError> {
        let enabled = route
            .tools
            .as_ref()
            .is_some_and(|tools| tools.enables(service));
        if !enabled {
            return Err(Refusal::new(404, "code_research_disabled").into());
        }
        let mut tx = self.pool.begin().await?;
        let input = Admission {
            initial_recovery: false,
            recovery: None,
            attribution: BTreeMap::new(),
            route: route.clone(),
            api_key_id: key.to_owned(),
            end_user_digest: String::new(),
            operation: Operation::default(),
            model_providers: None,
            model_source: None,
            model_path: String::new(),
            model_transport: CodeTransport::Http,
            providers: Vec::new(),
            bound: None,
            previous_response: String::new(),
        };
        let mut authority = Authority::default();
        code_authority_document(
            &mut tx,
            &input,
            &mut authority,
            AuthorityOperation::Research,
        )
        .await?;
        let account = match research_account_inner(&mut *tx, route, false).await {
            Ok(account) => account,
            Err(SessionError::Problem(_)) => {
                return Err(Refusal::new(403, "code_research_account_unavailable").into());
            }
            Err(err) => return Err(err),
        };
        tx.commit().await?;
        Ok((authority, account))
    }

    pub async fn research_session(
        &self,
        id: &str,
        binding: &ResearchSessionBinding,
    ) -> Result<String, SessionError> {
        if ids::parse(id).is_err() {
            return Err(Refusal::new(404, "code_research_session_invalid").into());
        }
        let upstream: Option<String> = sqlx::query_scalar(
            "UPDATE olp.code_research_sessions SET expires_at=LEAST(created_at+interval '24 hours',now()+interval '1 hour') \
            WHERE id=$1::uuid AND api_key_id=$2::uuid AND revision_id=$3::uuid AND service=$4 \
            AND account_id=$5::uuid AND credential_id=$6::uuid AND generation=$7 AND expires_at>now() \
            RETURNING upstream_id",
        )
        .bind(id)
        .bind(&binding.api_key_id)
        .bind(&binding.revision_id)
        .bind(&binding.service)
        .bind(&binding.account_id)
        .bind(&binding.credential_id)
        .bind(binding.generation)
        .fetch_optional(&self.pool)
        .await?;
        upstream.ok_or_else(|| Refusal::new(404, "code_research_session_invalid").into())
    }

    pub async fn create_research_session(
        &self,
        binding: &ResearchSessionBinding,
        upstream: &str,
    ) -> Result<String, SessionError> {
        let mut tx = self.pool.begin().await?;
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended('code_research_sessions',0))")
            .execute(&mut *tx)
            .await?;
        let route_id: Option<String> = sqlx::query_scalar(
            "SELECT r.id::text FROM olp.code_routes r \
            JOIN olp.code_accounts a ON a.id=$2::uuid \
            JOIN olp.provider_credentials c ON c.id=a.credential_id \
            JOIN olp.provider_grants g ON g.credential_id=c.id \
            WHERE r.latest_revision_id=$1::uuid AND a.credential_id=$3::uuid AND g.generation=$4 \
            AND a.enabled AND c.revoked_at IS NULL AND g.lapsed_at IS NULL \
            FOR SHARE OF r,a,c,g",
        )
        .bind(&binding.revision_id)
        .bind(&binding.account_id)
        .bind(&binding.credential_id)
        .bind(binding.generation)
        .fetch_optional(&mut *tx)
        .await?;
        if route_id.is_none() {
            return Err(Refusal::new(409, "code_research_session_invalid").into());
        }
        sqlx::query("DELETE FROM olp.code_research_sessions WHERE expires_at<=now()")
            .execute(&mut *tx)
            .await?;
        sqlx::query(
            "DELETE FROM olp.code_research_sessions s USING olp.code_route_revisions old,olp.code_route_revisions current \
            WHERE s.revision_id=old.id AND current.id=$2::uuid AND old.route_id=current.route_id AND s.api_key_id=$1::uuid \
            AND (s.revision_id<>$2::uuid OR s.account_id<>$3::uuid OR s.credential_id<>$4::uuid OR s.generation<>$5)",
        )
        .bind(&binding.api_key_id)
        .bind(&binding.revision_id)
        .bind(&binding.account_id)
        .bind(&binding.credential_id)
        .bind(binding.generation)
        .execute(&mut *tx)
        .await?;
        let available: bool = sqlx::query_scalar(
            "SELECT count(*)<10000 AND count(*) FILTER(WHERE api_key_id=$1::uuid)<32 FROM olp.code_research_sessions",
        )
        .bind(&binding.api_key_id)
        .fetch_one(&mut *tx)
        .await?;
        if !available {
            return Err(Refusal::new(429, "code_research_session_limit").into());
        }
        let id = ids::new_uuid_v7();
        sqlx::query(
            "INSERT INTO olp.code_research_sessions(id,api_key_id,revision_id,service,account_id,credential_id,generation,upstream_id,expires_at) \
            VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5::uuid,$6::uuid,$7,$8,now()+interval '1 hour')",
        )
        .bind(&id)
        .bind(&binding.api_key_id)
        .bind(&binding.revision_id)
        .bind(&binding.service)
        .bind(&binding.account_id)
        .bind(&binding.credential_id)
        .bind(binding.generation)
        .bind(upstream)
        .execute(&mut *tx)
        .await?;
        tx.commit().await?;
        Ok(id)
    }

    pub async fn delete_research_session(&self, id: &str, key: &str) -> Result<(), SessionError> {
        sqlx::query(
            "DELETE FROM olp.code_research_sessions WHERE id=$1::uuid AND api_key_id=$2::uuid",
        )
        .bind(id)
        .bind(key)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn due_allowance_reads(
        &self,
        now: DateTime<Utc>,
        limit: i64,
        qualified_profile_ids: &[&str],
    ) -> Result<Vec<DueAccount>, SessionError> {
        let fresh_since = now - READ_FRESH_FOR;
        let profiles: Vec<String> = qualified_profile_ids
            .iter()
            .map(|id| (*id).to_owned())
            .collect();
        let query = format!(
            "SELECT a.id::text,a.project_id::text,a.provider_id::text,a.credential_id::text,a.principal,a.name,a.enabled,a.models,a.etag::text,a.health,a.health_observed_at,a.unavailable_until,a.allowance,a.allowance_read_requested_at,a.allowance_read_at,p.configuration \
            FROM olp.code_accounts a JOIN olp.providers p ON p.id=a.provider_id AND p.project_id=a.project_id \
            WHERE a.enabled AND p.state<>'disabled' AND p.configuration->>'kind'='plugin' AND p.configuration->>'auth_mode'='grant' AND p.configuration->>'profile_id'=ANY($3::text[]) \
            AND ((a.allowance_read_requested_at IS NOT NULL AND (a.allowance_read_at IS NULL OR a.allowance_read_requested_at>a.allowance_read_at)) \
                OR ((a.allowance_read_at IS NULL OR a.allowance_read_at<=$1::timestamptz) AND NOT {FRESH_ACTIVE_WINDOW_SQL})) \
            ORDER BY (a.allowance_read_requested_at IS NULL),a.allowance_read_requested_at,a.allowance_read_at NULLS FIRST,a.id LIMIT $2"
        );
        let rows = sqlx::query(AssertSqlSafe(query))
            .bind(fresh_since)
            .bind(limit)
            .bind(&profiles)
            .fetch_all(&self.pool)
            .await?;
        let mut out = Vec::with_capacity(rows.len());
        for row in rows {
            let models_json: serde_json::Value = row.try_get(7)?;
            let allowance_json: Option<serde_json::Value> = row.try_get(12)?;
            let config_json: serde_json::Value = row.try_get(15)?;
            let account = Account {
                id: row.try_get(0)?,
                project_id: row.try_get(1)?,
                provider_id: row.try_get(2)?,
                credential_id: row.try_get(3)?,
                principal: row.try_get(4)?,
                name: row.try_get(5)?,
                enabled: row.try_get(6)?,
                models: serde_json::from_value(models_json)?,
                etag: row.try_get(8)?,
                health: row.try_get(9)?,
                health_observed_at: row.try_get(10)?,
                unavailable_until: row.try_get(11)?,
                allowance: allowance_json
                    .map(serde_json::from_value::<Allowance>)
                    .transpose()?,
                allowance_read_requested_at: row.try_get(13)?,
                allowance_read_at: row.try_get(14)?,
                ..Account::default()
            };
            let configuration: Configuration = serde_json::from_value(config_json)?;
            out.push(DueAccount {
                account,
                configuration,
            });
        }
        Ok(out)
    }

    pub async fn complete_allowance_read(
        &self,
        account: &str,
        read_at: DateTime<Utc>,
    ) -> Result<(), SessionError> {
        sqlx::query(
            "UPDATE olp.code_accounts SET allowance_read_at=$2,\
            allowance_read_requested_at=CASE WHEN allowance_read_requested_at<=$2 THEN NULL ELSE allowance_read_requested_at END \
            WHERE id=$1::uuid",
        )
        .bind(account)
        .bind(read_at)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn invalidate_active_allowance(&self, account: &str) -> Result<(), SessionError> {
        let mut tx = self.pool.begin().await?;
        let document: Option<serde_json::Value> = sqlx::query_scalar(
            "SELECT allowance FROM olp.code_accounts WHERE id=$1::uuid FOR UPDATE",
        )
        .bind(account)
        .fetch_one(&mut *tx)
        .await?;
        let Some(doc) = document else {
            tx.commit().await?;
            return Ok(());
        };
        let current: Allowance = serde_json::from_value(doc)?;
        let windows = current
            .windows
            .into_iter()
            .filter(|window| window.evidence != AllowanceEvidence::Active)
            .collect();
        let cleared = Allowance {
            windows,
            credits: current.credits,
            remaining_tokens: current.remaining_tokens,
            remaining_requests: current.remaining_requests,
            token_observation: current.token_observation,
            request_observation: current.request_observation,
            observed_at: current.observed_at,
        };
        let encoded = serde_json::to_value(&cleared)?;
        sqlx::query("UPDATE olp.code_accounts SET allowance=$2 WHERE id=$1::uuid")
            .bind(account)
            .bind(encoded)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        Ok(())
    }
}
