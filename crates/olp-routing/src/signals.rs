use std::collections::HashMap;
use std::str::FromStr;
use std::time::Duration;

use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};

pub const PERFORMANCE_MAX_AGE: Duration = Duration::from_secs(60);
pub const PERFORMANCE_MIN_SAMPLES: i64 = 20;

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct RoutingPrice {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub provider_id: Option<String>,
    #[serde(default)]
    pub provider_kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vendor_id: Option<String>,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub operation: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unit_price: Option<String>,
    #[serde(default)]
    pub currency: String,
    #[serde(default)]
    pub revision_id: String,
    #[serde(default)]
    pub revision: i32,
    #[serde(default)]
    pub effective_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub scope_priority: i32,
}

impl RoutingPrice {
    pub fn with_scope_priority(mut self) -> Self {
        self.scope_priority = if self.provider_id.is_some() {
            3
        } else if self.vendor_id.is_some() {
            2
        } else {
            1
        };
        self
    }

    pub fn scalar(&self, operation: &str) -> Option<Decimal> {
        let is_token_op = matches!(operation, "generation" | "decision");
        if is_token_op {
            let input = self
                .input_per_million
                .as_deref()
                .and_then(|s| Decimal::from_str(s).ok());
            let output = self
                .output_per_million
                .as_deref()
                .and_then(|s| Decimal::from_str(s).ok());
            match (input, output) {
                (Some(i), Some(o)) => Some((i + o) / Decimal::from(2)),
                (Some(i), None) => Some(i),
                (None, Some(o)) => Some(o),
                (None, None) => self
                    .unit_price
                    .as_deref()
                    .and_then(|s| Decimal::from_str(s).ok()),
            }
        } else if operation == "embeddings" {
            self.input_per_million
                .as_deref()
                .and_then(|s| Decimal::from_str(s).ok())
                .or_else(|| {
                    self.unit_price
                        .as_deref()
                        .and_then(|s| Decimal::from_str(s).ok())
                })
        } else {
            self.unit_price
                .as_deref()
                .and_then(|s| Decimal::from_str(s).ok())
                .or_else(|| {
                    self.input_per_million
                        .as_deref()
                        .and_then(|s| Decimal::from_str(s).ok())
                })
        }
    }

    pub fn cost_floor(
        &self,
        input_tokens: i64,
        discount: Option<&RoutingDiscount>,
    ) -> Option<Decimal> {
        let mult = discount
            .and_then(|d| Decimal::from_str(&d.multiplier).ok())
            .unwrap_or(Decimal::ONE);
        if let Some(in_rate) = self
            .input_per_million
            .as_deref()
            .and_then(|s| Decimal::from_str(s).ok())
        {
            let tokens = Decimal::from(input_tokens.max(0));
            return Some((tokens * in_rate * mult) / Decimal::from(1_000_000));
        }
        self.unit_price
            .as_deref()
            .and_then(|s| Decimal::from_str(s).ok())
            .map(|u| u * mult)
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RoutingDiscount {
    pub id: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub provider_id: Option<String>,
    #[serde(default)]
    pub provider_kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vendor_id: Option<String>,
    pub multiplier: String,
    #[serde(default)]
    pub effective_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub ends_at: Option<DateTime<Utc>>,
    #[serde(default)]
    pub scope_priority: i32,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Performance {
    pub sample_count: i64,
    pub latency_ms: f64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub throughput: Option<f64>,
    pub observed_at: DateTime<Utc>,
}

pub fn performance_key(provider: &str, model: &str, operation: &str, mode: &str) -> String {
    format!("{provider}\0{model}\0{operation}\0{mode}")
}

#[derive(Debug, Clone, Default)]
pub struct SignalInputs {
    pub prices: Vec<RoutingPrice>,
    pub performance: HashMap<String, Performance>,
    pub discounts: Vec<RoutingDiscount>,
    pub refreshed_at: Option<DateTime<Utc>>,
}

impl SignalInputs {
    pub fn price(
        &self,
        provider_kind: &str,
        provider_id: &str,
        vendor_id: &str,
        model: &str,
        operation: &str,
        now: DateTime<Utc>,
    ) -> Option<RoutingPrice> {
        let mut best: Option<&RoutingPrice> = None;
        for candidate in &self.prices {
            if candidate.model != model || candidate.operation != operation {
                continue;
            }
            if candidate.effective_at.is_some_and(|eff| eff > now) {
                continue;
            }
            let matches = if let Some(pid) = &candidate.provider_id {
                pid == provider_id
            } else if let Some(vid) = &candidate.vendor_id {
                !vendor_id.is_empty() && vid == vendor_id
            } else {
                candidate.provider_kind == provider_kind
            };
            if !matches {
                continue;
            }
            let better = best.is_none_or(|cur| {
                let c_prio = candidate.scope_priority;
                let b_prio = cur.scope_priority;
                c_prio > b_prio
                    || (c_prio == b_prio && candidate.effective_at > cur.effective_at)
                    || (c_prio == b_prio
                        && candidate.effective_at == cur.effective_at
                        && candidate.revision > cur.revision)
            });
            if better {
                best = Some(candidate);
            }
        }
        best.cloned()
    }

    pub fn discount(
        &self,
        provider_kind: &str,
        provider_id: &str,
        vendor_id: &str,
        now: DateTime<Utc>,
    ) -> Option<RoutingDiscount> {
        let mut best: Option<&RoutingDiscount> = None;
        for candidate in &self.discounts {
            if candidate.effective_at.is_some_and(|eff| eff > now) {
                continue;
            }
            if candidate.ends_at.is_some_and(|end| now >= end) {
                continue;
            }
            let matches = if let Some(pid) = &candidate.provider_id {
                pid == provider_id
            } else if let Some(vid) = &candidate.vendor_id {
                !vendor_id.is_empty() && vid == vendor_id
            } else {
                candidate.provider_kind == provider_kind
            };
            if !matches {
                continue;
            }
            let better = best.is_none_or(|cur| {
                candidate.scope_priority > cur.scope_priority
                    || (candidate.scope_priority == cur.scope_priority
                        && candidate.effective_at > cur.effective_at)
            });
            if better {
                best = Some(candidate);
            }
        }
        best.cloned()
    }

    pub fn metrics(
        &self,
        provider_id: &str,
        model: &str,
        operation: &str,
        mode: &str,
        now: DateTime<Utc>,
    ) -> Option<Performance> {
        let key = performance_key(provider_id, model, operation, mode);
        let perf = self.performance.get(&key)?;
        if perf.sample_count < PERFORMANCE_MIN_SAMPLES {
            return None;
        }
        let age = now.signed_duration_since(perf.observed_at);
        if age.num_seconds() > i64::try_from(PERFORMANCE_MAX_AGE.as_secs()).unwrap_or(60) {
            return None;
        }
        Some(perf.clone())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TokenDemand {
    pub estimated_input_tokens: i64,
    pub max_output_tokens: Option<i64>,
    pub cost_input_tokens: Option<i64>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostBound {
    pub cost: Decimal,
    pub input_tokens: Option<i64>,
    pub output_tokens: Option<i64>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EstimatedCost {
    pub minimum: String,
    pub maximum: String,
    pub currency: String,
    pub priced_input_tokens: Option<i64>,
    pub reserved_output_tokens: Option<i64>,
}
