use chrono::{DateTime, Utc};
use olp_domain::attribution;
use olp_domain::code::{
    Allowance, HealthObservation, Identity, Refusal, Route, validate_allowance_charge,
};
use olp_domain::ids;

use crate::adapter::{Classification, CooldownScope};
use crate::contract::{Outcome, empty_allowance};
use crate::cooldowns::{CooldownClass, merge_allowance};
use crate::sessions::{SessionError, Store};

pub fn is_valid_refusal_reason(code: &str) -> bool {
    let Some(rest) = code.strip_prefix("code_") else {
        return false;
    };
    !rest.is_empty()
        && rest.len() <= 80
        && rest
            .bytes()
            .all(|byte| byte.is_ascii_lowercase() || byte == b'_')
}

impl Store {
    pub async fn observe_allowance(
        &self,
        account: &str,
        allowance: &Allowance,
    ) -> Result<(), SessionError> {
        allowance
            .validate()
            .map_err(|msg| SessionError::Other(msg.to_owned()))?;
        let mut tx = self.pool.begin().await?;
        let document: Option<serde_json::Value> = sqlx::query_scalar(
            "SELECT allowance FROM olp.code_accounts WHERE id=$1::uuid FOR UPDATE",
        )
        .bind(account)
        .fetch_one(&mut *tx)
        .await?;
        let current = document
            .map(serde_json::from_value::<Allowance>)
            .transpose()?
            .unwrap_or_else(|| empty_allowance(DateTime::<Utc>::UNIX_EPOCH));
        let merged = merge_allowance(&current, allowance);
        merged
            .validate()
            .map_err(|msg| SessionError::Other(msg.to_owned()))?;
        let encoded = serde_json::to_value(&merged)?;
        sqlx::query("UPDATE olp.code_accounts SET allowance=$2 WHERE id=$1::uuid")
            .bind(account)
            .bind(encoded)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        Ok(())
    }

    pub async fn observe_health(
        &self,
        account_id: &str,
        observation: &HealthObservation,
    ) -> Result<(), SessionError> {
        observation.validate()?;
        sqlx::query(
            "UPDATE olp.code_accounts SET health=$2,health_observed_at=$3,\
            unavailable_until=CASE WHEN $2='healthy' THEN NULL \
                ELSE greatest(unavailable_until,coalesce($4::timestamptz,$3::timestamptz+interval '1 minute')) END \
            WHERE id=$1::uuid AND (health_observed_at IS NULL OR health_observed_at<$3) \
            AND ($2<>'healthy' OR unavailable_until IS NULL OR unavailable_until<=now())",
        )
        .bind(account_id)
        .bind(&observation.status)
        .bind(observation.observed_at)
        .bind(observation.retry_at)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn observe_cooldown(
        &self,
        account: &str,
        until: DateTime<Utc>,
    ) -> Result<(), SessionError> {
        sqlx::query(
            "UPDATE olp.code_accounts SET unavailable_until=greatest(unavailable_until,$2) WHERE id=$1::uuid",
        )
        .bind(account)
        .bind(until)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn observe_cooldown_class(
        &self,
        account_id: &str,
        model: &str,
        classification: &Classification,
        observed_at: DateTime<Utc>,
    ) -> Result<(), SessionError> {
        let Some(retry_at) = classification.retry_at else {
            return Err(Refusal::new(400, "code_cooldown_invalid").into());
        };
        if classification.scope == CooldownScope::Model && model.is_empty() {
            return Err(Refusal::new(400, "code_cooldown_invalid").into());
        }
        let stored_model = (classification.scope == CooldownScope::Model).then_some(model);
        sqlx::query(
            "INSERT INTO olp.code_account_cooldowns(account_id,model,class,retry_at,observed_at) VALUES($1::uuid,$2,$3,$4,$5) \
            ON CONFLICT (account_id, (coalesce(model, ''))) DO UPDATE SET \
                class=CASE WHEN excluded.retry_at>=code_account_cooldowns.retry_at THEN excluded.class ELSE code_account_cooldowns.class END, \
                observed_at=CASE WHEN excluded.retry_at>=code_account_cooldowns.retry_at THEN excluded.observed_at ELSE code_account_cooldowns.observed_at END, \
                retry_at=greatest(code_account_cooldowns.retry_at,excluded.retry_at)",
        )
        .bind(account_id)
        .bind(stored_model)
        .bind(classification.class.as_str())
        .bind(retry_at)
        .bind(observed_at)
        .execute(&self.pool)
        .await?;
        if classification.scope != CooldownScope::Credential {
            return Ok(());
        }
        let status = if classification.class == CooldownClass::Quota {
            "quota_limited"
        } else {
            "unavailable"
        };
        self.observe_health(
            account_id,
            &HealthObservation {
                status: status.to_owned(),
                observed_at,
                retry_at: Some(retry_at),
            },
        )
        .await
    }

    pub async fn observe_allowance_charge(
        &self,
        attempt_id: &str,
        charge: &[u8],
    ) -> Result<(), SessionError> {
        validate_allowance_charge(charge).map_err(|msg| SessionError::Other(msg.to_owned()))?;
        let value: serde_json::Value = serde_json::from_slice(charge)?;
        sqlx::query(
            "UPDATE olp.code_attempts SET allowance_charge=$2 WHERE id=$1::uuid AND paid_binding_id IS NULL",
        )
        .bind(attempt_id)
        .bind(value)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn observe_outcome(
        &self,
        attempt_id: &str,
        outcome: &Outcome,
    ) -> Result<(), SessionError> {
        outcome
            .validate()
            .map_err(|msg| SessionError::Other(msg.to_owned()))?;
        sqlx::query(
            "UPDATE olp.code_attempts SET \
            upstream_status=coalesce($2,upstream_status),outcome_origin=$3,outcome=$4,outcome_observed_at=$5 \
            WHERE id=$1::uuid AND (outcome_observed_at IS NULL OR outcome_observed_at<=$5) \
            AND (outcome IS NULL OR outcome='headers' OR \
              (outcome IN ('interrupted','canceled','transport_error') AND $3='upstream' AND $4<>'headers')) \
            AND (state<>'prepared' OR $3<>'upstream')",
        )
        .bind(attempt_id)
        .bind(outcome.upstream_status)
        .bind(&outcome.origin)
        .bind(&outcome.kind)
        .bind(outcome.observed_at)
        .execute(&self.pool)
        .await?;
        Ok(())
    }

    pub async fn observe_reference(
        &self,
        attempt_id: &str,
        external_id: &str,
    ) -> Result<(), SessionError> {
        let probe = Identity {
            conversation: external_id.to_owned(),
            parent: String::new(),
        };
        if probe.validate().is_err() {
            return Err(Refusal::new(400, "code_response_reference_invalid").into());
        }
        sqlx::query("SELECT olp.observe_code_reference($1::uuid,$2)")
            .bind(attempt_id)
            .bind(external_id)
            .execute(&self.pool)
            .await?;
        Ok(())
    }

    pub async fn record_refusal(
        &self,
        route: &Route,
        key_id: &str,
        digest: &str,
        code: &str,
    ) -> Result<(), SessionError> {
        if !digest.is_empty() && !attribution::valid_end_user_digest(digest) {
            return Err(Refusal::new(400, "code_end_user_invalid").into());
        }
        if !is_valid_refusal_reason(code) {
            return Err(Refusal::new(400, "code_refusal_invalid").into());
        }
        sqlx::query(
            "INSERT INTO olp.code_refusals(id,project_id,route_id,api_key_id,code,end_user_digest) \
            SELECT $1::uuid,$2::uuid,$3::uuid,k.id,$5,$6 FROM olp.api_keys k WHERE k.id=$4::uuid AND k.project_id=$2::uuid",
        )
        .bind(ids::new_uuid_v7())
        .bind(&route.project_id)
        .bind(&route.id)
        .bind(key_id)
        .bind(code)
        .bind(digest)
        .execute(&self.pool)
        .await?;
        Ok(())
    }
}
