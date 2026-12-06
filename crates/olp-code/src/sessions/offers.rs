use std::collections::BTreeMap;

use olp_domain::authority::Authority;
use olp_domain::code::Route;
use olp_routing::{CodeTransport, Provider, code_paid_protocol};
use serde::Deserialize;
use sqlx::{AssertSqlSafe, PgConnection, Postgres, Row, Transaction};

use crate::aliases::RouteExt;
use crate::client::{Offer, Offers};
use crate::contract::{Operation, parse_adapter};
use crate::sessions::authority::{AuthorityOperation, code_authority_document};
use crate::sessions::paid::paid_code_target;
use crate::sessions::{
    Admission, BINDING_LIST_QUERY, BINDING_ROWS_SQL, BindingScope, LIVE_GRANT_CONDITION,
    PaidAdmission, SessionError, Store, sql_adapter,
};

#[derive(Deserialize)]
struct PublishedPaid {
    route: Route,
    connections: BTreeMap<String, Provider>,
}

impl Store {
    pub async fn models(&self, route: &Route, key: &str) -> Result<Offers, SessionError> {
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
        code_authority_document(&mut tx, &input, &mut authority, AuthorityOperation::Models)
            .await?;
        offers(&mut tx, &route.revision_id, Some(key)).await
    }
}

pub async fn offers(
    conn: &mut PgConnection,
    revision: &str,
    key: Option<&str>,
) -> Result<Offers, SessionError> {
    let query = format!(
        "SELECT DISTINCT (SELECT coalesce(jsonb_agg(m.model ORDER BY m.ordinal),'[]'::jsonb) FROM jsonb_array_elements_text(a.models) WITH ORDINALITY AS m(model,ordinal) \
        WHERE NOT EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=m.model))),\
        {},\
        CASE WHEN v.document->>'paid_participation'='true' THEN jsonb_build_object('route',v.document,'connections',v.paid_connections) ELSE NULL END \
        FROM olp.code_route_revisions v LEFT JOIN LATERAL(\
            SELECT a.* FROM olp.code_pool_accounts pa JOIN olp.code_accounts a ON a.id=pa.account_id \
            JOIN olp.provider_credentials c ON c.id=a.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id JOIN olp.providers p ON p.id=a.provider_id \
            WHERE pa.pool_id=(v.document->>'pool_id')::uuid AND v.connections ? a.provider_id::text \
            AND a.project_id=(v.document->>'project_id')::uuid AND a.enabled AND olp.code_account_available(a) \
            AND p.state<>'disabled' AND p.project_id=a.project_id \
            AND c.plugin_digest=v.connections->(a.provider_id::text)->>'profile_revision' AND c.profile_id=v.connections->(a.provider_id::text)->>'profile_id' \
            AND c.provider_id=a.provider_id AND c.principal=a.principal AND c.revoked_at IS NULL AND {LIVE_GRANT_CONDITION}\
        ) a ON true WHERE v.id=$1::uuid",
        sql_adapter("(v.connections->(a.provider_id::text))")
    );
    let rows = sqlx::query(AssertSqlSafe(query))
        .bind(revision)
        .fetch_all(&mut *conn)
        .await?;
    let mut publication: Option<serde_json::Value> = None;
    let mut offers = Vec::new();
    for row in rows {
        let models_json: serde_json::Value = row.try_get(0)?;
        let adapter_raw: Option<String> = row.try_get(1)?;
        let pub_json: Option<serde_json::Value> = row.try_get(2)?;
        if pub_json.is_some() {
            publication = pub_json;
        }
        if let Some(adapter_str) = adapter_raw
            && let Some(adapter) = parse_adapter(&adapter_str)
        {
            let models: Vec<String> = serde_json::from_value(models_json)?;
            offers.push(Offer {
                adapter: Some(adapter),
                paid_protocol: None,
                paid_streaming: false,
                models,
            });
        }
    }
    if let Some(pub_json) = publication {
        append_paid_offers(conn, pub_json, key.unwrap_or(""), &mut offers).await?;
    }
    Ok(offers)
}

async fn append_paid_offers(
    conn: &mut PgConnection,
    pub_json: serde_json::Value,
    key_id: &str,
    offers: &mut Vec<Offer>,
) -> Result<(), SessionError> {
    let published: PublishedPaid = serde_json::from_value(pub_json)?;
    for (model, target) in published.route.all_paid_targets() {
        let Some(provider) = published.connections.get(&target.provider_id) else {
            continue;
        };
        let Some(slot) = provider.slots.iter().find(|s| s.id == target.slot_id) else {
            continue;
        };
        if slot.credential_id.is_none() || slot.credential_version.is_none() {
            continue;
        }
        if !key_id.is_empty() && !slot.allows(&model, &published.route.slug, key_id) {
            continue;
        }
        let check = PaidAdmission {
            fallback: false,
            admission: Admission {
                initial_recovery: false,
                recovery: None,
                attribution: BTreeMap::new(),
                route: published.route.clone(),
                api_key_id: key_id.to_owned(),
                end_user_digest: String::new(),
                operation: Operation {
                    model: model.clone(),
                    ..Operation::default()
                },
                model_providers: None,
                model_source: None,
                model_path: String::new(),
                model_transport: CodeTransport::Http,
                providers: Vec::new(),
                bound: None,
                previous_response: String::new(),
            },
            authority: Authority::default(),
            provider: provider.clone(),
            slot: slot.clone(),
        };
        if paid_code_target(&mut *conn, &check, false).await.is_err() {
            continue;
        }
        if let Some(protocol) = code_paid_protocol(provider, &model, &[]) {
            let streaming = code_paid_protocol(provider, &model, &["streaming"]).is_some();
            offers.push(Offer {
                adapter: None,
                paid_protocol: Some(protocol),
                paid_streaming: streaming,
                models: vec![model],
            });
        }
    }
    Ok(())
}

pub async fn read_binding_scope(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
) -> Result<BindingScope, SessionError> {
    let query = format!(
        "SELECT x.project_id::text,x.root_id::text,x.paid_provider_id::text FROM {BINDING_ROWS_SQL} x WHERE x.id=$1::uuid"
    );
    let (project_id, root_id, paid_provider_id): (String, String, Option<String>) =
        sqlx::query_as(AssertSqlSafe(query))
            .bind(id)
            .fetch_one(&mut **tx)
            .await?;
    Ok(BindingScope {
        project_id,
        root_id,
        paid: paid_provider_id.is_some(),
    })
}

pub async fn retire_binding(
    tx: &mut Transaction<'_, Postgres>,
    scope: &BindingScope,
) -> Result<serde_json::Value, SessionError> {
    let update = format!(
        "UPDATE {} SET retired_at=now() WHERE id=$1::uuid AND retired_at IS NULL",
        scope.table()
    );
    sqlx::query(AssertSqlSafe(update))
        .bind(&scope.root_id)
        .execute(&mut **tx)
        .await?;
    let select = format!("{BINDING_LIST_QUERY} WHERE x.id=$1::uuid");
    let body: serde_json::Value = sqlx::query_scalar(AssertSqlSafe(select))
        .bind(&scope.root_id)
        .fetch_one(&mut **tx)
        .await?;
    Ok(body)
}
