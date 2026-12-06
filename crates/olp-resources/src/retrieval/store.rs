use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::database::{Pagination, is_unique_violation};
use serde::Serialize;
use sqlx::{PgPool, Postgres, Row, Transaction, postgres::PgRow};

use crate::retrieval::{
    RetrievalBinding, RetrievalBindingInput, RetrievalError, RetrievalRevisionDetail,
    normalize_input, provider_kind,
};

macro_rules! binding_select {
    ($tail:literal) => {
        concat!(
            "SELECT b.id::text, b.project_id::text, b.name, b.etag::text, \
             b.retired_at, v.id::text, v.revision, v.definition \
             FROM olp.retrieval_bindings b \
             JOIN olp.retrieval_binding_revisions v ON v.id = b.latest_revision_id ",
            $tail
        )
    };
}

#[derive(Serialize)]
struct StoredDef<'a> {
    #[serde(flatten)]
    input: &'a RetrievalBindingInput,
    provider_id: &'a str,
}

#[derive(Clone)]
pub struct RetrievalStore {
    pool: PgPool,
}

impl RetrievalStore {
    pub fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub const fn pool(&self) -> &PgPool {
        &self.pool
    }

    pub async fn load(&self, id: &str) -> Result<RetrievalBinding, RetrievalError> {
        let row = sqlx::query(binding_select!("WHERE b.id = $1::uuid"))
            .bind(id)
            .fetch_optional(&self.pool)
            .await?
            .ok_or(RetrievalError::NotFound)?;
        scan_binding(&row)
    }

    pub async fn load_for_update_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        id: &str,
    ) -> Result<RetrievalBinding, RetrievalError> {
        let row = sqlx::query(binding_select!("WHERE b.id = $1::uuid FOR UPDATE OF b"))
            .bind(id)
            .fetch_optional(&mut **tx)
            .await?
            .ok_or(RetrievalError::NotFound)?;
        scan_binding(&row)
    }

    pub async fn load_authorized(
        &self,
        id: &str,
        api_key_id: &str,
        project_id: Option<&str>,
    ) -> Result<RetrievalBinding, RetrievalError> {
        let binding = self.load(id).await?;
        if !binding.allows_caller(api_key_id, project_id) {
            return Err(RetrievalError::NotFound);
        }
        Ok(binding)
    }

    pub async fn find(
        &self,
        project_id: &str,
        name: &str,
    ) -> Result<RetrievalBinding, RetrievalError> {
        let row = sqlx::query(binding_select!(
            "WHERE b.project_id = $1::uuid AND lower(b.name) = lower($2) AND b.retired_at IS NULL"
        ))
        .bind(project_id)
        .bind(name)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(RetrievalError::NotFound)?;
        scan_binding(&row)
    }

    pub async fn list(&self) -> Result<Vec<RetrievalBinding>, RetrievalError> {
        let rows = sqlx::query(binding_select!(
            "WHERE b.retired_at IS NULL ORDER BY b.project_id, lower(b.name)"
        ))
        .fetch_all(&self.pool)
        .await?;
        rows.iter().map(scan_binding).collect()
    }

    pub async fn list_page(
        &self,
        page: &Pagination,
        all_projects: bool,
        projects: &[String],
    ) -> Result<Vec<RetrievalBinding>, RetrievalError> {
        let rows = sqlx::query(binding_select!(
            "WHERE b.retired_at IS NULL AND ($1::uuid IS NULL OR b.id < $1::uuid) \
             AND ($2 OR b.project_id = ANY($3::uuid[])) \
             ORDER BY b.id DESC LIMIT $4"
        ))
        .bind(page.before.as_deref())
        .bind(all_projects)
        .bind(projects)
        .bind(page.limit + 1)
        .fetch_all(&self.pool)
        .await?;
        rows.iter().map(scan_binding).collect()
    }

    pub async fn load_revision(
        &self,
        binding_id: &str,
        revision_id: &str,
    ) -> Result<RetrievalRevisionDetail, RetrievalError> {
        let row = sqlx::query(
            "SELECT definition, revision FROM olp.retrieval_binding_revisions \
             WHERE id = $1::uuid AND binding_id = $2::uuid",
        )
        .bind(revision_id)
        .bind(binding_id)
        .fetch_optional(&self.pool)
        .await?
        .ok_or(RetrievalError::NotFound)?;
        let raw: serde_json::Value = row.try_get(0)?;
        let revision: i64 = row.try_get(1)?;
        let definition: RetrievalBindingInput = serde_json::from_value(raw)?;
        Ok(RetrievalRevisionDetail {
            binding_id: binding_id.to_owned(),
            definition,
            id: revision_id.to_owned(),
            revision,
        })
    }

    pub async fn validate_authority_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        input: &RetrievalBindingInput,
    ) -> Result<String, RetrievalError> {
        let providers: Vec<String> = sqlx::query_scalar(
            "SELECT DISTINCT p.id::text FROM ( \
                 SELECT r.slug, r.project_id, v.targets, v.operations \
                 FROM olp.routes r JOIN olp.route_revisions v ON v.id = r.latest_revision_id \
                 WHERE r.state = 'active' \
                 UNION ALL \
                 SELECT d.slug, d.project_id, d.targets, d.operations \
                 FROM olp.route_drafts d WHERE d.state = 'draft' \
             ) r CROSS JOIN LATERAL jsonb_array_elements(r.targets) t \
             JOIN olp.providers p ON p.id = (t->>'provider_id')::uuid \
             WHERE r.slug = $1 AND r.project_id = $2::uuid AND t->>'id' = $3 \
               AND p.kind = $4 AND t->>'provider_model' = $5 \
               AND (p.project_id IS NULL OR p.project_id = $2::uuid) \
               AND r.operations ? 'retrieval'",
        )
        .bind(&input.route)
        .bind(&input.project_id)
        .bind(&input.target_id)
        .bind(provider_kind(&input.backend))
        .bind(&input.backend_resource)
        .fetch_all(&mut **tx)
        .await?;
        if providers.len() != 1 {
            return Err(Problem::invalid(
                "target_id",
                "Choose a retrieval target in this project's route or draft with the matching backend kind and resource.",
            )
            .into());
        }
        let count: i64 = sqlx::query_scalar(
            "SELECT count(*) FROM olp.api_keys \
             WHERE id = ANY($1::uuid[]) AND project_id = $2::uuid \
               AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())",
        )
        .bind(&input.key_grants)
        .bind(&input.project_id)
        .fetch_one(&mut **tx)
        .await?;
        if count != i64::try_from(input.key_grants.len()).unwrap_or(-1) {
            return Err(Problem::invalid(
                "key_grants",
                "Every grant must name an active API key in this project.",
            )
            .into());
        }
        Ok(providers[0].clone())
    }

    pub async fn save_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        actor: &str,
        current: Option<&RetrievalBinding>,
        input: &RetrievalBindingInput,
    ) -> Result<RetrievalBinding, RetrievalError> {
        let normalized = normalize_input(input)?;
        if let Some(existing) = current
            && (existing.retired_at.is_some() || existing.input.project_id != normalized.project_id)
        {
            return Err(Problem::invalid(
                "project_id",
                "The binding project is immutable and retired bindings cannot change.",
            )
            .into());
        }
        let provider_id = self.validate_authority_tx(tx, &normalized).await?;
        let (id, revision) = match current {
            Some(existing) => (existing.id.clone(), existing.revision + 1),
            None => (new_uuid_v7(), 1),
        };
        let next = RetrievalBinding {
            input: normalized,
            provider_id,
            id,
            revision_id: new_uuid_v7(),
            revision,
            etag: new_uuid_v7(),
            retired_at: None,
        };
        let raw = serde_json::to_value(StoredDef {
            input: &next.input,
            provider_id: &next.provider_id,
        })?;
        let res = if current.is_none() {
            sqlx::query(
                "INSERT INTO olp.retrieval_bindings(id,project_id,name,latest_revision_id,etag,created_by) \
                 VALUES($1::uuid,$2::uuid,$3,$4::uuid,$5::uuid,$6::uuid)",
            )
            .bind(&next.id)
            .bind(&next.input.project_id)
            .bind(&next.input.name)
            .bind(&next.revision_id)
            .bind(&next.etag)
            .bind(actor)
            .execute(&mut **tx)
            .await
        } else {
            sqlx::query(
                "UPDATE olp.retrieval_bindings SET name=$2, latest_revision_id=$3::uuid, etag=$4::uuid \
                 WHERE id=$1::uuid",
            )
            .bind(&next.id)
            .bind(&next.input.name)
            .bind(&next.revision_id)
            .bind(&next.etag)
            .execute(&mut **tx)
            .await
        };
        if let Err(err) = res {
            if is_unique_violation(&err, &[]) {
                return Err(RetrievalError::AlreadyExists);
            }
            return Err(RetrievalError::Database(err));
        }
        sqlx::query(
            "INSERT INTO olp.retrieval_binding_revisions(id,binding_id,revision,definition,created_by) \
             VALUES($1::uuid,$2::uuid,$3,$4,$5::uuid)",
        )
        .bind(&next.revision_id)
        .bind(&next.id)
        .bind(next.revision)
        .bind(&raw)
        .bind(actor)
        .execute(&mut **tx)
        .await?;
        Ok(next)
    }

    pub async fn mark_retired_tx(
        &self,
        tx: &mut Transaction<'_, Postgres>,
        id: &str,
        etag: &str,
    ) -> Result<(), RetrievalError> {
        sqlx::query(
            "UPDATE olp.retrieval_bindings SET retired_at = now(), etag = $2::uuid WHERE id = $1::uuid",
        )
        .bind(id)
        .bind(etag)
        .execute(&mut **tx)
        .await?;
        Ok(())
    }
}

fn scan_binding(row: &PgRow) -> Result<RetrievalBinding, RetrievalError> {
    let id: String = row.try_get(0)?;
    let project_id: String = row.try_get(1)?;
    let name: String = row.try_get(2)?;
    let etag: String = row.try_get(3)?;
    let retired_at = row.try_get(4)?;
    let revision_id: String = row.try_get(5)?;
    let revision: i64 = row.try_get(6)?;
    let raw: serde_json::Value = row.try_get(7)?;
    let mut input: RetrievalBindingInput = serde_json::from_value(raw.clone())?;
    let provider_id = raw
        .get("provider_id")
        .and_then(serde_json::Value::as_str)
        .unwrap_or_default()
        .to_owned();
    input.project_id = project_id;
    input.name = name;
    Ok(RetrievalBinding {
        input,
        provider_id,
        id,
        revision_id,
        revision,
        etag,
        retired_at,
    })
}
