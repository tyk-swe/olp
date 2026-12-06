use std::sync::Arc;

use axum::extract::State;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::authz::Principal;
use crate::error::AccessError;
use crate::extract::AuthPrincipal;
use crate::reply::Reply;
use crate::server::AccessServer;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OverviewResponse {
    pub active_providers: i64,
    pub active_routes: i64,
    pub enabled_models: i64,
    pub usable_api_key: bool,
}

const OVERVIEW_SQL: &str = "\
SELECT \
    (SELECT count(*) FROM olp.providers \
     WHERE state = 'active' AND active_revision IS NOT NULL \
       AND ($1 OR project_id = ANY($2::uuid[]))), \
    (SELECT count(*) FROM olp.routes \
     WHERE state = 'active' \
       AND ($1 OR project_id = ANY($2::uuid[]))), \
    (SELECT count(*) FROM olp.provider_models \
     WHERE enabled AND ($1 OR provider_id IN ( \
         SELECT id FROM olp.providers WHERE project_id = ANY($2::uuid[]) \
     ))), \
    EXISTS(SELECT 1 FROM olp.api_keys \
           WHERE revoked_at IS NULL AND paused_at IS NULL \
             AND (expires_at IS NULL OR expires_at > now()) \
             AND ($1 OR project_id = ANY($2::uuid[])))";

pub async fn overview_summary(
    server: &AccessServer,
    principal: &Principal,
) -> Result<Reply<OverviewResponse>, AccessError> {
    let project_ids: Vec<Uuid> = principal
        .project_ids()
        .iter()
        .filter_map(|raw| Uuid::parse_str(raw).ok())
        .collect();
    let row: (i64, i64, i64, bool) = sqlx::query_as(OVERVIEW_SQL)
        .bind(principal.all_projects)
        .bind(&project_ids)
        .fetch_one(server.pool())
        .await?;
    Ok(Reply::ok(OverviewResponse {
        active_providers: row.0,
        active_routes: row.1,
        enabled_models: row.2,
        usable_api_key: row.3,
    }))
}

pub async fn overview_handler(
    State(server): State<Arc<AccessServer>>,
    AuthPrincipal(principal): AuthPrincipal,
) -> Result<Reply<OverviewResponse>, AccessError> {
    overview_summary(&server, &principal).await
}
