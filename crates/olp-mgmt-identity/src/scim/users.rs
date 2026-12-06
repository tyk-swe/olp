use http::Method;
use olp_access::AccessError;
use serde::Serialize;
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::scim::document::{Document, ScimError, USER_EXTENSION, USER_SCHEMA, require_schema};
use crate::scim::groups::{ScimUserExtension, bounded_scim_text, parse_scim_extension};
use crate::validation::normalize_email;

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimEmailEntry {
    pub value: String,
    #[serde(rename = "type", skip_serializing_if = "String::is_empty")]
    pub email_type: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub primary: Option<bool>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize)]
pub struct ScimUserName {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub formatted: String,
    #[serde(rename = "familyName", skip_serializing_if = "String::is_empty")]
    pub family_name: String,
    #[serde(rename = "givenName", skip_serializing_if = "String::is_empty")]
    pub given_name: String,
    #[serde(rename = "middleName", skip_serializing_if = "String::is_empty")]
    pub middle_name: String,
    #[serde(rename = "honorificPrefix", skip_serializing_if = "String::is_empty")]
    pub honorific_prefix: String,
    #[serde(rename = "honorificSuffix", skip_serializing_if = "String::is_empty")]
    pub honorific_suffix: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimStoredUser {
    pub schemas: Vec<String>,
    #[serde(rename = "userName")]
    pub user_name: String,
    #[serde(rename = "displayName")]
    pub display_name: String,
    pub active: bool,
    #[serde(rename = "externalId", skip_serializing_if = "String::is_empty")]
    pub external_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub name: Option<ScimUserName>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub emails: Option<Vec<ScimEmailEntry>>,
    #[serde(rename = "urn:openllmproxy:params:scim:schemas:extension:2.0:User")]
    pub extension: ScimUserExtension,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParsedScimUser {
    pub address: String,
    pub external: String,
    pub display: String,
    pub active: bool,
    pub extension: ScimUserExtension,
    pub stored: ScimStoredUser,
}

pub fn parse_scim_user_emails(raw: &Value) -> Result<Vec<ScimEmailEntry>, ScimError> {
    let Some(items) = raw.as_array() else {
        return Err(ScimError::invalid(
            "emails must contain at most eight values.",
        ));
    };
    if items.len() > 8 {
        return Err(ScimError::invalid(
            "emails must contain at most eight values.",
        ));
    }
    let mut emails = Vec::with_capacity(items.len());
    let mut seen_primary = false;
    for entry_raw in items {
        let (entry, is_primary) = parse_scim_email_entry(entry_raw, seen_primary)?;
        seen_primary = seen_primary || is_primary;
        emails.push(entry);
    }
    Ok(emails)
}

fn parse_scim_email_entry(
    raw: &Value,
    seen_primary: bool,
) -> Result<(ScimEmailEntry, bool), ScimError> {
    let Some(item) = raw.as_object() else {
        return Err(ScimError::invalid("Email values must be objects."));
    };
    let value = bounded_scim_text(item.get("value"), 320, true)?;
    let normalized =
        normalize_email(&value).map_err(|_| ScimError::invalid("An email value is invalid."))?;
    let email_type = bounded_scim_text(item.get("type"), 32, false)?;
    let mut entry = ScimEmailEntry {
        value: normalized,
        email_type,
        primary: None,
    };
    let Some(flag) = item.get("primary") else {
        return Ok((entry, false));
    };
    if flag.is_null() {
        return Ok((entry, false));
    }
    let Some(b) = flag.as_bool() else {
        return Err(ScimError::invalid("At most one email may be primary."));
    };
    if b && seen_primary {
        return Err(ScimError::invalid("At most one email may be primary."));
    }
    entry.primary = Some(b);
    Ok((entry, b))
}

fn parse_scim_user_name(raw: Option<&Value>) -> Result<Option<ScimUserName>, ScimError> {
    let Some(raw) = raw else {
        return Ok(None);
    };
    if raw.is_null() {
        return Ok(None);
    }
    let Some(fields) = raw.as_object() else {
        return Err(ScimError::invalid("name must be an object."));
    };
    let mut name = ScimUserName::default();
    let mut assigned = false;
    let pairs: [(&str, &mut String); 6] = [
        ("formatted", &mut name.formatted),
        ("familyName", &mut name.family_name),
        ("givenName", &mut name.given_name),
        ("middleName", &mut name.middle_name),
        ("honorificPrefix", &mut name.honorific_prefix),
        ("honorificSuffix", &mut name.honorific_suffix),
    ];
    for (key, target) in pairs {
        let Some(value) = fields.get(key) else {
            continue;
        };
        let text = bounded_scim_text(Some(value), 100, false)?;
        if !text.is_empty() {
            *target = text;
            assigned = true;
        }
    }
    Ok(assigned.then_some(name))
}

fn parse_scim_user_active(doc: &Document) -> Result<bool, ScimError> {
    let Some(raw) = doc.get("active") else {
        return Ok(true);
    };
    if raw.is_null() {
        return Ok(true);
    }
    raw.as_bool()
        .ok_or_else(|| ScimError::invalid("active must be boolean."))
}

fn resolve_scim_display_name(display: &str, name: Option<&ScimUserName>, address: &str) -> String {
    if !display.is_empty() {
        return display.to_owned();
    }
    if let Some(n) = name
        && !n.formatted.is_empty()
    {
        return n.formatted.clone();
    }
    address.chars().take(100).collect()
}

pub fn parse_scim_user_document(doc: &Document) -> Result<ParsedScimUser, ScimError> {
    require_schema(doc, USER_SCHEMA)?;
    if doc.contains_key("password") {
        return Err(ScimError::fail(
            400,
            "mutability",
            "SCIM cannot provision local passwords.",
        ));
    }
    let raw = bounded_scim_text(doc.get("userName"), 320, true)?;
    let address = normalize_email(&raw)
        .map_err(|_| ScimError::invalid("userName must be an email address."))?;
    let external = bounded_scim_text(doc.get("externalId"), 255, false)?;
    let display = bounded_scim_text(doc.get("displayName"), 100, false)?;
    let name = parse_scim_user_name(doc.get("name"))?;
    let resolved_display = resolve_scim_display_name(&display, name.as_ref(), &address);
    let active = parse_scim_user_active(doc)?;
    let extension = parse_scim_extension(doc, USER_EXTENSION, true)?;
    let emails = match doc.get("emails") {
        Some(raw_emails) if !raw_emails.is_null() => Some(parse_scim_user_emails(raw_emails)?),
        _ => None,
    };
    let stored = ScimStoredUser {
        schemas: vec![USER_SCHEMA.to_owned(), USER_EXTENSION.to_owned()],
        user_name: address.clone(),
        display_name: resolved_display.clone(),
        active,
        external_id: external.clone(),
        name,
        emails,
        extension: extension.clone(),
    };
    Ok(ParsedScimUser {
        address,
        external,
        display: resolved_display,
        active,
        extension,
        stored,
    })
}

type ReenrollRow = (Uuid, String, bool, Option<String>);

async fn find_reenrollable_scim_user(
    tx: &mut Transaction<'_, Postgres>,
    user: &ParsedScimUser,
) -> Result<Option<Uuid>, AccessError> {
    let mut row: Option<ReenrollRow> = None;
    if !user.external.is_empty() {
        row = sqlx::query_as(
            "SELECT u.id, u.role_management, su.deleted_at IS NOT NULL, su.document->>'externalId' \
             FROM olp.scim_users su \
             JOIN olp.users u ON u.id = su.user_id \
             WHERE su.document->>'externalId' = $1 \
             FOR UPDATE OF u",
        )
        .bind(&user.external)
        .fetch_optional(&mut **tx)
        .await?;
        if let Some((existing, _, _, _)) = row {
            let taken: bool = sqlx::query_scalar(
                "SELECT EXISTS(SELECT 1 FROM olp.users WHERE email = $1 AND id <> $2)",
            )
            .bind(&user.address)
            .bind(existing)
            .fetch_one(&mut **tx)
            .await?;
            if taken {
                return Err(ScimError::fail(
                    409,
                    "uniqueness",
                    "Another account already uses this userName.",
                )
                .into_access_error());
            }
        }
    }
    if row.is_none() {
        row = sqlx::query_as(
            "SELECT u.id, u.role_management, COALESCE(su.deleted_at IS NOT NULL, false), \
                    su.document->>'externalId' \
             FROM olp.users u \
             LEFT JOIN olp.scim_users su ON su.user_id = u.id \
             WHERE u.email = $1 \
             FOR UPDATE OF u",
        )
        .bind(&user.address)
        .fetch_optional(&mut **tx)
        .await?;
    }
    let Some((existing, management, deleted, old_external)) = row else {
        return Ok(None);
    };
    let old = old_external.unwrap_or_default();
    if management != "provisioned" || !deleted || old != user.external {
        return Err(ScimError::fail(
            409,
            "uniqueness",
            "Another account already uses this userName.",
        )
        .into_access_error());
    }
    Ok(Some(existing))
}

async fn provision_scim_user(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    user: &ParsedScimUser,
) -> Result<Uuid, AccessError> {
    if let Some(existing) = find_reenrollable_scim_user(tx, user).await? {
        return Ok(existing);
    }
    sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, role, active, access_scope, role_management, etag) \
         VALUES($1, $2, $3, $4, $5, $6, 'provisioned', $7)",
    )
    .bind(id)
    .bind(&user.address)
    .bind(&user.display)
    .bind(&user.extension.role)
    .bind(user.active)
    .bind(&user.extension.access_scope)
    .bind(Uuid::now_v7())
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "INSERT INTO olp.provisioned_users(source, external_id, user_id) VALUES('scim', $1, $2)",
    )
    .bind(id.to_string())
    .bind(id)
    .execute(&mut **tx)
    .await?;
    Ok(id)
}

pub async fn write_scim_user(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    doc: Option<&Document>,
    method: &Method,
) -> Result<Uuid, AccessError> {
    if *method != Method::POST {
        let management: String =
            sqlx::query_scalar("SELECT role_management FROM olp.users WHERE id = $1 FOR UPDATE")
                .bind(id)
                .fetch_one(&mut **tx)
                .await?;
        if management != "provisioned" {
            return Err(ScimError::fail(
                409,
                "mutability",
                "This identity is now managed locally.",
            )
            .into_access_error());
        }
    }
    if *method == Method::DELETE {
        sqlx::query("UPDATE olp.scim_users SET deleted_at = now() WHERE user_id = $1")
            .bind(id)
            .execute(&mut **tx)
            .await?;
        sqlx::query(
            "UPDATE olp.users SET active = false, etag = $2, updated_at = now() WHERE id = $1",
        )
        .bind(id)
        .bind(Uuid::now_v7())
        .execute(&mut **tx)
        .await?;
        sqlx::query("DELETE FROM olp.scim_group_members WHERE user_id = $1")
            .bind(id)
            .execute(&mut **tx)
            .await?;
        return Ok(id);
    }
    let body = doc.ok_or_else(|| {
        ScimError::fail(400, "invalidSyntax", "Provide one JSON object.").into_access_error()
    })?;
    let user = parse_scim_user_document(body).map_err(ScimError::into_access_error)?;
    let target_id = if *method == Method::POST {
        provision_scim_user(tx, id, &user).await?
    } else {
        id
    };
    sqlx::query(
        "INSERT INTO olp.scim_users(user_id, document) VALUES($1, $2) \
         ON CONFLICT(user_id) DO UPDATE SET document = excluded.document, deleted_at = NULL",
    )
    .bind(target_id)
    .bind(Json(&user.stored))
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "UPDATE olp.users SET email = $2, display_name = $3, active = $4, updated_at = now(), etag = $5 \
         WHERE id = $1",
    )
    .bind(target_id)
    .bind(&user.address)
    .bind(&user.display)
    .bind(user.active)
    .bind(Uuid::now_v7())
    .execute(&mut **tx)
    .await?;
    Ok(target_id)
}
