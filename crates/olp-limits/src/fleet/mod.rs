pub mod tracker;

use std::collections::HashMap;
use std::time::Duration;

use chrono::{DateTime, Utc};
use redis::Value;
use serde::{Deserialize, Serialize};

use crate::owners::hyphenated_uuid;
use crate::scripts::{Runner, Usage};
use crate::types::{LimitsError, valid_lookup};

pub use tracker::{
    AttemptClass, AttemptRecord, CIRCUIT_OPEN_FOR, CREDENTIAL_COOLDOWN, CircuitTracker,
    FleetMirror, cooldown_duration,
};

const UNVERSIONED_CREDENTIAL: &str = "00000000-0000-0000-0000-000000000000";
const HEALTH_RETENTION_MS: i64 = 24 * 60 * 60 * 1000;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ProbeStatus {
    Healthy,
    Unhealthy,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProbeResult {
    pub status: ProbeStatus,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub class: String,
    pub model: String,
    pub observed_at: DateTime<Utc>,
    pub latency_ms: i64,
}

pub fn credential_scope(provider_id: &str, credential_id: Option<&str>, generation: i64) -> String {
    let credential = credential_id.unwrap_or(UNVERSIONED_CREDENTIAL);
    let scope = format!(
        "{}:{}",
        hyphenated_uuid(provider_id),
        hyphenated_uuid(credential)
    );
    if generation == 0 {
        scope
    } else {
        format!("{scope}:{generation}")
    }
}

pub fn slot_scope(slot_id: &str) -> String {
    format!("slot:{}", hyphenated_uuid(slot_id))
}

#[derive(Clone)]
pub struct State {
    scripts: Runner,
}

impl State {
    pub const fn new(scripts: Runner) -> Self {
        Self { scripts }
    }

    fn cooldown_key(&self, scope: &str) -> String {
        self.scripts.key(&format!("provider-cooldown:{scope}"))
    }

    fn health_key(&self, name: &str) -> String {
        self.scripts.key(&format!("health:{name}"))
    }

    pub async fn usage(&self, lookup: &str) -> Result<Usage, LimitsError> {
        if !valid_lookup(lookup) {
            return Err(LimitsError::invalid(
                "lookup ID must be 8-40 ASCII letters, digits, or underscores",
            ));
        }
        self.scripts.usage(lookup).await
    }

    pub async fn cooldown(&self, scope: &str, duration: Duration) -> Result<(), LimitsError> {
        if duration.is_zero() {
            let args = [String::from("DEL"), self.cooldown_key(scope)];
            let _ = self.scripts.do_args(&args).await?;
            return Ok(());
        }
        self.scripts
            .cooldown(&self.cooldown_key(scope), duration)
            .await
    }

    pub async fn publish_cooldown(
        &self,
        scope: &str,
        until: Option<DateTime<Utc>>,
    ) -> Result<(), LimitsError> {
        let key = self.health_key("cooldowns");
        let Some(until) = until else {
            let args = [String::from("ZREM"), key, scope.to_owned()];
            let _ = self.scripts.do_args(&args).await?;
            return Ok(());
        };
        let zadd = [
            String::from("ZADD"),
            key.clone(),
            String::from("GT"),
            until.timestamp_millis().to_string(),
            scope.to_owned(),
        ];
        let _ = self.scripts.do_args(&zadd).await?;
        let pexpire = [
            String::from("PEXPIRE"),
            key,
            HEALTH_RETENTION_MS.to_string(),
        ];
        let _ = self.scripts.do_args(&pexpire).await?;
        Ok(())
    }

    pub async fn cooldowns(
        &self,
        now: DateTime<Utc>,
    ) -> Result<HashMap<String, DateTime<Utc>>, LimitsError> {
        let key = self.health_key("cooldowns");
        let now_ms = now.timestamp_millis().to_string();
        let prune = [
            String::from("ZREMRANGEBYSCORE"),
            key.clone(),
            String::from("-inf"),
            now_ms.clone(),
        ];
        let _ = self.scripts.do_args(&prune).await;
        let query = [
            String::from("ZRANGEBYSCORE"),
            key,
            format!("({now_ms}"),
            String::from("+inf"),
            String::from("WITHSCORES"),
        ];
        let value = self.scripts.do_args(&query).await?;
        if matches!(value, Value::Nil) {
            return Ok(HashMap::new());
        }
        let Value::Array(items) = value else {
            return Err(LimitsError::UnexpectedResponse);
        };
        parse_scored_cooldowns(&items, now)
    }

    pub async fn cooling(&self, scopes: &[&str]) -> Result<bool, LimitsError> {
        if scopes.is_empty() {
            return Ok(false);
        }
        let mut command = Vec::with_capacity(1 + scopes.len());
        command.push(String::from("EXISTS"));
        for scope in scopes {
            command.push(self.cooldown_key(scope));
        }
        let value = self.scripts.do_args(&command).await?;
        let Value::Int(existing) = value else {
            return Err(LimitsError::UnexpectedResponse);
        };
        if existing < 0 {
            return Err(LimitsError::UnexpectedResponse);
        }
        Ok(existing > 0)
    }

    pub async fn publish_circuit(
        &self,
        provider_id: &str,
        until: Option<DateTime<Utc>>,
    ) -> Result<(), LimitsError> {
        let key = self.health_key("circuits");
        let Some(until) = until else {
            let args = [String::from("HDEL"), key, provider_id.to_owned()];
            let _ = self.scripts.do_args(&args).await?;
            return Ok(());
        };
        self.store_hash_field(&key, provider_id, &until.timestamp_millis().to_string())
            .await
    }

    pub async fn circuits(
        &self,
        now: DateTime<Utc>,
    ) -> Result<HashMap<String, DateTime<Utc>>, LimitsError> {
        let fields = self.read_hash(&self.health_key("circuits")).await?;
        let mut open = HashMap::with_capacity(fields.len());
        for (provider, raw) in fields {
            let ms = raw
                .parse::<i64>()
                .map_err(|_| LimitsError::UnexpectedResponse)?;
            let Some(until) = DateTime::from_timestamp_millis(ms) else {
                return Err(LimitsError::UnexpectedResponse);
            };
            if until > now {
                open.insert(provider, until);
            }
        }
        Ok(open)
    }

    pub async fn claim_probe(&self, target: &str, ttl: Duration) -> Result<bool, LimitsError> {
        let ms = i64::try_from(ttl.as_millis()).unwrap_or(i64::MAX).max(1);
        let args = [
            String::from("SET"),
            self.health_key(&format!("probe:{target}")),
            String::from("1"),
            String::from("NX"),
            String::from("PX"),
            ms.to_string(),
        ];
        let value = self.scripts.do_args(&args).await?;
        Ok(!matches!(value, Value::Nil))
    }

    pub async fn record_probe(
        &self,
        provider_id: &str,
        result: &ProbeResult,
    ) -> Result<(), LimitsError> {
        let encoded = serde_json::to_string(result).map_err(|_| LimitsError::UnexpectedResponse)?;
        self.store_hash_field(&self.health_key("probes"), provider_id, &encoded)
            .await
    }

    pub async fn probes(&self) -> Result<HashMap<String, ProbeResult>, LimitsError> {
        let fields = self.read_hash(&self.health_key("probes")).await?;
        let mut results = HashMap::with_capacity(fields.len());
        for (provider, raw) in fields {
            let parsed: ProbeResult =
                serde_json::from_str(&raw).map_err(|_| LimitsError::UnexpectedResponse)?;
            results.insert(provider, parsed);
        }
        Ok(results)
    }

    async fn store_hash_field(
        &self,
        key: &str,
        field: &str,
        value: &str,
    ) -> Result<(), LimitsError> {
        let hset = [
            String::from("HSET"),
            key.to_owned(),
            field.to_owned(),
            value.to_owned(),
        ];
        let _ = self.scripts.do_args(&hset).await?;
        let pexpire = [
            String::from("PEXPIRE"),
            key.to_owned(),
            HEALTH_RETENTION_MS.to_string(),
        ];
        let _ = self.scripts.do_args(&pexpire).await?;
        Ok(())
    }

    async fn read_hash(&self, key: &str) -> Result<HashMap<String, String>, LimitsError> {
        let args = [String::from("HGETALL"), key.to_owned()];
        let value = self.scripts.do_args(&args).await?;
        match value {
            Value::Nil => Ok(HashMap::new()),
            Value::Map(entries) => {
                let mut fields = HashMap::with_capacity(entries.len());
                for (k, v) in entries {
                    let key_str = value_as_utf8(&k).ok_or(LimitsError::UnexpectedResponse)?;
                    let val_str = value_as_utf8(&v).ok_or(LimitsError::UnexpectedResponse)?;
                    fields.insert(key_str, val_str);
                }
                Ok(fields)
            }
            Value::Array(items) => {
                if !items.len().is_multiple_of(2) {
                    return Err(LimitsError::UnexpectedResponse);
                }
                let mut fields = HashMap::with_capacity(items.len() / 2);
                let (pairs, _) = items.as_chunks::<2>();
                for pair in pairs {
                    let key_str = value_as_utf8(&pair[0]).ok_or(LimitsError::UnexpectedResponse)?;
                    let val_str = value_as_utf8(&pair[1]).ok_or(LimitsError::UnexpectedResponse)?;
                    fields.insert(key_str, val_str);
                }
                Ok(fields)
            }
            _ => Err(LimitsError::UnexpectedResponse),
        }
    }
}

fn parse_scored_cooldowns(
    items: &[Value],
    now: DateTime<Utc>,
) -> Result<HashMap<String, DateTime<Utc>>, LimitsError> {
    if items.is_empty() {
        return Ok(HashMap::new());
    }
    if matches!(items[0], Value::Array(_)) {
        let mut active = HashMap::with_capacity(items.len());
        for entry in items {
            let Value::Array(pair) = entry else {
                return Err(LimitsError::UnexpectedResponse);
            };
            if pair.len() != 2 {
                return Err(LimitsError::UnexpectedResponse);
            }
            let (scope, ms) =
                parse_score_pair(&pair[0], &pair[1]).ok_or(LimitsError::UnexpectedResponse)?;
            if let Some(until) = DateTime::from_timestamp_millis(ms)
                && until > now
            {
                active.insert(scope, until);
            }
        }
        return Ok(active);
    }
    if !items.len().is_multiple_of(2) {
        return Err(LimitsError::UnexpectedResponse);
    }
    let mut active = HashMap::with_capacity(items.len() / 2);
    let (pairs, _) = items.as_chunks::<2>();
    for pair in pairs {
        let (scope, ms) =
            parse_score_pair(&pair[0], &pair[1]).ok_or(LimitsError::UnexpectedResponse)?;
        if let Some(until) = DateTime::from_timestamp_millis(ms)
            && until > now
        {
            active.insert(scope, until);
        }
    }
    Ok(active)
}

#[allow(clippy::cast_possible_truncation)]
fn parse_score_pair(raw_member: &Value, raw_millis: &Value) -> Option<(String, i64)> {
    let scope = value_as_utf8(raw_member)?;
    let ms = match raw_millis {
        Value::Int(n) => *n,
        Value::Double(f) if f.is_finite() => f.round() as i64,
        other => {
            let text = value_as_utf8(other)?;
            if let Ok(parsed) = text.parse::<i64>() {
                parsed
            } else {
                let f = text.parse::<f64>().ok()?;
                if !f.is_finite() {
                    return None;
                }
                f.round() as i64
            }
        }
    };
    Some((scope, ms))
}

fn value_as_utf8(value: &Value) -> Option<String> {
    match value {
        Value::SimpleString(s) => Some(s.clone()),
        Value::BulkString(bytes) => String::from_utf8(bytes.clone()).ok(),
        _ => None,
    }
}
