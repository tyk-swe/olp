use std::sync::Arc;

use http::Uri;
use olp_access::{AccessError, AuthPrincipal, CursorPage, PageCursor, Reply, query_param};
use olp_domain::ids;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::budgets::groups::parse_uuid_list;
use crate::state::IdentityState;

const LIST_DEBITS_SQL: &str = "\
SELECT id::text, api_key_id::text, project_id::text, run_id::text, kind, state, currency, \
       cost_bound::text, charge_bound::text, observed_cost::text, observed_charge::text, \
       CASE WHEN closed_at IS NOT NULL THEN 0 ELSE GREATEST(0, cost_bound - observed_cost) END::text, \
       CASE WHEN closed_at IS NOT NULL THEN 0 ELSE GREATEST(0, charge_bound - observed_charge) END::text, \
       bound_violation, \
       to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') \
FROM olp.execution_debits \
WHERE id < $1 \
  AND ($2 OR project_id = ANY($3::uuid[])) \
  AND ($4 = '' OR api_key_id = NULLIF($4, '')::uuid) \
ORDER BY id DESC LIMIT $5";

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutionDebitItem {
    pub id: String,
    pub api_key_id: String,
    pub project_id: Option<String>,
    pub run_id: Option<String>,
    pub kind: String,
    pub state: String,
    pub currency: String,
    pub cost_bound: String,
    pub charge_bound: String,
    pub observed_cost: String,
    pub observed_charge: String,
    pub remaining_cost: String,
    pub remaining_charge: String,
    pub bound_violation: bool,
    pub created_at: String,
}

type ExecutionDebitRow = (
    String,
    String,
    Option<String>,
    Option<String>,
    String,
    String,
    String,
    String,
    String,
    String,
    String,
    String,
    String,
    bool,
    String,
);

fn debit_from_row(row: ExecutionDebitRow) -> ExecutionDebitItem {
    ExecutionDebitItem {
        id: row.0,
        api_key_id: row.1,
        project_id: row.2,
        run_id: row.3,
        kind: row.4,
        state: row.5,
        currency: row.6,
        cost_bound: row.7,
        charge_bound: row.8,
        observed_cost: row.9,
        observed_charge: row.10,
        remaining_cost: row.11,
        remaining_charge: row.12,
        bound_violation: row.13,
        created_at: row.14,
    }
}

pub async fn list_execution_debits(
    state: Arc<IdentityState>,
    AuthPrincipal(principal): AuthPrincipal,
    cursor: PageCursor,
    uri: Uri,
) -> Result<Reply<CursorPage<ExecutionDebitItem>>, AccessError> {
    let before = Uuid::parse_str(&cursor.before)
        .map_err(|_| Problem::invalid("cursor", "Invalid pagination cursor."))?;
    let api_key_id = query_param(uri.query(), "api_key_id").unwrap_or_default();
    if !api_key_id.is_empty() && !ids::valid(&api_key_id) {
        return Err(Problem::invalid("api_key_id", "Use a canonical API key UUID.").into());
    }
    let project_ids = parse_uuid_list(&principal.project_ids());
    let rows: Vec<ExecutionDebitRow> = sqlx::query_as(LIST_DEBITS_SQL)
        .bind(before)
        .bind(principal.all_projects)
        .bind(&project_ids)
        .bind(&api_key_id)
        .bind(cursor.query_limit_plus_one())
        .fetch_all(state.access().pool())
        .await?;
    let items: Vec<ExecutionDebitItem> = rows.into_iter().map(debit_from_row).collect();
    Ok(Reply::ok(CursorPage::from_rows(
        items,
        cursor.limit,
        |item| item.id.clone(),
    )))
}
