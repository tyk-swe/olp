use std::collections::BTreeMap;

use olp_domain::guardrail::{OnError, Scope};
use olp_guardrails::{
    Attachment, PolicyRevision, Registry as GuardrailRegistry, Revision as GuardrailRevision,
    parse_revision,
};
use sqlx::{Postgres, Row, Transaction};

use crate::error::RuntimeError;

pub async fn read_guardrail_registry(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<Option<GuardrailRegistry>, RuntimeError> {
    let unactivated: bool = sqlx::query_scalar(
        "SELECT EXISTS( \
           SELECT 1 FROM olp.guardrail_attachments a \
             LEFT JOIN olp.guardrail_policy_revision_activations v ON v.revision_id = a.policy_revision_id \
             WHERE v.revision_id IS NULL \
           UNION ALL \
           SELECT 1 FROM olp.guardrail_draft_attachments d \
             LEFT JOIN olp.guardrail_policy_revision_activations v ON v.revision_id = d.policy_revision_id \
             WHERE v.revision_id IS NULL \
           UNION ALL \
           SELECT 1 FROM olp.guardrail_policy_revisions p \
             CROSS JOIN LATERAL jsonb_array_elements(p.entries) e \
             LEFT JOIN olp.guardrail_revision_activations a ON a.revision_id = (e->>'revision_id')::uuid \
             WHERE a.revision_id IS NULL AND ( \
               p.id IN (SELECT active_revision_id FROM olp.guardrail_policies) OR \
               p.id IN (SELECT policy_revision_id FROM olp.guardrail_attachments UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments) \
             ) \
         )",
    )
    .fetch_one(&mut **tx)
    .await?;
    if unactivated {
        return Err(RuntimeError::invalid(
            "activate referenced guardrail and policy revisions before publication",
        ));
    }

    let definitions = load_guardrail_definitions(tx).await?;
    verify_publishable_guardrails(tx, &definitions).await?;
    let policies = load_guardrail_policies(tx).await?;
    let attachments = load_guardrail_attachments(tx).await?;
    let org_rows = sqlx::query(
        "SELECT id::text AS id, organization_id::text AS org_id FROM olp.projects WHERE organization_id IS NOT NULL",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut project_organizations = BTreeMap::new();
    for row in org_rows {
        project_organizations.insert(row.try_get("id")?, row.try_get("org_id")?);
    }
    let window_raw: String = sqlx::query_scalar(
        "SELECT COALESCE((SELECT value FROM olp.settings WHERE key = 'guardrails.stream_window_bytes'), '65536')",
    )
    .fetch_one(&mut **tx)
    .await?;
    let window_bytes: usize = serde_json::from_str::<usize>(&window_raw)
        .or_else(|_| window_raw.trim().parse::<usize>())
        .unwrap_or(0);

    if definitions.is_empty() && policies.is_empty() && attachments.is_empty() {
        return Ok(None);
    }
    Ok(Some(GuardrailRegistry {
        definitions,
        policies,
        attachments,
        project_organizations,
        window_bytes,
    }))
}

async fn load_guardrail_definitions(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<BTreeMap<String, GuardrailRevision>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT v.id::text AS id, g.id::text AS gid, COALESCE(g.project_id::text, 'installation') AS pid, \
                g.name, g.type AS kind, v.configuration::text AS cfg, v.timeout_ms, v.on_error, v.revision \
         FROM olp.guardrails g JOIN olp.guardrail_revisions v ON v.guardrail_id = g.id \
         WHERE v.id = g.active_revision_id OR v.id IN ( \
           SELECT (entry->>'revision_id')::uuid FROM olp.guardrail_policy_revisions p, \
           jsonb_array_elements(p.entries) entry \
           WHERE p.id IN ( \
             SELECT active_revision_id FROM olp.guardrail_policies \
             UNION SELECT policy_revision_id FROM olp.guardrail_attachments \
             UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments \
           ) \
         )",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut map = BTreeMap::new();
    for row in rows {
        let on_error_raw: String = row.try_get("on_error")?;
        let on_error = parse_on_error(&on_error_raw).ok_or_else(|| {
            RuntimeError::invalid(format!("unknown guardrail on_error {on_error_raw:?}"))
        })?;
        let cfg_raw: String = row.try_get("cfg")?;
        let rev = GuardrailRevision {
            id: row.try_get("id")?,
            guardrail_id: row.try_get("gid")?,
            project_id: row.try_get("pid")?,
            name: row.try_get("name")?,
            kind: row.try_get("kind")?,
            configuration: serde_json::from_str(&cfg_raw)?,
            timeout_ms: row.try_get("timeout_ms")?,
            on_error,
            revision: row.try_get("revision")?,
        };
        map.insert(rev.id.clone(), rev);
    }
    Ok(map)
}

async fn verify_publishable_guardrails(
    tx: &mut Transaction<'_, Postgres>,
    definitions: &BTreeMap<String, GuardrailRevision>,
) -> Result<(), RuntimeError> {
    let mut creds = Vec::new();
    let mut owners = Vec::new();
    let mut digests = Vec::new();
    let mut plugins = Vec::new();
    for def in definitions.values() {
        let spec = parse_revision(def).map_err(|e| RuntimeError::invalid(e.to_string()))?;
        for cid in spec.references().ids() {
            creds.push(cid);
            owners.push(def.project_id.clone());
        }
        if let Some(plugin) = spec.as_plugin() {
            digests.push(plugin.plugin_version.clone());
            plugins.push(plugin.plugin_id.clone());
        }
    }
    if creds.is_empty() && digests.is_empty() {
        return Ok(());
    }
    let row = sqlx::query(
        "SELECT \
           EXISTS(SELECT 1 FROM unnest($1::text[], $2::text[]) r(id, owner) \
                  WHERE NOT EXISTS(SELECT 1 FROM olp.guardrail_credentials c \
                                   WHERE c.id::text = r.id AND COALESCE(c.project_id::text, 'installation') = r.owner)) AS stray, \
           EXISTS(SELECT 1 FROM unnest($3::text[], $4::text[]) r(digest, name) \
                  WHERE NOT EXISTS(SELECT 1 FROM olp.plugins p \
                                   WHERE p.digest = r.digest AND p.approved_at IS NOT NULL \
                                   AND p.manifest->>'name' = r.name AND p.manifest->'capabilities'->>'guardrail' = 'true')) AS unapproved",
    )
    .bind(&creds)
    .bind(&owners)
    .bind(&digests)
    .bind(&plugins)
    .fetch_one(&mut **tx)
    .await?;
    if row.try_get::<bool, _>("stray")? {
        return Err(RuntimeError::invalid(
            "guardrail credential boundary mismatch",
        ));
    }
    if row.try_get::<bool, _>("unapproved")? {
        return Err(RuntimeError::invalid(
            "guardrail requires its approved confined plugin build",
        ));
    }
    Ok(())
}

async fn load_guardrail_policies(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<BTreeMap<String, PolicyRevision>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT v.id::text AS id, p.id::text AS policy_id, \
                COALESCE(p.project_id::text, 'installation') AS proj_id, p.name, v.revision, \
                v.entries::text AS entries \
         FROM olp.guardrail_policies p JOIN olp.guardrail_policy_revisions v ON v.policy_id = p.id \
         WHERE v.id = p.active_revision_id OR v.id IN ( \
           SELECT policy_revision_id FROM olp.guardrail_attachments \
           UNION SELECT policy_revision_id FROM olp.guardrail_draft_attachments \
         )",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut map = BTreeMap::new();
    for row in rows {
        let raw_entries: String = row.try_get("entries")?;
        let policy = PolicyRevision {
            id: row.try_get("id")?,
            policy_id: row.try_get("policy_id")?,
            project_id: row.try_get("proj_id")?,
            name: row.try_get("name")?,
            revision: row.try_get("revision")?,
            entries: serde_json::from_str(&raw_entries)?,
        };
        map.insert(policy.id.clone(), policy);
    }
    Ok(map)
}

async fn load_guardrail_attachments(
    tx: &mut Transaction<'_, Postgres>,
) -> Result<Vec<Attachment>, RuntimeError> {
    let rows = sqlx::query(
        "SELECT id::text AS id, scope, COALESCE(scope_id::text, 'installation') AS scope_id, \
                policy_revision_id::text AS policy_rev_id, position \
         FROM olp.guardrail_attachments ORDER BY position, id",
    )
    .fetch_all(&mut **tx)
    .await?;
    let mut out = Vec::with_capacity(rows.len());
    for row in rows {
        let scope_raw: String = row.try_get("scope")?;
        let scope = parse_scope(&scope_raw).ok_or_else(|| {
            RuntimeError::invalid(format!("unknown guardrail scope {scope_raw:?}"))
        })?;
        out.push(Attachment {
            id: row.try_get("id")?,
            scope,
            scope_id: row.try_get("scope_id")?,
            policy_revision_id: row.try_get("policy_rev_id")?,
            order: row.try_get("position")?,
        });
    }
    Ok(out)
}

fn parse_on_error(raw: &str) -> Option<OnError> {
    match raw {
        "fail_closed" => Some(OnError::FailClosed),
        "fail_open" => Some(OnError::FailOpen),
        _ => None,
    }
}

fn parse_scope(raw: &str) -> Option<Scope> {
    match raw {
        "installation" => Some(Scope::Installation),
        "organization" => Some(Scope::Organization),
        "project" => Some(Scope::Project),
        "route" => Some(Scope::Route),
        "toolset" => Some(Scope::Toolset),
        "api-key" => Some(Scope::ApiKey),
        _ => None,
    }
}
