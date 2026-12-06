use chrono::{DateTime, Utc};
use olp_domain::ids;
use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};
use sqlx::{PgConnection, PgPool, Row};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct InvestigationFilters {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub from: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub to: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_duration_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_ms: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tool: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InvestigationEvidence {
    pub kind: String,
    pub id: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InvestigationEvidenceView {
    pub kind: String,
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub run_id: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InvestigationInput {
    pub project_id: String,
    pub filters: Option<InvestigationFilters>,
    pub evidence: Option<Vec<InvestigationEvidence>>,
    pub summary: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Investigation {
    pub id: String,
    pub project_id: String,
    pub filters: InvestigationFilters,
    pub evidence: Vec<InvestigationEvidence>,
    pub summary: String,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct InvestigationDetail {
    pub id: String,
    pub project_id: String,
    pub filters: InvestigationFilters,
    pub evidence: Vec<InvestigationEvidenceView>,
    pub summary: String,
    pub created_at: DateTime<Utc>,
}

impl InvestigationInput {
    pub fn validate(&self) -> Result<(), Problem> {
        let Some(filters) = &self.filters else {
            return Err(Problem::invalid(
                "investigation",
                "Supply filters, up to 100 evidence references, and a summary of at most 4096 characters.",
            ));
        };
        let Some(evidence) = &self.evidence else {
            return Err(Problem::invalid(
                "investigation",
                "Supply filters, up to 100 evidence references, and a summary of at most 4096 characters.",
            ));
        };
        if !ids::valid(&self.project_id)
            || evidence.len() > 100
            || self.summary.chars().count() > 4096
            || self.summary.trim().is_empty()
        {
            return Err(Problem::invalid(
                "investigation",
                "Supply filters, up to 100 evidence references, and a summary of at most 4096 characters.",
            ));
        }
        if !valid_investigation_filters(filters) {
            return Err(Problem::invalid(
                "filters",
                "Use valid time, run, duration, error and tool filters.",
            ));
        }
        for item in evidence {
            if evidence_exists_query(&item.kind).is_none() || !ids::valid(&item.id) {
                return Err(Problem::invalid(
                    "evidence",
                    "Use a valid evidence kind and canonical UUID.",
                ));
            }
        }
        Ok(())
    }
}

pub fn valid_investigation_filters(filters: &InvestigationFilters) -> bool {
    let from = match filters.from.as_deref() {
        Some(v) => match DateTime::parse_from_rfc3339(v) {
            Ok(dt) => Some(dt),
            Err(_) => return false,
        },
        None => None,
    };
    let to = match filters.to.as_deref() {
        Some(v) => match DateTime::parse_from_rfc3339(v) {
            Ok(dt) => Some(dt),
            Err(_) => return false,
        },
        None => None,
    };
    if let (Some(f), Some(t)) = (from, to)
        && f > t
    {
        return false;
    }
    if filters.run_id.as_deref().is_some_and(|id| !ids::valid(id)) {
        return false;
    }
    if filters.min_duration_ms.is_some_and(|v| v < 0)
        || filters.max_duration_ms.is_some_and(|v| v < 0)
    {
        return false;
    }
    if let (Some(min_ms), Some(max_ms)) = (filters.min_duration_ms, filters.max_duration_ms)
        && min_ms > max_ms
    {
        return false;
    }
    filters
        .tool
        .as_deref()
        .is_none_or(|t| !t.trim().is_empty() && t.chars().count() <= 256)
}

pub fn evidence_exists_query(kind: &str) -> Option<&'static str> {
    match kind {
        "run" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.agent_runs WHERE id=$1::uuid AND project_id=$2::uuid)",
        ),
        "step" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.agent_steps s JOIN olp.agent_runs r ON r.id=s.run_id WHERE s.id=$1::uuid AND r.project_id=$2::uuid)",
        ),
        "approval" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.agent_approvals WHERE id=$1::uuid AND project_id=$2::uuid)",
        ),
        "span" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.trace_spans WHERE id=$1::uuid AND project_id=$2::uuid)",
        ),
        "task" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.a2a_tasks WHERE id=$1::uuid AND project_id=$2::uuid)",
        ),
        "delegation" => Some(
            "SELECT EXISTS(SELECT 1 FROM olp.agent_delegations WHERE id=$1::uuid AND project_id=$2::uuid)",
        ),
        _ => None,
    }
}

pub struct InvestigationStore {
    pool: PgPool,
}

impl InvestigationStore {
    pub const fn new(pool: PgPool) -> Self {
        Self { pool }
    }

    pub async fn validate_evidence_tx(
        conn: &mut PgConnection,
        project_id: &str,
        evidence: &InvestigationEvidence,
    ) -> Result<(), Problem> {
        let Some(query) = evidence_exists_query(&evidence.kind) else {
            return Err(Problem::invalid(
                "evidence",
                "Use a valid evidence kind and canonical UUID.",
            ));
        };
        let exists: bool = sqlx::query_scalar(query)
            .bind(&evidence.id)
            .bind(project_id)
            .fetch_one(conn)
            .await
            .map_err(|_| Problem::fail(503, "unavailable", "Database unavailable."))?;
        if !exists {
            return Err(Problem::invalid(
                "evidence",
                "Evidence must exist in the investigation project.",
            ));
        }
        Ok(())
    }

    pub async fn create_tx(
        conn: &mut PgConnection,
        input: &InvestigationInput,
    ) -> Result<Investigation, Problem> {
        input.validate()?;
        let filters = input
            .filters
            .as_ref()
            .ok_or_else(|| Problem::invalid("filters", "Supply investigation filters."))?;
        let evidence = input
            .evidence
            .as_ref()
            .ok_or_else(|| Problem::invalid("evidence", "Supply investigation evidence."))?;
        if let Some(run_id) = filters.run_id.as_deref() {
            Self::validate_evidence_tx(
                conn,
                &input.project_id,
                &InvestigationEvidence {
                    kind: "run".to_owned(),
                    id: run_id.to_owned(),
                },
            )
            .await?;
        }
        for item in evidence {
            Self::validate_evidence_tx(conn, &input.project_id, item).await?;
        }
        let id = ids::new_uuid_v7();
        let filters_json = serde_json::to_value(filters)
            .map_err(|_| Problem::invalid("filters", "Invalid filters."))?;
        let evidence_json = serde_json::to_value(evidence)
            .map_err(|_| Problem::invalid("evidence", "Invalid evidence."))?;
        let row = sqlx::query(
            "INSERT INTO olp.investigations(id,project_id,filters,evidence,summary)
             VALUES($1::uuid,$2::uuid,$3,$4,$5)
             RETURNING id::text,project_id::text,filters,evidence,summary,created_at",
        )
        .bind(&id)
        .bind(&input.project_id)
        .bind(filters_json)
        .bind(evidence_json)
        .bind(&input.summary)
        .fetch_one(conn)
        .await
        .map_err(|_| Problem::fail(503, "unavailable", "Database unavailable."))?;
        scan_investigation(&row)
            .map_err(|_| Problem::fail(503, "unavailable", "Database unavailable."))
    }

    pub async fn get_detail(&self, id: &str) -> Result<Option<InvestigationDetail>, sqlx::Error> {
        let Some(row) = sqlx::query(
            "SELECT id::text,project_id::text,filters,evidence,summary,created_at
             FROM olp.investigations WHERE id=$1::uuid",
        )
        .bind(id)
        .fetch_optional(&self.pool)
        .await?
        else {
            return Ok(None);
        };
        let item = scan_investigation(&row)?;
        let evidence_json =
            serde_json::to_value(&item.evidence).unwrap_or(serde_json::Value::Array(Vec::new()));
        let ev_rows = sqlx::query(
            "SELECT ref.value->>'kind' AS kind,ref.value->>'id' AS id,
             COALESCE(COALESCE(run.id,approval.run_id,span.run_id)::text,'') AS run_id
             FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS ref(value,position)
             LEFT JOIN olp.agent_steps step ON ref.value->>'kind'='step' AND step.id=(ref.value->>'id')::uuid
             LEFT JOIN olp.agent_runs run ON run.id=step.run_id AND run.project_id=$2::uuid
             LEFT JOIN olp.agent_approvals approval ON ref.value->>'kind'='approval' AND approval.id=(ref.value->>'id')::uuid AND approval.project_id=$2::uuid
             LEFT JOIN olp.trace_spans span ON ref.value->>'kind'='span' AND span.id=(ref.value->>'id')::uuid AND span.project_id=$2::uuid
             ORDER BY ref.position",
        )
        .bind(evidence_json)
        .bind(&item.project_id)
        .fetch_all(&self.pool)
        .await?;
        let mut views = Vec::with_capacity(ev_rows.len());
        for r in ev_rows {
            views.push(InvestigationEvidenceView {
                kind: r.try_get(0)?,
                id: r.try_get(1)?,
                run_id: r.try_get(2)?,
            });
        }
        Ok(Some(InvestigationDetail {
            id: item.id,
            project_id: item.project_id,
            filters: item.filters,
            evidence: views,
            summary: item.summary,
            created_at: item.created_at,
        }))
    }

    pub async fn list(
        &self,
        before: &str,
        all_projects: bool,
        project_ids: &[String],
        project_filter: &str,
        limit: i64,
    ) -> Result<Vec<Investigation>, sqlx::Error> {
        let rows = sqlx::query(
            "SELECT id::text,project_id::text,filters,evidence,summary,created_at
             FROM olp.investigations
             WHERE id<$1::uuid AND ($2 OR project_id=ANY($3::uuid[])) AND ($4='' OR project_id=NULLIF($4,'')::uuid)
             ORDER BY id DESC LIMIT $5",
        )
        .bind(before)
        .bind(all_projects)
        .bind(project_ids)
        .bind(project_filter)
        .bind(limit)
        .fetch_all(&self.pool)
        .await?;
        let mut out = Vec::with_capacity(rows.len());
        for row in &rows {
            out.push(scan_investigation(row)?);
        }
        Ok(out)
    }
}

fn scan_investigation(row: &sqlx::postgres::PgRow) -> Result<Investigation, sqlx::Error> {
    let filters_val: serde_json::Value = row.try_get(2)?;
    let evidence_val: serde_json::Value = row.try_get(3)?;
    let filters: InvestigationFilters = serde_json::from_value(filters_val).unwrap_or_default();
    let evidence: Vec<InvestigationEvidence> =
        serde_json::from_value(evidence_val).unwrap_or_default();
    Ok(Investigation {
        id: row.try_get(0)?,
        project_id: row.try_get(1)?,
        filters,
        evidence,
        summary: row.try_get(4)?,
        created_at: row.try_get(5)?,
    })
}
