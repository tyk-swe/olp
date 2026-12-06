use std::collections::BTreeMap;

use olp_access::AccessError;
use olp_domain::problem::Problem;
use sqlx::PgExecutor;
use uuid::Uuid;

pub async fn read_project_names<'e, E>(executor: E) -> Result<BTreeMap<String, String>, AccessError>
where
    E: PgExecutor<'e>,
{
    read_names(executor, "SELECT id::text, name FROM olp.projects").await
}

pub async fn read_organization_names<'e, E>(
    executor: E,
) -> Result<BTreeMap<String, String>, AccessError>
where
    E: PgExecutor<'e>,
{
    read_names(executor, "SELECT id::text, name FROM olp.organizations").await
}

pub async fn organization_name<'e, E>(executor: E, id: &str) -> Result<String, AccessError>
where
    E: PgExecutor<'e>,
{
    let uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let name: String = sqlx::query_scalar("SELECT name FROM olp.organizations WHERE id = $1")
        .bind(uuid)
        .fetch_one(executor)
        .await?;
    Ok(name)
}

async fn read_names<'e, E>(
    executor: E,
    query: &'static str,
) -> Result<BTreeMap<String, String>, AccessError>
where
    E: PgExecutor<'e>,
{
    let rows: Vec<(String, String)> = sqlx::query_as(query).fetch_all(executor).await?;
    Ok(rows.into_iter().collect())
}
