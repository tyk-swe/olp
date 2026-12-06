use std::collections::{HashMap, HashSet};

use chrono::{DateTime, Utc};
use olp_domain::authority::SecretOverlap;
use sqlx::{Postgres, Row, Transaction};

use crate::authority::{AgentResourceAuthority, AuthorityState, KeyRecord, McpToolAuthority};
use crate::error::RuntimeError;

pub(crate) async fn load_key_overlaps(
    tx: &mut Transaction<'_, Postgres>,
    state: &mut AuthorityState,
) -> Result<(), RuntimeError> {
    let rows = sqlx::query(
        "SELECT api_key_id::text AS key_id, lookup_id, digest, expires_at \
         FROM olp.api_key_overlaps WHERE expires_at > now()",
    )
    .fetch_all(&mut **tx)
    .await?;
    if rows.is_empty() {
        return Ok(());
    }
    let by_id: HashMap<String, KeyRecord> = state
        .keys
        .values()
        .map(|r| (r.authority.id.clone(), r.clone()))
        .collect();
    for row in rows {
        let key_id: String = row.try_get("key_id")?;
        let lookup: String = row.try_get("lookup_id")?;
        let digest: Vec<u8> = row.try_get("digest")?;
        let expires_at: DateTime<Utc> = row.try_get("expires_at")?;
        if let Some(base) = by_id.get(&key_id) {
            let mut overlap = base.clone();
            overlap.digest = digest;
            overlap.expires_at = Some(expires_at);
            overlap.authority.secret_overlap = Some(SecretOverlap {
                lookup_id: lookup.clone(),
                expires_at,
            });
            state.keys.insert(lookup, overlap);
        }
    }
    Ok(())
}

pub(crate) async fn load_agent_resource_authority(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<HashMap<String, AgentResourceAuthority>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT publication_id::text AS pub_id, project_id::text AS proj_id, kind, id::text AS rev_id \
         FROM olp.live_agent_publication_revisions",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut out: HashMap<String, AgentResourceAuthority> = HashMap::new();
    for row in rows {
        let pub_id: String = row.try_get("pub_id")?;
        let project_id: String = row.try_get("proj_id")?;
        let kind: String = row.try_get("kind")?;
        let rev_id: String = row.try_get("rev_id")?;
        out.entry(pub_id)
            .or_insert_with(|| AgentResourceAuthority {
                project_id,
                kind,
                revisions: HashSet::new(),
            })
            .revisions
            .insert(rev_id);
    }
    Ok(out)
}

pub(crate) async fn load_mcp_tool_authority(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<HashMap<String, McpToolAuthority>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT p.id::text AS pub_id, v.id::text AS rev_id, v.project_id::text AS proj_id, \
                COALESCE((SELECT jsonb_object_agg(s.id::text, s.latest_revision_id::text) \
                          FROM jsonb_array_elements(v.definition->'toolset'->'tools') t \
                          JOIN olp.mcp_servers s ON s.id = (t->>'server_id')::uuid \
                          WHERE s.enabled AND s.retired_at IS NULL AND s.project_id = v.project_id \
                            AND s.latest_revision_id = (t->>'revision_id')::uuid), '{}'::jsonb)::text AS servers \
         FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id = v.publication_id \
         WHERE NOT p.retired AND v.kind = 'toolset'",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut out = HashMap::with_capacity(rows.len());
    for row in rows {
        let rev_id: String = row.try_get("rev_id")?;
        let servers_raw: String = row.try_get("servers")?;
        let servers: HashMap<String, String> = serde_json::from_str(&servers_raw)?;
        out.insert(
            rev_id.clone(),
            McpToolAuthority {
                publication_id: row.try_get("pub_id")?,
                revision_id: rev_id,
                project_id: row.try_get("proj_id")?,
                servers,
            },
        );
    }
    Ok(out)
}
