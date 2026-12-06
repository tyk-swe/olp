use std::collections::HashSet;

use http::Method;
use olp_access::{AccessError, Principal, RequestMeta, valid_role};
use serde::Serialize;
use serde_json::Value;
use sqlx::types::Json;
use sqlx::{Postgres, Transaction};
use uuid::Uuid;

use crate::scim::document::{
    Document, GROUP_EXTENSION, GROUP_SCHEMA, ScimError, doc_str, require_schema,
};
use crate::scim::group_mappings::{ScimGroupExtension, ScimGroupProjectRef};
use crate::shared::retire_issued_invitations;

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimUserExtension {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub role: String,
    #[serde(rename = "accessScope")]
    pub access_scope: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ScimStoredGroup {
    pub schemas: Vec<String>,
    #[serde(rename = "displayName")]
    pub display_name: String,
    #[serde(rename = "externalId", skip_serializing_if = "String::is_empty")]
    pub external_id: String,
    #[serde(rename = "urn:openllmproxy:params:scim:schemas:extension:2.0:Group")]
    pub extension: ScimUserExtension,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParsedScimGroup {
    pub display: String,
    pub external: String,
    pub extension: ScimGroupExtension,
    pub members: Vec<Uuid>,
}

pub fn bounded_scim_text(
    raw: Option<&Value>,
    max_len: usize,
    required: bool,
) -> Result<String, ScimError> {
    let Some(val) = raw else {
        return if required {
            Err(ScimError::invalid(
                "An identity attribute has an invalid type, length or control character.",
            ))
        } else {
            Ok(String::new())
        };
    };
    if val.is_null() && !required {
        return Ok(String::new());
    }
    let Some(text) = val.as_str() else {
        return Err(ScimError::invalid(
            "An identity attribute has an invalid type, length or control character.",
        ));
    };
    if text.len() > max_len
        || (required && text.trim().is_empty())
        || text.chars().any(char::is_control)
    {
        return Err(ScimError::invalid(
            "An identity attribute has an invalid type, length or control character.",
        ));
    }
    Ok(text.to_owned())
}

pub fn validate_scim_role_scope(
    role: &str,
    scope: &str,
    default_viewer: bool,
) -> Result<(String, String), ScimError> {
    let resolved_role = if default_viewer && role.is_empty() {
        "viewer"
    } else {
        role
    };
    if !resolved_role.is_empty() && !valid_role(resolved_role) {
        return Err(ScimError::invalid(
            "The role must be owner, operator, developer or viewer.",
        ));
    }
    let resolved_scope = if scope.is_empty() { "assigned" } else { scope };
    if resolved_scope != "assigned" && resolved_scope != "global" {
        return Err(ScimError::invalid("Use assigned or global accessScope."));
    }
    Ok((resolved_role.to_owned(), resolved_scope.to_owned()))
}

pub fn parse_scim_extension(
    doc: &Document,
    key: &str,
    is_user: bool,
) -> Result<ScimUserExtension, ScimError> {
    let ext_map = match doc.get(key) {
        None | Some(Value::Null) => None,
        Some(Value::Object(map)) => Some(map),
        Some(_) => return Err(ScimError::invalid("The OLP extension must be an object.")),
    };
    let role = bounded_scim_text(ext_map.and_then(|m| m.get("role")), 16, false)?;
    let scope = bounded_scim_text(ext_map.and_then(|m| m.get("accessScope")), 16, false)?;
    let (resolved_role, resolved_scope) = validate_scim_role_scope(&role, &scope, is_user)?;
    Ok(ScimUserExtension {
        role: resolved_role,
        access_scope: resolved_scope,
    })
}

fn optional_role(role: String) -> Option<String> {
    (!role.is_empty()).then_some(role)
}

fn parse_scim_group_projects_raw(doc: &Document) -> Result<Vec<ScimGroupProjectRef>, ScimError> {
    let Some(ext) = doc.get(GROUP_EXTENSION).and_then(Value::as_object) else {
        return Ok(Vec::new());
    };
    let Some(raw) = ext.get("projects") else {
        return Ok(Vec::new());
    };
    if raw.is_null() {
        return Ok(Vec::new());
    }
    let Some(values) = raw.as_array() else {
        return Err(ScimError::invalid(
            "A group may map to at most 100 projects.",
        ));
    };
    if values.len() > 100 {
        return Err(ScimError::invalid(
            "A group may map to at most 100 projects.",
        ));
    }
    let mut projects = Vec::with_capacity(values.len());
    for entry in values {
        let Some(item) = entry.as_object() else {
            return Err(ScimError::invalid("Project mappings must be objects."));
        };
        projects.push(ScimGroupProjectRef {
            value: doc_str(item, "value").to_owned(),
            role: doc_str(item, "role").to_owned(),
        });
    }
    Ok(projects)
}

pub async fn normalize_scim_group_extension(
    tx: &mut Transaction<'_, Postgres>,
    ext: ScimGroupExtension,
) -> Result<ScimGroupExtension, AccessError> {
    let raw_role = ext.role.as_deref().unwrap_or_default();
    let role_val = Value::String(raw_role.to_owned());
    let role_text =
        bounded_scim_text(Some(&role_val), 16, false).map_err(ScimError::into_access_error)?;
    let scope_val = Value::String(ext.access_scope);
    let scope_text =
        bounded_scim_text(Some(&scope_val), 16, false).map_err(ScimError::into_access_error)?;
    let (role, access_scope) = validate_scim_role_scope(&role_text, &scope_text, false)
        .map_err(ScimError::into_access_error)?;
    let projects = validate_scim_group_projects(tx, &ext.projects).await?;
    Ok(ScimGroupExtension {
        role: optional_role(role),
        access_scope,
        projects,
    })
}

async fn validate_scim_group_projects(
    tx: &mut Transaction<'_, Postgres>,
    raw: &[ScimGroupProjectRef],
) -> Result<Vec<ScimGroupProjectRef>, AccessError> {
    if raw.len() > 100 {
        return Err(
            ScimError::invalid("A group may map to at most 100 projects.").into_access_error(),
        );
    }
    let mut projects = Vec::with_capacity(raw.len());
    let mut project_uuids = Vec::with_capacity(raw.len());
    let mut seen = HashSet::with_capacity(raw.len());
    for item in raw {
        let Ok(uuid) = Uuid::parse_str(&item.value) else {
            return Err(ScimError::invalid(
                "Project mappings require unique UUIDs and manager or viewer roles.",
            )
            .into_access_error());
        };
        let normalized = uuid.to_string();
        if !seen.insert(uuid) || (item.role != "manager" && item.role != "viewer") {
            return Err(ScimError::invalid(
                "Project mappings require unique UUIDs and manager or viewer roles.",
            )
            .into_access_error());
        }
        projects.push(ScimGroupProjectRef {
            value: normalized,
            role: item.role.clone(),
        });
        project_uuids.push(uuid);
    }
    let valid_count: i64 =
        sqlx::query_scalar("SELECT count(*) FROM olp.projects WHERE id = ANY($1::uuid[])")
            .bind(&project_uuids)
            .fetch_one(&mut **tx)
            .await?;
    if valid_count != i64::try_from(project_uuids.len()).unwrap_or(i64::MAX) {
        return Err(ScimError::invalid("A mapped project does not exist.").into_access_error());
    }
    Ok(projects)
}

async fn parse_scim_group_members(
    tx: &mut Transaction<'_, Postgres>,
    doc: &Document,
) -> Result<Vec<Uuid>, AccessError> {
    let mut members: Vec<Uuid> = Vec::new();
    let mut seen = HashSet::new();
    if let Some(raw) = doc.get("members")
        && !raw.is_null()
    {
        let Some(items) = raw.as_array() else {
            return Err(
                ScimError::invalid("A group may contain at most 1000 users.").into_access_error(),
            );
        };
        if items.len() > 1000 {
            return Err(
                ScimError::invalid("A group may contain at most 1000 users.").into_access_error(),
            );
        }
        for entry in items {
            let Some(item) = entry.as_object() else {
                return Err(ScimError::invalid("Members must be objects.").into_access_error());
            };
            let uuid = Uuid::parse_str(doc_str(item, "value")).map_err(|_| {
                ScimError::invalid("A member must identify a SCIM user by UUID.")
                    .into_access_error()
            })?;
            if seen.insert(uuid) {
                members.push(uuid);
            }
        }
    }
    let valid_count: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM olp.scim_users s \
         JOIN olp.users u ON u.id = s.user_id \
         WHERE s.user_id = ANY($1::uuid[]) AND s.deleted_at IS NULL AND u.role_management = 'provisioned'",
    )
    .bind(&members)
    .fetch_one(&mut **tx)
    .await?;
    if valid_count != i64::try_from(members.len()).unwrap_or(i64::MAX) {
        return Err(
            ScimError::invalid("Only current SCIM-managed users may join SCIM groups.")
                .into_access_error(),
        );
    }
    Ok(members)
}

async fn parse_scim_group_document(
    tx: &mut Transaction<'_, Postgres>,
    doc: &Document,
) -> Result<ParsedScimGroup, AccessError> {
    require_schema(doc, GROUP_SCHEMA).map_err(ScimError::into_access_error)?;
    let display = bounded_scim_text(doc.get("displayName"), 100, true)
        .map_err(ScimError::into_access_error)?;
    let external = bounded_scim_text(doc.get("externalId"), 255, false)
        .map_err(ScimError::into_access_error)?;
    let base_ext =
        parse_scim_extension(doc, GROUP_EXTENSION, false).map_err(ScimError::into_access_error)?;
    let raw_projects = parse_scim_group_projects_raw(doc).map_err(ScimError::into_access_error)?;
    let projects = validate_scim_group_projects(tx, &raw_projects).await?;
    let members = parse_scim_group_members(tx, doc).await?;
    Ok(ParsedScimGroup {
        display,
        external,
        extension: ScimGroupExtension {
            role: optional_role(base_ext.role),
            access_scope: base_ext.access_scope,
            projects,
        },
        members,
    })
}

async fn scim_group_member_ids(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
) -> Result<Vec<Uuid>, AccessError> {
    let ids: Vec<Uuid> =
        sqlx::query_scalar("SELECT user_id FROM olp.scim_group_members WHERE group_id = $1")
            .bind(id)
            .fetch_all(&mut **tx)
            .await?;
    Ok(ids)
}

pub async fn write_scim_group(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    doc: Option<&Document>,
    method: &Method,
) -> Result<Vec<Uuid>, AccessError> {
    if *method == Method::DELETE {
        let affected = scim_group_member_ids(tx, id).await?;
        sqlx::query("DELETE FROM olp.scim_groups WHERE id = $1")
            .bind(id)
            .execute(&mut **tx)
            .await?;
        return Ok(affected);
    }
    let body = doc.ok_or_else(|| {
        ScimError::fail(400, "invalidSyntax", "Provide one JSON object.").into_access_error()
    })?;
    let group = parse_scim_group_document(tx, body).await?;
    save_scim_group(tx, id, &group, *method == Method::POST).await
}

pub async fn save_scim_group(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    group: &ParsedScimGroup,
    create: bool,
) -> Result<Vec<Uuid>, AccessError> {
    let mut affected = scim_group_member_ids(tx, id).await?;
    let stored = ScimStoredGroup {
        schemas: vec![GROUP_SCHEMA.to_owned(), GROUP_EXTENSION.to_owned()],
        display_name: group.display.clone(),
        external_id: group.external.clone(),
        extension: ScimUserExtension {
            role: group.extension.role.clone().unwrap_or_default(),
            access_scope: group.extension.access_scope.clone(),
        },
    };
    let etag = Uuid::now_v7();
    if create {
        sqlx::query("INSERT INTO olp.scim_groups(id, document, etag) VALUES($1, $2, $3)")
            .bind(id)
            .bind(Json(&stored))
            .bind(etag)
            .execute(&mut **tx)
            .await?;
    } else {
        sqlx::query(
            "UPDATE olp.scim_groups SET document = $2, etag = $3, updated_at = now() WHERE id = $1",
        )
        .bind(id)
        .bind(Json(&stored))
        .bind(etag)
        .execute(&mut **tx)
        .await?;
    }
    sqlx::query("DELETE FROM olp.scim_group_members WHERE group_id = $1")
        .bind(id)
        .execute(&mut **tx)
        .await?;
    sqlx::query("DELETE FROM olp.scim_group_projects WHERE group_id = $1")
        .bind(id)
        .execute(&mut **tx)
        .await?;
    sqlx::query(
        "INSERT INTO olp.scim_group_members(group_id, user_id) SELECT $1, unnest($2::uuid[])",
    )
    .bind(id)
    .bind(&group.members)
    .execute(&mut **tx)
    .await?;
    sqlx::query(
        "INSERT INTO olp.scim_group_projects(group_id, project_id, role) \
         SELECT $1, x.value, x.role FROM jsonb_to_recordset($2::jsonb) x(value uuid, role text)",
    )
    .bind(id)
    .bind(Json(&group.extension.projects))
    .execute(&mut **tx)
    .await?;
    for &user in &group.members {
        if !affected.contains(&user) {
            affected.push(user);
        }
    }
    Ok(affected)
}

pub async fn reconcile_scim_users(
    tx: &mut Transaction<'_, Postgres>,
    meta: &RequestMeta,
    principal: &Principal,
    user_ids: &[Uuid],
) -> Result<(), AccessError> {
    if user_ids.is_empty() {
        return Ok(());
    }
    let provisioned: Vec<Uuid> = sqlx::query_scalar(
        "SELECT COALESCE(array_agg(id), '{}'::uuid[]) \
         FROM olp.users WHERE id = ANY($1::uuid[]) AND role_management = 'provisioned'",
    )
    .bind(user_ids)
    .fetch_one(&mut **tx)
    .await?;
    if provisioned.is_empty() {
        return Ok(());
    }
    sqlx::query(
        "WITH grants AS (\
             SELECT u.user_id, \
                    u.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:User'->>'role' AS role, \
                    u.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:User'->>'accessScope' AS scope \
             FROM olp.scim_users u WHERE u.user_id = ANY($1::uuid[]) \
             UNION ALL \
             SELECT m.user_id, \
                    g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group'->>'role', \
                    g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group'->>'accessScope' \
             FROM olp.scim_group_members m \
             JOIN olp.scim_groups g ON g.id = m.group_id \
             WHERE m.user_id = ANY($1::uuid[])\
         ), desired AS (\
             SELECT user_id, \
                    max(CASE role WHEN 'owner' THEN 4 WHEN 'operator' THEN 3 WHEN 'developer' THEN 2 ELSE 1 END) AS level, \
                    bool_or(scope = 'global') AS global \
             FROM grants GROUP BY user_id\
         ) \
         UPDATE olp.users u \
         SET role = CASE d.level WHEN 4 THEN 'owner' WHEN 3 THEN 'operator' WHEN 2 THEN 'developer' ELSE 'viewer' END, \
             access_scope = CASE WHEN d.global THEN 'global' ELSE 'assigned' END, \
             etag = uuidv7(), updated_at = now() \
         FROM desired d \
         WHERE u.id = d.user_id AND u.role_management = 'provisioned'",
    )
    .bind(&provisioned)
    .execute(&mut **tx)
    .await?;
    sqlx::query("DELETE FROM olp.sessions WHERE user_id = ANY($1::uuid[])")
        .bind(&provisioned)
        .execute(&mut **tx)
        .await?;
    for id in provisioned {
        let is_owner: bool = sqlx::query_scalar(
            "SELECT active AND role = 'owner' AND access_scope = 'global' FROM olp.users WHERE id = $1",
        )
        .bind(id)
        .fetch_one(&mut **tx)
        .await?;
        if !is_owner {
            retire_issued_invitations(
                tx,
                meta,
                &id.to_string(),
                &principal.actor(),
                principal.user_id(),
            )
            .await?;
        }
    }
    Ok(())
}
