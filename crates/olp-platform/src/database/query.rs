use std::future::Future;
use std::pin::Pin;

use olp_domain::problem::Problem;
use serde_json::{Map, Value};
use sqlx::{PgPool, Postgres, Transaction};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Pagination {
    pub limit: i64,
    pub before: Option<String>,
}

pub fn not_found_or(err: sqlx::Error) -> Result<sqlx::Error, Problem> {
    if matches!(err, sqlx::Error::RowNotFound) {
        Err(Problem::not_found())
    } else {
        Ok(err)
    }
}

pub fn is_unique_violation(err: &sqlx::Error, constraints: &[&str]) -> bool {
    is_sql_state(err, "23505", constraints)
}

pub fn is_foreign_key_violation(err: &sqlx::Error, constraints: &[&str]) -> bool {
    is_sql_state(err, "23503", constraints)
}

pub fn is_sql_state(err: &sqlx::Error, code: &str, constraints: &[&str]) -> bool {
    let sqlx::Error::Database(db_err) = err else {
        return false;
    };
    matches_pg_constraint(
        db_err.code().as_deref(),
        db_err.constraint(),
        code,
        constraints,
    )
}

fn matches_pg_constraint(
    actual_code: Option<&str>,
    actual_constraint: Option<&str>,
    want_code: &str,
    want_constraints: &[&str],
) -> bool {
    if actual_code != Some(want_code) {
        return false;
    }
    if want_constraints.is_empty() {
        return true;
    }
    actual_constraint.is_some_and(|name| want_constraints.contains(&name))
}

pub async fn with_tx<T, E, F>(pool: &PgPool, f: F) -> Result<T, E>
where
    E: From<sqlx::Error>,
    F: for<'a> FnOnce(
        &'a mut Transaction<'_, Postgres>,
    ) -> Pin<Box<dyn Future<Output = Result<T, E>> + Send + 'a>>,
{
    let mut tx = pool.begin().await?;
    let value = f(&mut tx).await?;
    tx.commit().await?;
    Ok(value)
}

pub async fn with_read_tx<T, E, F>(pool: &PgPool, f: F) -> Result<T, E>
where
    E: From<sqlx::Error>,
    F: for<'a> FnOnce(
        &'a mut Transaction<'_, Postgres>,
    ) -> Pin<Box<dyn Future<Output = Result<T, E>> + Send + 'a>>,
{
    let mut tx = pool.begin().await?;
    let value = f(&mut tx).await?;
    tx.rollback().await?;
    Ok(value)
}

pub async fn query_json(
    pool: &PgPool,
    sql: impl sqlx::SqlSafeStr,
) -> Result<Vec<Map<String, Value>>, sqlx::Error> {
    let rows: Vec<Value> = sqlx::query_scalar(sql).fetch_all(pool).await?;
    let mut items = Vec::with_capacity(rows.len());
    for value in rows {
        let Value::Object(map) = value else {
            return Err(sqlx::Error::Decode(
                "expected JSON object row from query_json".into(),
            ));
        };
        items.push(map);
    }
    Ok(items)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sql_state_constraint_matching_handles_unique_and_fk_filters() {
        assert!(matches_pg_constraint(
            Some("23505"),
            Some("projects_name"),
            "23505",
            &[]
        ));
        assert!(matches_pg_constraint(
            Some("23505"),
            Some("projects_name"),
            "23505",
            &["other", "projects_name"]
        ));
        assert!(!matches_pg_constraint(
            Some("23505"),
            Some("projects_name"),
            "23505",
            &["other"]
        ));
        assert!(!matches_pg_constraint(
            Some("23503"),
            Some("sinks_fk"),
            "23505",
            &[]
        ));
        assert!(matches_pg_constraint(
            Some("23503"),
            Some("sinks_fk"),
            "23503",
            &["sinks_fk"]
        ));
        assert!(!matches_pg_constraint(None, Some("sinks_fk"), "23503", &[]));
    }

    #[test]
    fn not_found_or_maps_row_not_found_to_problem_404() {
        let mapped = not_found_or(sqlx::Error::RowNotFound);
        assert_eq!(mapped.err(), Some(Problem::not_found()));

        let other = not_found_or(sqlx::Error::PoolTimedOut);
        assert!(other.is_ok());
    }
}
