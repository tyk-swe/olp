use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use axum::body::Body;
use axum::response::Response;
use http::{HeaderMap, Method, StatusCode, header};
use olp_access::{AccessError, AuditEvent, PathParams, RequestMeta, advance_authority};
use serde_json::Value;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::scim::document::{
    Document, GROUP_EXTENSION, ScimError, USER_EXTENSION, matches_if_match,
};
use crate::scim::filter::FilterExpr;
use crate::scim::groups::{reconcile_scim_users, write_scim_group};
use crate::scim::patch::{ValueSelector, apply_patch_with_selector};
use crate::scim::resources::{scim_read, scim_selector};
use crate::scim::transport::{
    ScimReply, ScimTransportError, into_scim_response, read_scim_document, scim_failure_for,
};
use crate::scim::users::write_scim_user;
use crate::shared::{ensure_usable_owner, keep_scim_managers, scim_managed_projects};
use crate::state::IdentityState;

pub async fn handle_scim_create(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    headers: HeaderMap,
    body: Body,
    is_group: bool,
) -> Response {
    let result = run_scim_write(state, meta, None, headers, body, is_group).await;
    into_scim_response(result)
}

pub async fn handle_scim_write(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    params: PathParams,
    headers: HeaderMap,
    body: Body,
    is_group: bool,
) -> Response {
    let raw_id = params.get("scim_id").map(ToOwned::to_owned);
    let result = run_scim_write(state, meta, raw_id, headers, body, is_group).await;
    into_scim_response(result)
}

async fn run_scim_write(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    raw_id: Option<String>,
    headers: HeaderMap,
    body: Body,
    is_group: bool,
) -> Result<ScimReply<Document>, ScimTransportError> {
    let decoded_body = if meta.method == Method::DELETE {
        None
    } else {
        Some(read_scim_document(&headers, body).await?)
    };
    let if_match = headers
        .get(header::IF_MATCH)
        .and_then(|v| v.to_str().ok())
        .map(ToOwned::to_owned);
    let state_clone = Arc::clone(&state);
    let meta_clone = meta.clone();
    let reply = state
        .access()
        .run(&meta, move |tx, principal| {
            Box::pin(async move {
                let origin = state_clone.access().origin().to_owned();
                let method = meta_clone.method.clone();
                let (id, current) = load_scim_target(
                    tx,
                    &origin,
                    &method,
                    raw_id.as_deref(),
                    if_match.as_deref(),
                    is_group,
                )
                .await?;
                let prepared = prepare_scim_write_body(
                    tx,
                    &method,
                    is_group,
                    current.as_ref(),
                    decoded_body.as_ref(),
                )
                .await?;
                let managed = scim_managed_projects(tx).await?;
                let (written_id, affected) =
                    apply_scim_write(tx, id, prepared.as_ref(), &method, is_group).await?;
                reconcile_scim_users(tx, &meta_clone, principal, &affected).await?;
                finish_scim_write(tx, &managed, state_clone.access().local_login_disabled())
                    .await?;
                scim_write_reply(tx, &origin, written_id, &method, is_group).await
            })
        })
        .await?;
    Ok(reply)
}

async fn load_scim_target(
    tx: &mut Transaction<'_, Postgres>,
    origin: &str,
    method: &Method,
    raw_id: Option<&str>,
    if_match: Option<&str>,
    is_group: bool,
) -> Result<(Uuid, Option<Document>), AccessError> {
    if *method == Method::POST {
        return Ok((Uuid::now_v7(), None));
    }
    let id = raw_id
        .and_then(|raw| Uuid::parse_str(raw).ok())
        .ok_or_else(|| {
            ScimError::fail(404, "", "The resource was not found.").into_access_error()
        })?;
    let (current, etag) = scim_read(&mut **tx, origin, is_group, id)
        .await
        .map_err(transport_to_access_error)?;
    if !matches_if_match(if_match, &etag) {
        return Err(ScimError::fail(
            412,
            "invalidVers",
            "The resource changed; read its current version.",
        )
        .into_access_error());
    }
    Ok((id, Some(current)))
}

async fn prepare_scim_write_body(
    tx: &mut Transaction<'_, Postgres>,
    method: &Method,
    is_group: bool,
    current: Option<&Document>,
    body: Option<&Document>,
) -> Result<Option<Document>, AccessError> {
    if *method == Method::PUT {
        let Some(body) = body else {
            return Ok(None);
        };
        let ext_key = if is_group {
            GROUP_EXTENSION
        } else {
            USER_EXTENSION
        };
        if body.contains_key(ext_key) {
            return Ok(Some(body.clone()));
        }
        let mut out = body.clone();
        if let Some(existing_ext) = current.and_then(|c| c.get(ext_key)) {
            out.insert(ext_key.to_owned(), existing_ext.clone());
        }
        return Ok(Some(out));
    }
    if *method == Method::PATCH {
        let current = current.ok_or_else(|| {
            ScimError::fail(404, "", "The resource was not found.").into_access_error()
        })?;
        let body = body.ok_or_else(|| {
            ScimError::fail(400, "invalidSyntax", "Provide one JSON object.").into_access_error()
        })?;
        let mut selector = TxValueSelector(tx);
        let patched = apply_patch_with_selector(current, body, is_group, &mut selector)
            .await
            .map_err(ScimError::into_access_error)?;
        return Ok(Some(patched));
    }
    Ok(body.cloned())
}

async fn apply_scim_write(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    body: Option<&Document>,
    method: &Method,
    is_group: bool,
) -> Result<(Uuid, Vec<Uuid>), AccessError> {
    if is_group {
        let affected = write_scim_group(tx, id, body, method).await?;
        return Ok((id, affected));
    }
    let user_id = write_scim_user(tx, id, body, method).await?;
    Ok((user_id, vec![user_id]))
}

async fn finish_scim_write(
    tx: &mut Transaction<'_, Postgres>,
    managed: &[String],
    local_login_disabled: bool,
) -> Result<(), AccessError> {
    keep_scim_managers(tx, managed).await?;
    ensure_usable_owner(tx, local_login_disabled).await?;
    let _ = advance_authority(tx).await?;
    Ok(())
}

async fn scim_write_reply(
    tx: &mut Transaction<'_, Postgres>,
    origin: &str,
    id: Uuid,
    method: &Method,
    is_group: bool,
) -> Result<(ScimReply<Document>, AuditEvent), AccessError> {
    let kind = if is_group { "group" } else { "user" };
    let action = format!("scim.{kind}.{}", method.as_str().to_ascii_lowercase());
    let event = AuditEvent::success(action, kind, id.to_string());
    if *method == Method::DELETE {
        return Ok((
            ScimReply {
                status: StatusCode::NO_CONTENT,
                body: None,
                etag: None,
                location: None,
            },
            event,
        ));
    }
    let (resource, etag) = scim_read(&mut **tx, origin, is_group, id)
        .await
        .map_err(transport_to_access_error)?;
    let mut reply = ScimReply::detail(resource, etag);
    if *method == Method::POST {
        let segment = if is_group { "Groups" } else { "Users" };
        reply = reply
            .with_status(StatusCode::CREATED)
            .with_location(format!("{origin}/scim/v2/{segment}/{id}"));
    }
    Ok((reply, event))
}

struct TxValueSelector<'a, 'c>(&'a mut Transaction<'c, Postgres>);

impl ValueSelector for TxValueSelector<'_, '_> {
    fn select<'a>(
        &'a mut self,
        values: &'a [Value],
        expr: &'a FilterExpr,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<usize>, ScimError>> + Send + 'a>> {
        Box::pin(async move {
            scim_selector(self.0, values, expr)
                .await
                .map_err(|err| scim_failure_for(&err).0)
        })
    }
}

fn transport_to_access_error(err: ScimTransportError) -> AccessError {
    match err {
        ScimTransportError::Scim(e) => e.into_access_error(),
        ScimTransportError::Access(e) => e,
    }
}
