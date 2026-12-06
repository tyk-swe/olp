use olp_access::AccessError;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ScimProjectGrant {
    pub project: String,
    pub role: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ScimGroupMapping {
    pub name: String,
    pub role: Option<String>,
    pub access_scope: String,
    pub projects: Vec<ScimProjectGrant>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ScimGroupProjectRef {
    pub value: String,
    pub role: String,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ScimGroupExtension {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub role: Option<String>,
    #[serde(rename = "accessScope", default)]
    pub access_scope: String,
    #[serde(default)]
    pub projects: Vec<ScimGroupProjectRef>,
}

pub const SCIM_GROUP_EXTENSION_SQL: &str = "\
COALESCE(NULLIF(g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group','null'::jsonb),'{}'::jsonb) || \
jsonb_build_object('projects',COALESCE((SELECT jsonb_agg(jsonb_build_object('value',m.project_id,'role',m.role) ORDER BY m.project_id) \
FROM olp.scim_group_projects m WHERE m.group_id=g.id),'[]'::jsonb))";

pub async fn touch_scim_groups_for_project(
    tx: &mut Transaction<'_, Postgres>,
    project_id: &str,
) -> Result<(), AccessError> {
    let project_uuid = Uuid::parse_str(project_id).map_err(|_| Problem::not_found())?;
    sqlx::query(
        "UPDATE olp.scim_groups g SET etag = uuidv7(), updated_at = now() \
         WHERE EXISTS(SELECT 1 FROM olp.scim_group_projects m WHERE m.group_id = g.id AND m.project_id = $1)",
    )
    .bind(project_uuid)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

type GroupMappingRow = (String, Option<String>, String, Json<Vec<ScimProjectGrant>>);

pub async fn read_scim_group_mappings<'e, E>(
    executor: E,
) -> Result<Vec<ScimGroupMapping>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<GroupMappingRow> = sqlx::query_as(
        "SELECT g.document->>'displayName', \
                g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group'->>'role', \
                COALESCE(g.document->'urn:openllmproxy:params:scim:schemas:extension:2.0:Group'->>'accessScope', 'assigned'), \
                COALESCE((SELECT jsonb_agg(jsonb_build_object('project', p.name, 'role', m.role) ORDER BY p.name) \
                          FROM olp.scim_group_projects m \
                          JOIN olp.projects p ON p.id = m.project_id \
                          WHERE m.group_id = g.id), '[]'::jsonb) \
         FROM olp.scim_groups g \
         ORDER BY lower(g.document->>'displayName')",
    )
    .fetch_all(executor)
    .await?;
    Ok(rows
        .into_iter()
        .map(|(name, role, access_scope, projects)| ScimGroupMapping {
            name,
            role,
            access_scope,
            projects: projects.0,
        })
        .collect())
}
