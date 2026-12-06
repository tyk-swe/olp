use std::sync::Arc;

use axum::extract::RawQuery;
use olp_access::{
    AccessError, AuthPrincipal, CursorPage, PageCursor, ProjectAccess, Reply, query_param,
};
use olp_domain::authority::valid_end_user_identifier;
use olp_domain::ids;
use olp_domain::problem::Problem;
use olp_limits::ledger::key_budget_sql;
use olp_platform::secrets::digest_end_user;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use sqlx::{AssertSqlSafe, PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::state::IdentityState;
use crate::workload::{Mapping, workload_policy};

const WORKLOAD_KEY_NAMESPACE: Uuid = Uuid::from_bytes([
    0xf6, 0xf6, 0x7f, 0x12, 0xd0, 0x53, 0x5d, 0x5a, 0x80, 0x73, 0x0b, 0x0b, 0x95, 0xeb, 0x61, 0xce,
]);

const KEY_FIELDS: &str = "\
'run_limits',k.policy->'run_limits',\
'allowed_toolsets',COALESCE(NULLIF(k.policy->'allowed_toolsets','null'::jsonb),'[]'::jsonb),\
'allowed_agents',COALESCE(NULLIF(k.policy->'allowed_agents','null'::jsonb),'[]'::jsonb),\
'workload_issuer_id',k.workload_issuer_id,\
'workload_digest',k.workload_digest,\
'workload_mapping',k.workload_mapping,\
'rotation_interval_days',k.policy->'rotation_interval_days',\
'rotation_due_at',CASE WHEN k.policy->>'rotation_interval_days' IS NOT NULL \
  THEN COALESCE(k.rotated_at,k.created_at)+make_interval(secs=>86400.0*(k.policy->>'rotation_interval_days')::int) END,\
'id',k.id,'lookup_id',k.lookup_id,'name',k.name,'project_id',k.project_id,'project_name',pr.name,\
'budget_group_id',k.budget_group_id,'created_by',k.created_by,'created_by_email',u.email,\
'etag',k.etag,'created_at',k.created_at,'expires_at',k.expires_at,'revoked_at',k.revoked_at,\
'paused_at',k.paused_at,'rotated_at',k.rotated_at,'scopes',k.policy->'scopes',\
'allowed_routes',k.policy->'allowed_routes',\
'regional_limits',COALESCE(NULLIF(k.policy->'regional_limits','null'::jsonb),'{}'::jsonb),\
'limit_template',k.policy->'limit_template',\
'route_limits',COALESCE(NULLIF(k.policy->'route_limits','null'::jsonb),'{}'::jsonb),\
'allowed_route_groups',COALESCE(NULLIF(k.policy->'allowed_route_groups','null'::jsonb),'[]'::jsonb),\
'allowed_cidrs',COALESCE(NULLIF(k.policy->'allowed_cidrs','null'::jsonb),'[]'::jsonb),\
'requests_per_minute',k.policy->'requests_per_minute',\
'tokens_per_minute',k.policy->'tokens_per_minute',\
'max_concurrency',k.policy->'max_concurrency',\
'allowed_attribution_keys',COALESCE(NULLIF(k.policy->'allowed_attribution_keys','null'::jsonb),'[]'::jsonb),\
'allow_provider_state',COALESCE(k.policy->'allow_provider_state','false'::jsonb),\
'forbid_response_cache',COALESCE(k.policy->'forbid_response_cache','false'::jsonb),\
'response_metadata',COALESCE(k.policy->'response_metadata','false'::jsonb),\
'required_attribution_keys',COALESCE(NULLIF(k.policy->'required_attribution_keys','null'::jsonb),'[]'::jsonb),\
'attribution_defaults',COALESCE(NULLIF(k.policy->'attribution_defaults','null'::jsonb),'{}'::jsonb),\
'end_user_policy',k.policy->'end_user_policy',\
'end_user_source',k.policy->'end_user_source',\
'priority',k.policy->'priority',\
'max_priority',k.policy->'max_priority',\
'effective_limits',k.effective_limits,\
'cost_basis',COALESCE(k.policy->>'cost_basis','cost')";

const KEY_FROM: &str = " FROM olp.api_keys_with_limits k \
    JOIN olp.users u ON u.id = k.created_by \
    LEFT JOIN olp.projects pr ON pr.id = k.project_id";

const OVERLAP_ERROR_AT: &str =
    "GREATEST(o.last_recording_error_at, ($2::jsonb->>o.lookup_id)::timestamptz)";

fn overlap_detail_fields() -> String {
    format!(
        ",'last_observed_use',o.last_observed_use,\
         'last_recording_error_at',{OVERLAP_ERROR_AT},\
         'observation_status',CASE WHEN {OVERLAP_ERROR_AT} IS NULL THEN 'ok' ELSE 'degraded' END"
    )
}

fn key_overlaps_sql(detail_fields: &str) -> String {
    format!(
        ",'active_overlaps',COALESCE((SELECT jsonb_agg(jsonb_build_object(\
         'lookup_id',o.lookup_id,'expires_at',LEAST(o.expires_at,k.expires_at){detail_fields}) \
         ORDER BY o.expires_at) \
         FROM olp.api_key_overlaps o \
         WHERE o.api_key_id = k.id AND LEAST(o.expires_at, k.expires_at) > now() \
           AND k.revoked_at IS NULL),'[]'::jsonb)"
    )
}

fn key_json_sql(limits_enforced: bool, overlap_fields: &str) -> String {
    let enforcement = if limits_enforced { "true" } else { "false" };
    let budget = key_budget_sql("k");
    let overlaps = key_overlaps_sql(overlap_fields);
    format!(
        "jsonb_build_object({KEY_FIELDS}{overlaps},\
         'budget',olp.budget_allowances(k.id,k.effective_limits,\
         jsonb_set(jsonb_set(jsonb_set({budget}||jsonb_build_object('enforcement_active',{enforcement}),\
         '{{daily,limit}}',COALESCE(k.policy->'daily_cost_limit','null'::jsonb)),\
         '{{monthly,limit}}',COALESCE(k.policy->'monthly_cost_limit','null'::jsonb)),\
         '{{weekly,limit}}',COALESCE(k.policy->'weekly_cost_limit','null'::jsonb))))"
    )
}

pub async fn list_api_keys(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
    RawQuery(raw_query): RawQuery,
) -> Result<Reply<CursorPage<Value>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let issuer: Option<Uuid> = match query_param(raw_query.as_deref(), "created_by") {
        Some(raw) if !raw.is_empty() => {
            let parsed = ids::parse(&raw)?;
            Some(
                Uuid::parse_str(&parsed)
                    .map_err(|_| Problem::invalid("id", "Use a valid UUID."))?,
            )
        }
        _ => None,
    };
    let project_uuids: Vec<Uuid> = principal
        .project_ids()
        .iter()
        .filter_map(|id| Uuid::parse_str(id).ok())
        .collect();
    let sql = format!(
        "SELECT {}{KEY_FROM} \
         WHERE k.id < $1 AND ($2::uuid IS NULL OR k.created_by = $2) \
           AND ($3 OR k.project_id = ANY($4::uuid[])) \
         ORDER BY k.id DESC LIMIT $5",
        key_json_sql(state.access().limits_enforced(), "")
    );
    let rows: Vec<Value> = sqlx::query_scalar(AssertSqlSafe(sql))
        .bind(before)
        .bind(issuer)
        .bind(principal.all_projects)
        .bind(&project_uuids)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    Ok(Reply::ok(CursorPage::from_rows(rows, cursor.limit, |v| {
        v.get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned()
    })))
}

pub async fn get_api_key(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: String,
) -> Result<Reply<Value>, AccessError> {
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let failures = serde_json::to_value(state.overlaps().pending_failures(&id))
        .map_err(|_| AccessError::Unexpected("overlap_failures_encode_failed"))?;
    let sql = format!(
        "SELECT {}, k.etag::text, k.project_id::text{KEY_FROM} WHERE k.id = $1",
        key_json_sql(state.access().limits_enforced(), &overlap_detail_fields())
    );
    let (data, etag, project_id): (Value, String, Option<String>) =
        sqlx::query_as(AssertSqlSafe(sql))
            .bind(uuid)
            .bind(failures)
            .fetch_one(state.access().pool())
            .await?;
    principal.require_project(project_id.as_deref(), ProjectAccess::View)?;
    Ok(Reply::detail(data, etag))
}

#[derive(Deserialize)]
pub struct EndUserLookupInput {
    #[serde(default)]
    pub identifier: String,
}

#[derive(Serialize)]
pub struct EndUserLookupReply {
    pub end_user_digest: String,
}

pub async fn lookup_end_user(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    id: String,
    input: EndUserLookupInput,
) -> Result<Reply<EndUserLookupReply>, AccessError> {
    let uuid = Uuid::parse_str(&id).map_err(|_| Problem::not_found())?;
    let project_id: Option<String> =
        sqlx::query_scalar("SELECT project_id::text FROM olp.api_keys WHERE id = $1")
            .bind(uuid)
            .fetch_one(state.access().pool())
            .await?;
    principal.require_project(project_id.as_deref(), ProjectAccess::View)?;
    if !valid_end_user_identifier(&input.identifier) {
        return Err(Problem::invalid(
            "identifier",
            "Provide an end-user machine token of 1\u{2013}128 characters.",
        )
        .into());
    }
    let digest = digest_end_user(
        state.access().auth_key(),
        project_id.as_deref(),
        &input.identifier,
    );
    Ok(Reply::ok(EndUserLookupReply {
        end_user_digest: digest,
    }))
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StoredKeySummary {
    pub name: String,
    pub project_id: Option<String>,
    pub revoked: bool,
    pub expired: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NamedKey {
    pub id: String,
    pub expired: bool,
}

pub async fn read_api_key<'e, E>(
    executor: E,
    id: &str,
) -> Result<Option<StoredKeySummary>, AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let row: Option<(String, Option<String>, bool, bool)> = sqlx::query_as(
        "SELECT name, project_id::text, revoked_at IS NOT NULL, \
                expires_at IS NOT NULL AND expires_at <= now() \
         FROM olp.api_keys WHERE id = $1",
    )
    .bind(uuid)
    .fetch_optional(executor)
    .await?;
    Ok(
        row.map(|(name, project_id, revoked, expired)| StoredKeySummary {
            name,
            project_id,
            revoked,
            expired,
        }),
    )
}

pub async fn read_keys_named<'e, E>(
    executor: E,
    project_id: Option<&str>,
    name: &str,
) -> Result<Vec<NamedKey>, AccessError>
where
    E: PgExecutor<'e>,
{
    let project_uuid = project_id
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    let rows: Vec<(String, bool)> = sqlx::query_as(
        "SELECT id::text, expires_at IS NOT NULL AND expires_at <= now() \
         FROM olp.api_keys \
         WHERE project_id IS NOT DISTINCT FROM $1::uuid AND name = $2 AND revoked_at IS NULL",
    )
    .bind(project_uuid)
    .bind(name)
    .fetch_all(executor)
    .await?;
    Ok(rows
        .into_iter()
        .map(|(id, expired)| NamedKey { id, expired })
        .collect())
}

pub async fn project_key_usable<'e, E>(
    executor: E,
    key_id: &str,
    project_id: &str,
    created_by: Option<&str>,
) -> Result<bool, AccessError>
where
    E: PgExecutor<'e>,
{
    let key_uuid = Uuid::parse_str(key_id).map_err(|_| Problem::not_found())?;
    let project_uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
    let creator_uuid = created_by
        .map(Uuid::parse_str)
        .transpose()
        .map_err(|_| Problem::not_found())?;
    let usable: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM olp.api_keys \
         WHERE id = $1 AND project_id = $2 AND revoked_at IS NULL \
           AND ($3::uuid IS NULL OR created_by = $3))",
    )
    .bind(key_uuid)
    .bind(project_uuid)
    .bind(creator_uuid)
    .fetch_one(executor)
    .await?;
    Ok(usable)
}

pub struct WorkloadSubject {
    pub issuer_id: String,
    pub created_by: String,
    pub digest: String,
    pub mapping: Mapping,
}

pub async fn enroll_workload_key(
    tx: &mut Transaction<'_, Postgres>,
    subject: &WorkloadSubject,
) -> Result<(), AccessError> {
    let id = uuid_v5(WORKLOAD_KEY_NAMESPACE, subject.digest.as_bytes());
    let prefix_32: String = subject.digest.chars().take(32).collect();
    let prefix_12: String = subject.digest.chars().take(12).collect();
    let lookup = format!("wi_{prefix_32}");
    let policy = serde_json::to_value(workload_policy(&subject.mapping))
        .map_err(|_| AccessError::Unexpected("policy_encode_failed"))?;
    let created_by = Uuid::parse_str(&subject.created_by).map_err(|_| Problem::not_found())?;
    let project_id =
        Uuid::parse_str(&subject.mapping.project_id).map_err(|_| Problem::not_found())?;
    let issuer_id = Uuid::parse_str(&subject.issuer_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "INSERT INTO olp.api_keys(\
             id, lookup_id, digest, name, created_by, policy, etag, project_id, \
             workload_issuer_id, workload_digest, workload_mapping\
         ) VALUES($1, $2, $3, $4, $5, $6, $1, $7, $8, $9, $10) \
         ON CONFLICT(workload_digest) WHERE workload_digest IS NOT NULL DO NOTHING",
    )
    .bind(id)
    .bind(&lookup)
    .bind([0_u8; 32].as_slice())
    .bind(format!("Workload {prefix_12}"))
    .bind(created_by)
    .bind(policy)
    .bind(project_id)
    .bind(issuer_id)
    .bind(&subject.digest)
    .bind(&subject.mapping.name)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn set_etag(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    etag: &str,
) -> Result<(), AccessError> {
    let key_uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let etag_uuid = Uuid::parse_str(etag).map_err(|_| Problem::not_found())?;
    sqlx::query("UPDATE olp.api_keys SET etag = $2 WHERE id = $1")
        .bind(key_uuid)
        .bind(etag_uuid)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub fn workload_key_id(digest: &str) -> Uuid {
    uuid_v5(WORKLOAD_KEY_NAMESPACE, digest.as_bytes())
}

fn uuid_v5(namespace: Uuid, name: &[u8]) -> Uuid {
    let mut input = Vec::with_capacity(16 + name.len());
    input.extend_from_slice(namespace.as_bytes());
    input.extend_from_slice(name);
    let digest = sha1_digest(&input);
    let mut bytes = [0_u8; 16];
    bytes.copy_from_slice(&digest[..16]);
    bytes[6] = (bytes[6] & 0x0f) | 0x50;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    Uuid::from_bytes(bytes)
}

fn sha1_digest(data: &[u8]) -> [u8; 20] {
    let mut state = [
        0x6745_2301_u32,
        0xefcd_ab89_u32,
        0x98ba_dcfe_u32,
        0x1032_5476_u32,
        0xc3d2_e1f0_u32,
    ];
    let bit_len = (data.len() as u64).wrapping_mul(8);
    let mut padded = Vec::with_capacity(data.len() + 72);
    padded.extend_from_slice(data);
    padded.push(0x80);
    while padded.len() % 64 != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());
    let (blocks, _) = padded.as_chunks::<64>();
    for chunk in blocks {
        sha1_compress(&mut state, chunk);
    }
    let mut out = [0_u8; 20];
    for (idx, word) in state.iter().enumerate() {
        out[idx * 4..(idx + 1) * 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

fn sha1_compress(state: &mut [u32; 5], block: &[u8; 64]) {
    let mut schedule = [0_u32; 80];
    let (word_bytes, _) = block.as_chunks::<4>();
    for (idx, word) in word_bytes.iter().enumerate() {
        schedule[idx] = u32::from_be_bytes(*word);
    }
    for idx in 16..80 {
        schedule[idx] =
            (schedule[idx - 3] ^ schedule[idx - 8] ^ schedule[idx - 14] ^ schedule[idx - 16])
                .rotate_left(1);
    }
    let [mut h0, mut h1, mut h2, mut h3, mut h4] = *state;
    for (idx, &word) in schedule.iter().enumerate() {
        let (mix, constant) = match idx {
            0..=19 => ((h1 & h2) | ((!h1) & h3), 0x5a82_7999_u32),
            20..=39 => (h1 ^ h2 ^ h3, 0x6ed9_eba1_u32),
            40..=59 => ((h1 & h2) | (h1 & h3) | (h2 & h3), 0x8f1b_bcdc_u32),
            _ => (h1 ^ h2 ^ h3, 0xca62_c1d6_u32),
        };
        let temp = h0
            .rotate_left(5)
            .wrapping_add(mix)
            .wrapping_add(h4)
            .wrapping_add(constant)
            .wrapping_add(word);
        h4 = h3;
        h3 = h2;
        h2 = h1.rotate_left(30);
        h1 = h0;
        h0 = temp;
    }
    state[0] = state[0].wrapping_add(h0);
    state[1] = state[1].wrapping_add(h1);
    state[2] = state[2].wrapping_add(h2);
    state[3] = state[3].wrapping_add(h3);
    state[4] = state[4].wrapping_add(h4);
}
