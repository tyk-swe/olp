use std::collections::{BTreeMap, HashMap};

use chrono::{DateTime, Utc};
use olp_domain::agent::{Draft as AgentDraft, Revision as AgentRevision, validate_revisions};
use olp_domain::code::Route as CodeRoute;
use olp_domain::ids::new_uuid_v7;
use olp_limits::ledger::replace_supply_budgets;
use olp_platform::database::{next_release_sequence, notify_runtime_change};
use olp_routing::{
    Commitment, Configuration, Generation, McpDelegation, McpOAuth, McpServer, McpStdioBinding,
    McpTool, McpTransport, Policy, Provider, ProviderRevision, RouteRevision, Snapshot,
    decode_provider_revision, decode_route_revision,
};
use serde::{Deserialize, Serialize};
use sqlx::{Postgres, Row, Transaction};

use crate::error::RuntimeError;
use crate::publish_guardrails::read_guardrail_registry;
use crate::snapshot::supply_budgets;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Published {
    pub id: String,
    pub sequence: i64,
}

pub async fn publish(
    tx: &mut Transaction<'_, Postgres>,
    actor: &str,
) -> Result<Published, RuntimeError> {
    sqlx::query("SELECT olp.publish_commitments(clock_timestamp())")
        .execute(&mut **tx)
        .await?;
    let mut snapshot = read_snapshot(tx).await?;
    let sequence = next_release_sequence(tx).await?;
    let now = Utc::now();
    snapshot.generation = Generation {
        id: new_uuid_v7(),
        ordinal: sequence,
        activated_at: Some(now),
    };
    snapshot
        .compile()
        .map_err(|e| RuntimeError::ReleaseRejected(e.to_string()))?;
    let budgets = supply_budgets(&snapshot);
    replace_supply_budgets(tx, &budgets).await?;
    let digest = snapshot.digest()?;
    let encoded = serde_json::to_vec(&snapshot)?;
    let published = Published {
        id: snapshot.generation.id.clone(),
        sequence,
    };
    sqlx::query(
        "INSERT INTO olp.runtime_releases(id, sequence, sha256, snapshot, created_by, created_at, published_at) \
         VALUES($1::uuid, $2, $3, $4::jsonb, $5::uuid, $6, $6)",
    )
    .bind(&published.id)
    .bind(sequence)
    .bind(&digest)
    .bind(String::from_utf8_lossy(&encoded).as_ref())
    .bind(actor)
    .bind(now)
    .execute(&mut **tx)
    .await?;
    notify_runtime_change(tx).await?;
    Ok(published)
}

pub async fn read_snapshot(tx: &mut Transaction<'_, Postgres>) -> Result<Snapshot, RuntimeError> {
    let mut snapshot = Snapshot::default();
    read_snapshot_providers(tx, &mut snapshot).await?;
    read_snapshot_routes(tx, &mut snapshot).await?;
    read_snapshot_policies(tx, &mut snapshot).await?;
    snapshot.agent_publications = read_agent_publications(tx).await?;
    snapshot.mcp_servers = read_mcp_servers(tx).await?;
    snapshot.guardrails = read_guardrail_registry(tx).await?;
    read_code_mode(tx, &mut snapshot).await?;
    Ok(snapshot)
}

async fn read_snapshot_providers(
    tx: &mut Transaction<'_, Postgres>,
    snapshot: &mut Snapshot,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT p.id::text AS id, p.state, r.id::text AS rev_id, r.name, \
                r.configuration::text AS configuration, r.models::text AS models, \
                r.slots::text AS slots, p.project_id::text AS project_id, \
                (SELECT pl.manifest::text FROM olp.plugins pl \
                 WHERE r.configuration->>'kind' = 'plugin' \
                 AND pl.digest = r.configuration->>'profile_revision') AS plugin \
         FROM olp.providers p JOIN olp.provider_revisions r ON r.id = p.active_revision_id \
         WHERE p.state IN ('active', 'disabled')",
    )
    .fetch_all(&mut **tx)
    .await?;

    for row in rows {
        let rev = ProviderRevision {
            id: row.try_get("id")?,
            revision_id: row.try_get("rev_id")?,
            name: row.try_get("name")?,
            state: row.try_get("state")?,
            project_id: row.try_get("project_id")?,
            configuration: row.try_get::<String, _>("configuration")?.into_bytes(),
            models: row.try_get::<String, _>("models")?.into_bytes(),
            slots: row.try_get::<String, _>("slots")?.into_bytes(),
            installed_plugin: row
                .try_get::<Option<String>, _>("plugin")?
                .map(String::into_bytes),
        };
        let mut provider = decode_provider_revision(&rev)?;
        provider.limits = provider
            .limits
            .as_ref()
            .and_then(|l| l.configured().cloned());
        provider.commitment = None;
        snapshot.providers.insert(provider.id.clone(), provider);
    }

    let c_rows = sqlx::query(
        "SELECT provider_id::text AS pid, id::text AS cid, amount::text AS amount, period, \
                effective_at, ends_at \
         FROM olp.commitment_schedules \
         WHERE ends_at IS NULL OR ends_at > clock_timestamp() \
         ORDER BY effective_at",
    )
    .fetch_all(&mut **tx)
    .await?;
    let now = Utc::now();
    for row in c_rows {
        let pid: String = row.try_get("pid")?;
        let commitment = Commitment {
            id: row.try_get("cid")?,
            amount: row.try_get("amount")?,
            period: row.try_get("period")?,
            effective_at: row.try_get("effective_at")?,
            ends_at: row.try_get("ends_at")?,
        };
        snapshot
            .commitments
            .entry(pid.clone())
            .or_default()
            .push(commitment.clone());
        if let Some(provider) = snapshot.providers.get_mut(&pid) {
            if commitment.effective_at.is_some_and(|eff| eff > now) {
                provider.pending_commitment = Some(commitment);
            } else {
                provider.commitment = Some(commitment);
            }
        }
    }
    Ok(())
}

async fn read_snapshot_routes(
    tx: &mut Transaction<'_, Postgres>,
    snapshot: &mut Snapshot,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT r.id::text AS id, r.slug, v.id::text AS rev_id, v.revision, \
                v.operations::text AS operations, v.overall_timeout_ms, v.max_attempts, \
                v.targets::text AS targets, v.activated_at, \
                v.routing_policy::text AS routing_policy, r.project_id::text AS project_id, \
                COALESCE(v.fidelity::text, '') AS fidelity, \
                COALESCE(v.behavior::text, '') AS behavior \
         FROM olp.routes r JOIN olp.route_revisions v ON v.id = r.latest_revision_id \
         WHERE r.state = 'active'",
    )
    .fetch_all(&mut **tx)
    .await?;

    for row in rows {
        let rev = RouteRevision {
            id: row.try_get("id")?,
            slug: row.try_get("slug")?,
            revision_id: row.try_get("rev_id")?,
            revision: row.try_get("revision")?,
            overall_timeout: row.try_get("overall_timeout_ms")?,
            max_attempts: row.try_get("max_attempts")?,
            published_at: row.try_get::<DateTime<Utc>, _>("activated_at")?,
            project_id: row.try_get("project_id")?,
            operations: row.try_get::<String, _>("operations")?.into_bytes(),
            targets: row.try_get::<String, _>("targets")?.into_bytes(),
            policy: row
                .try_get::<Option<String>, _>("routing_policy")?
                .map(String::into_bytes),
            fidelity: row.try_get::<String, _>("fidelity")?.into_bytes(),
            behavior: row.try_get::<String, _>("behavior")?.into_bytes(),
        };
        let route = decode_route_revision(&rev)?;
        snapshot.routes.insert(route.slug.clone(), route);
    }
    Ok(())
}

async fn read_snapshot_policies(
    tx: &mut Transaction<'_, Postgres>,
    snapshot: &mut Snapshot,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT scope, scope_id::text AS scope_id, policy::text AS policy \
         FROM olp.routing_policies WHERE scope IN ('installation', 'api-key')",
    )
    .fetch_all(&mut **tx)
    .await?;
    for row in rows {
        let scope: String = row.try_get("scope")?;
        let scope_id: Option<String> = row.try_get("scope_id")?;
        let raw: String = row.try_get("policy")?;
        let policy: Policy = serde_json::from_str(&raw)?;
        if scope == "installation" {
            snapshot.installation_policy = Some(policy);
        } else if let Some(id) = scope_id {
            snapshot.key_policies.insert(id, policy);
        }
    }
    Ok(())
}

async fn read_agent_publications(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<Vec<AgentRevision>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT v.id::text AS id, v.publication_id::text AS pub_id, v.project_id::text AS proj_id, \
                v.kind, v.digest, v.definition::text AS definition, \
                COALESCE(p.latest_revision_id = v.id, false) AS is_current, \
                COALESCE((SELECT array_agg(label ORDER BY label) FROM olp.prompt_labels \
                          WHERE publication_id = p.id AND revision_id = v.id), '{}'::text[]) AS labels \
         FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id = v.publication_id \
         WHERE NOT p.retired ORDER BY v.id LIMIT 8193",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        let raw_def: String = row.try_get("definition")?;
        let definition: AgentDraft = serde_json::from_str(&raw_def)?;
        out.push(AgentRevision {
            id: row.try_get("id")?,
            publication_id: row.try_get("pub_id")?,
            project_id: row.try_get("proj_id")?,
            kind: row.try_get("kind")?,
            digest: row.try_get("digest")?,
            definition,
            current: row.try_get("is_current")?,
            labels: row.try_get("labels")?,
        });
    }
    validate_revisions(&out).map_err(RuntimeError::invalid)?;
    Ok(out)
}

async fn read_mcp_servers(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<Vec<McpServer>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT s.id::text AS id, s.project_id::text AS proj_id, v.id::text AS rev_id, \
                v.endpoint, s.transport, v.protocol_version, v.digest, \
                s.credential_id::text AS cred_id, v.tools::text AS tools, \
                v.unit_price::text AS unit_price, COALESCE(v.tool_prices::text, '{}') AS tool_prices, \
                s.calls_per_minute, s.max_concurrency, s.per_key_calls_per_minute, s.per_key_max_concurrency, \
                v.oauth::text AS oauth, v.delegation::text AS delegation, v.stdio::text AS stdio \
         FROM olp.mcp_servers s JOIN olp.mcp_server_revisions v ON v.id = s.latest_revision_id \
         WHERE s.enabled AND s.retired_at IS NULL ORDER BY s.id LIMIT 129",
    )
    .fetch_all(&mut **tx)
    .await?;
    if rows.len() > 128 {
        return Err(RuntimeError::invalid(
            "too many MCP servers for one release",
        ));
    }
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        let transport_raw: String = row.try_get("transport")?;
        let transport = match transport_raw.as_str() {
            "stdio" => McpTransport::Stdio,
            _ => McpTransport::StreamableHttp,
        };
        let tools_raw: String = row.try_get("tools")?;
        let tools: Vec<McpTool> = serde_json::from_str(&tools_raw)?;
        let prices_raw: String = row.try_get("tool_prices")?;
        let tool_prices: BTreeMap<String, String> = serde_json::from_str(&prices_raw)?;
        let oauth: Option<McpOAuth> = row
            .try_get::<Option<String>, _>("oauth")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        let delegation: Option<McpDelegation> = row
            .try_get::<Option<String>, _>("delegation")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        let stdio: Option<McpStdioBinding> = row
            .try_get::<Option<String>, _>("stdio")?
            .map(|s| serde_json::from_str(&s))
            .transpose()?;
        out.push(McpServer {
            delegation,
            stdio,
            oauth,
            id: row.try_get("id")?,
            project_id: row.try_get("proj_id")?,
            revision_id: row.try_get("rev_id")?,
            endpoint: row.try_get("endpoint")?,
            transport,
            protocol_version: row.try_get("protocol_version")?,
            digest: row.try_get("digest")?,
            credential_id: row.try_get("cred_id")?,
            unit_price: row.try_get("unit_price")?,
            tool_prices,
            calls_per_minute: row.try_get("calls_per_minute")?,
            max_concurrency: row.try_get("max_concurrency")?,
            per_key_calls_per_minute: row.try_get("per_key_calls_per_minute")?,
            per_key_max_concurrency: row.try_get("per_key_max_concurrency")?,
            tools,
        });
    }
    Ok(out)
}

async fn read_code_mode(
    tx: &mut Transaction<'_, Postgres>,
    snapshot: &mut Snapshot,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT r.slug, v.document::text AS document, v.connections::text AS connections, \
                v.paid_connections::text AS paid_connections \
         FROM olp.code_routes r JOIN olp.code_route_revisions v ON v.id = r.latest_revision_id \
         ORDER BY r.slug",
    )
    .fetch_all(&mut **tx)
    .await?;
    for row in rows {
        let slug: String = row.try_get("slug")?;
        let doc_raw: String = row.try_get("document")?;
        let conns_raw: String = row.try_get("connections")?;
        let paid_raw: String = row.try_get("paid_connections")?;
        let route: CodeRoute = serde_json::from_str(&doc_raw)?;
        let rev_id = route.revision_id.clone();
        snapshot.code_routes.insert(slug, route);
        let paid: HashMap<String, Provider> = serde_json::from_str(&paid_raw)?;
        for (id, provider) in paid {
            snapshot
                .code_paid_connections
                .insert(format!("{rev_id}:{id}"), provider);
        }
        let connections: HashMap<String, Configuration> = serde_json::from_str(&conns_raw)?;
        for (id, cfg) in connections {
            snapshot
                .code_connections
                .insert(format!("{rev_id}:{id}"), cfg);
        }
    }
    Ok(())
}
