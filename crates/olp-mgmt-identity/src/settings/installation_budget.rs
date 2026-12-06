use std::fs::File;
use std::io::Read as _;
use std::path::Path;

use olp_access::{AccessError, Operation, Principal};
use olp_domain::authority::BudgetPolicy;
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_limits::ledger::ensure_aggregate_budget;
use olp_platform::database::set_installation_budget_policy;
use sqlx::types::Json;
use sqlx::{PgExecutor, Postgres, Transaction};
use uuid::Uuid;

const ZONEINFO_DIR: &str = "/usr/share/zoneinfo";
const TZIF_MAGIC: &[u8; 4] = b"TZif";

pub fn validate_budget_time_zone(name: &str) -> Result<(), Problem> {
    if !is_valid_iana_zone_syntax(name) {
        return Err(Problem::invalid("value", "Use a supported IANA time zone."));
    }
    if Path::new(ZONEINFO_DIR).is_dir() {
        if is_tzif_zone_file(ZONEINFO_DIR, name) {
            return Ok(());
        }
        return Err(Problem::invalid("value", "Use a supported IANA time zone."));
    }
    if matches!(name, "UTC" | "GMT" | "Etc/UTC" | "Etc/GMT") {
        return Ok(());
    }
    Err(Problem::invalid("value", "Use a supported IANA time zone."))
}

fn is_valid_iana_zone_syntax(name: &str) -> bool {
    if name.is_empty()
        || name.len() > 128
        || name == "Local"
        || name == "localtime"
        || name == "posixrules"
        || name.starts_with('/')
        || name.ends_with('/')
        || name.contains("..")
        || name.contains("//")
        || name.contains('\\')
    {
        return false;
    }
    for segment in name.split('/') {
        if segment.is_empty() || segment == "." || segment == ".." {
            return false;
        }
        if matches!(segment, "posix" | "right") {
            return false;
        }
        if !segment
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-' | b'+' | b'.'))
        {
            return false;
        }
    }
    true
}

fn is_tzif_zone_file(root: &str, name: &str) -> bool {
    let candidate = Path::new(root).join(name);
    let Ok(meta) = std::fs::metadata(&candidate) else {
        return false;
    };
    if !meta.is_file() {
        return false;
    }
    let Ok(mut file) = File::open(&candidate) else {
        return false;
    };
    let mut magic = [0_u8; 4];
    file.read_exact(&mut magic).is_ok() && &magic == TZIF_MAGIC
}

pub fn normalized_budget(policy: Option<&BudgetPolicy>) -> Option<&BudgetPolicy> {
    policy.filter(|p| p.is_limited())
}

pub async fn set_installation_budget(
    tx: &mut Transaction<'_, Postgres>,
    id: &str,
    policy: Option<&BudgetPolicy>,
) -> Result<String, AccessError> {
    if policy.is_some_and(BudgetPolicy::is_limited) {
        ensure_aggregate_budget(&mut *tx, "installation", id)
            .await
            .map_err(|_| AccessError::Unexpected("aggregate_budget_failed"))?;
    }
    let encoded = serde_json::to_string(&policy)
        .map_err(|_| AccessError::Unexpected("budget_policy_marshal_failed"))?;
    let id_uuid = Uuid::parse_str(id).map_err(|_| Problem::not_found())?;
    let etag = new_uuid_v7();
    set_installation_budget_policy(tx, id_uuid, &encoded, &etag).await?;
    Ok(etag)
}

pub async fn apply_installation_budget(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    desired: Option<&BudgetPolicy>,
) -> Result<bool, AccessError> {
    let Some(desired) = desired else {
        return Ok(false);
    };
    let normalized = normalized_budget(Some(desired));
    let (id, current): (String, Option<Json<BudgetPolicy>>) = sqlx::query_as(
        "SELECT id::text, budget_policy FROM olp.installation WHERE singleton FOR UPDATE",
    )
    .fetch_one(&mut **tx)
    .await?;
    let current_policy = current.as_ref().map(|j| &j.0);
    if normalized_budget(current_policy) == normalized {
        return Ok(false);
    }
    principal.authorize(Operation::Settings)?;
    let _ = set_installation_budget(tx, &id, normalized).await?;
    Ok(true)
}

pub async fn apply_budget_time_zone(
    tx: &mut Transaction<'_, Postgres>,
    principal: &Principal,
    desired: Option<&str>,
) -> Result<(), AccessError> {
    let Some(desired) = desired else {
        return Ok(());
    };
    let current: String = sqlx::query_scalar(
        "SELECT value FROM olp.settings WHERE key = 'budgets.time_zone' FOR UPDATE",
    )
    .fetch_one(&mut **tx)
    .await?;
    if current == desired {
        return Ok(());
    }
    principal.authorize(Operation::Settings)?;
    sqlx::query("SELECT olp.schedule_budget_zone($1, now())")
        .bind(desired)
        .execute(&mut **tx)
        .await?;
    let etag = Uuid::now_v7();
    let user_uuid = Uuid::parse_str(principal.user_id())
        .map_err(|_| AccessError::Unexpected("invalid_principal_user_id"))?;
    sqlx::query(
        "UPDATE olp.settings SET value = $1, etag = $2, updated_by = $3, updated_at = now() \
         WHERE key = 'budgets.time_zone'",
    )
    .bind(desired)
    .bind(etag)
    .bind(user_uuid)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn read_budget_time_zone<'e, E>(executor: E) -> Result<String, AccessError>
where
    E: PgExecutor<'e>,
{
    let zone: String = sqlx::query_scalar(
        "SELECT COALESCE((SELECT value FROM olp.settings WHERE key = 'budgets.time_zone'), 'UTC')",
    )
    .fetch_one(executor)
    .await?;
    Ok(zone)
}

pub async fn read_installation_budget<'e, E>(
    executor: E,
) -> Result<Option<BudgetPolicy>, AccessError>
where
    E: PgExecutor<'e>,
{
    let policy: Option<Json<BudgetPolicy>> =
        sqlx::query_scalar("SELECT budget_policy FROM olp.installation WHERE singleton")
            .fetch_one(executor)
            .await?;
    Ok(policy.map(|j| j.0))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_budget_time_zones() {
        for zone in ["UTC", "Europe/Berlin", "America/New_York"] {
            assert!(
                validate_budget_time_zone(zone).is_ok(),
                "{zone:?} should be accepted"
            );
        }
        for zone in [
            "",
            "Local",
            "localtime",
            "posixrules",
            "/usr/share/zoneinfo/UTC",
            "../UTC",
            "Not/AZone",
            "zone.tab",
            "America",
        ] {
            assert!(
                validate_budget_time_zone(zone).is_err(),
                "{zone:?} should be rejected"
            );
        }
    }
}
