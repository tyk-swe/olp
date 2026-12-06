use std::collections::BTreeMap;
use std::sync::Arc;

use axum::body::Body;
use axum::response::Response;
use http::{HeaderMap, Uri};
use olp_access::PathParams;
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{AssertSqlSafe, PgExecutor, Postgres, Transaction};
use uuid::Uuid;

use crate::scim::discovery::ScimListResponse;
use crate::scim::document::{
    Document, GROUP_SCHEMA, LIST_SCHEMA, SEARCH_SCHEMA, ScimError, USER_SCHEMA, require_schema,
};
use crate::scim::filter::FilterExpr;
use crate::scim::group_mappings::SCIM_GROUP_EXTENSION_SQL;
use crate::scim::projection::parse_projection;
use crate::scim::sql_filter::{SqlArg, SqlFilter};
use crate::scim::transport::{
    ScimReply, ScimTransportError, into_scim_response, read_scim_document,
};
use crate::state::IdentityState;

pub const fn scim_resource_schema(is_group: bool) -> &'static str {
    if is_group { GROUP_SCHEMA } else { USER_SCHEMA }
}

fn sql_text(raw: &str) -> String {
    format!("'{}'", raw.replace('\'', "''"))
}

pub fn scim_sql(origin: &str, is_group: bool) -> String {
    if is_group {
        let user_base = sql_text(&format!("{origin}/scim/v2/Users/"));
        let group_base = sql_text(&format!("{origin}/scim/v2/Groups/"));
        return format!(
            "SELECT g.id, g.etag, g.document || jsonb_build_object(\
             'id', g.id, \
             'urn:openllmproxy:params:scim:schemas:extension:2.0:Group', {SCIM_GROUP_EXTENSION_SQL}, \
             'members', COALESCE((\
                 SELECT jsonb_agg(jsonb_build_object(\
                     'value', u.id, 'display', u.display_name, \
                     '$ref', {user_base} || u.id::text, 'type', 'User'\
                 ) ORDER BY u.id) \
                 FROM olp.scim_group_members m \
                 JOIN olp.users u ON u.id = m.user_id \
                 JOIN olp.scim_users su ON su.user_id = u.id \
                 WHERE m.group_id = g.id AND su.deleted_at IS NULL AND u.role_management = 'provisioned'\
             ), '[]'::jsonb), \
             'meta', jsonb_build_object(\
                 'resourceType', 'Group', 'created', g.created_at, 'lastModified', g.updated_at, \
                 'version', 'W/\"' || g.etag::text || '\"', 'location', {group_base} || g.id::text\
             )) AS resource FROM olp.scim_groups g"
        );
    }
    let group_base = sql_text(&format!("{origin}/scim/v2/Groups/"));
    let user_base = sql_text(&format!("{origin}/scim/v2/Users/"));
    format!(
        "SELECT u.id, u.etag, su.document || jsonb_build_object(\
         'id', u.id, 'userName', u.email, 'displayName', u.display_name, 'active', u.active, \
         'roles', jsonb_build_array(jsonb_build_object('value', u.role, 'primary', true)), \
         'groups', COALESCE((\
             SELECT jsonb_agg(jsonb_build_object(\
                 'value', g.id, 'display', g.document->>'displayName', \
                 '$ref', {group_base} || g.id::text, 'type', 'direct'\
             ) ORDER BY g.id) \
             FROM olp.scim_group_members m \
             JOIN olp.scim_groups g ON g.id = m.group_id \
             WHERE m.user_id = u.id AND u.role_management = 'provisioned'\
         ), '[]'::jsonb), \
         'meta', jsonb_build_object(\
             'resourceType', 'User', 'created', u.created_at, 'lastModified', u.updated_at, \
             'version', 'W/\"' || u.etag::text || '\"', 'location', {user_base} || u.id::text\
         )) AS resource \
         FROM olp.scim_users su JOIN olp.users u ON u.id = su.user_id WHERE su.deleted_at IS NULL"
    )
}

pub async fn scim_read<'e, E>(
    executor: E,
    origin: &str,
    is_group: bool,
    id: Uuid,
) -> Result<(Document, String), ScimTransportError>
where
    E: PgExecutor<'e>,
{
    let sql = format!(
        "SELECT resource, etag::text FROM ({}) resource WHERE id = $1",
        scim_sql(origin, is_group)
    );
    let (Json(doc), etag): (Json<Document>, String) = sqlx::query_as(AssertSqlSafe(sql))
        .bind(id)
        .fetch_one(executor)
        .await?;
    Ok((doc, etag))
}

pub fn parse_query_map(query: Option<&str>) -> BTreeMap<String, String> {
    let mut map = BTreeMap::new();
    let Some(raw) = query else {
        return map;
    };
    for (k, v) in url::form_urlencoded::parse(raw.as_bytes()) {
        map.entry(k.into_owned()).or_insert_with(|| v.into_owned());
    }
    map
}

pub fn search_body_to_params(body: &Document) -> Result<BTreeMap<String, String>, ScimError> {
    require_schema(body, SEARCH_SCHEMA)?;
    let mut values = BTreeMap::new();
    for key in [
        "filter",
        "sortBy",
        "sortOrder",
        "startIndex",
        "count",
        "attributes",
        "excludedAttributes",
    ] {
        let Some(value) = body.get(key) else {
            continue;
        };
        let encoded = match value {
            Value::String(s) => s.clone(),
            Value::Number(n) => n.to_string(),
            Value::Array(items) => {
                let mut parts = Vec::with_capacity(items.len());
                for item in items {
                    let Some(s) = item.as_str() else {
                        return Err(ScimError::invalid(
                            "Attribute selection must contain strings.",
                        ));
                    };
                    parts.push(s);
                }
                parts.join(",")
            }
            _ => {
                return Err(ScimError::invalid(
                    "The search parameter has the wrong type.",
                ));
            }
        };
        values.insert(key.to_owned(), encoded);
    }
    Ok(values)
}

pub fn scim_list_window(values: &BTreeMap<String, String>) -> Result<(i64, i64), ScimError> {
    let start = match values.get("startIndex").map(String::as_str) {
        Some(raw) if !raw.is_empty() => {
            let parsed = raw
                .parse::<i64>()
                .map_err(|_| ScimError::invalid("startIndex must be an integer."))?;
            parsed.max(1)
        }
        _ => 1,
    };
    let count = match values.get("count").map(String::as_str) {
        Some(raw) if !raw.is_empty() => {
            let parsed = raw
                .parse::<i64>()
                .map_err(|_| ScimError::invalid("count must be an integer."))?;
            parsed.clamp(0, 200)
        }
        _ => 100,
    };
    if start > 10_000_000 {
        return Err(ScimError::invalid(
            "startIndex exceeds the supported offset.",
        ));
    }
    Ok((start, count))
}

pub fn scim_order_clause(
    compiled: &mut SqlFilter,
    values: &BTreeMap<String, String>,
) -> Result<String, ScimError> {
    let by = values.get("sortBy").map(String::as_str).unwrap_or_default();
    if by.is_empty() {
        return Ok("id ASC".to_owned());
    }
    let expr = compiled.sort(by, "resource")?;
    let direction = match values
        .get("sortOrder")
        .map(String::as_str)
        .unwrap_or_default()
    {
        "descending" => "DESC",
        "" | "ascending" => "ASC",
        _ => {
            return Err(ScimError::invalid(
                "Use ascending or descending sort order.",
            ));
        }
    };
    Ok(format!("{expr} {direction} NULLS LAST, id ASC"))
}

pub async fn scim_selector(
    tx: &mut Transaction<'_, Postgres>,
    values: &[Value],
    expr: &FilterExpr,
) -> Result<Vec<usize>, ScimTransportError> {
    let serialized = serde_json::to_string(values)
        .map_err(|_| ScimError::fail(400, "invalidValue", "Invalid PATCH array value."))?;
    let mut compiler = SqlFilter::with_args("", vec![SqlArg::Text(serialized)]);
    let predicate = compiler.expression(expr, "item.value")?;
    let sql = format!(
        "SELECT COALESCE(jsonb_agg(item.position - 1), '[]'::jsonb) \
         FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY item(value, position) \
         WHERE {predicate}"
    );
    let mut query = sqlx::query_scalar::<_, Json<Vec<usize>>>(AssertSqlSafe(sql));
    for arg in &compiler.args {
        query = match arg {
            SqlArg::Text(s) => query.bind(s),
            SqlArg::I64(n) => query.bind(*n),
        };
    }
    let Json(selected) = query.fetch_one(&mut **tx).await?;
    Ok(selected)
}

pub async fn handle_scim_get(
    state: Arc<IdentityState>,
    params: PathParams,
    uri: Uri,
    is_group: bool,
) -> Response {
    let result = run_scim_get(&state, &params, &uri, is_group).await;
    into_scim_response(result)
}

async fn run_scim_get(
    state: &IdentityState,
    params: &PathParams,
    uri: &Uri,
    is_group: bool,
) -> Result<ScimReply<Document>, ScimTransportError> {
    let raw_id = params.get("scim_id").unwrap_or_default();
    let id = Uuid::parse_str(raw_id)
        .map_err(|_| ScimError::fail(404, "", "The resource was not found."))?;
    let (doc, etag) =
        scim_read(state.access().pool(), state.access().origin(), is_group, id).await?;
    let query = parse_query_map(uri.query());
    let attrs = query
        .get("attributes")
        .map(String::as_str)
        .unwrap_or_default();
    let excluded = query
        .get("excludedAttributes")
        .map(String::as_str)
        .unwrap_or_default();
    let projection = parse_projection(attrs, excluded, scim_resource_schema(is_group))?;
    Ok(ScimReply::detail(projection.apply(&doc), etag))
}

pub async fn handle_scim_list(state: Arc<IdentityState>, uri: Uri, is_group: bool) -> Response {
    let values = parse_query_map(uri.query());
    let result = run_scim_list(&state, &values, is_group).await;
    into_scim_response(result)
}

pub async fn handle_scim_search(
    state: Arc<IdentityState>,
    headers: HeaderMap,
    body: Body,
    is_group: bool,
) -> Response {
    let result = async {
        let doc = read_scim_document(&headers, body).await?;
        let values = search_body_to_params(&doc)?;
        run_scim_list(&state, &values, is_group).await
    }
    .await;
    into_scim_response(result)
}

async fn run_scim_list(
    state: &IdentityState,
    values: &BTreeMap<String, String>,
    is_group: bool,
) -> Result<ScimReply<ScimListResponse<Document>>, ScimTransportError> {
    let (start, count) = scim_list_window(values)?;
    let schema = scim_resource_schema(is_group);
    let attrs = values
        .get("attributes")
        .map(String::as_str)
        .unwrap_or_default();
    let excluded = values
        .get("excludedAttributes")
        .map(String::as_str)
        .unwrap_or_default();
    let projection = parse_projection(attrs, excluded, schema)?;
    let mut compiled = SqlFilter::new(schema);
    let filter_raw = values.get("filter").map(String::as_str).unwrap_or_default();
    let where_clause = compiled.compile(filter_raw, "resource")?;
    let order = scim_order_clause(&mut compiled, values)?;
    let limit_placeholder = compiled.bind_i64(count);
    let offset_placeholder = compiled.bind_i64(start - 1);
    let base_sql = scim_sql(state.access().origin(), is_group);
    let sql = format!(
        "WITH records AS ({base_sql}), selected AS (SELECT * FROM records WHERE {where_clause}) \
         SELECT (SELECT count(*) FROM selected), \
                COALESCE((SELECT jsonb_agg(resource) FROM \
                    (SELECT resource FROM selected ORDER BY {order} LIMIT {limit_placeholder} OFFSET {offset_placeholder}) page\
                ), '[]'::jsonb)"
    );
    let mut query = sqlx::query_as::<_, (i64, Json<Vec<Document>>)>(AssertSqlSafe(sql));
    for arg in &compiled.args {
        query = match arg {
            SqlArg::Text(s) => query.bind(s),
            SqlArg::I64(n) => query.bind(*n),
        };
    }
    let (total, Json(resources)) = query.fetch_one(state.access().pool()).await?;
    let projected: Vec<Document> = resources.iter().map(|d| projection.apply(d)).collect();
    let items_per_page = projected.len();
    Ok(ScimReply::ok(ScimListResponse {
        schemas: vec![LIST_SCHEMA.to_owned()],
        total_results: total,
        start_index: start,
        items_per_page,
        resources: projected,
    }))
}
