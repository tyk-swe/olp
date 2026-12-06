mod load;

pub use load::{load, load_incremental};

use std::collections::HashMap;
use std::time::Duration;

use chrono::{DateTime, TimeDelta, Utc};
use serde::{Deserialize, Serialize};

use crate::rates::{RoutingCardRevision, RoutingDiscount, RoutingPrice};

pub const REFRESH_INTERVAL: Duration = Duration::from_secs(10);
pub const PERFORMANCE_MAX_AGE: Duration = Duration::from_secs(60);
pub const PERFORMANCE_MIN_SAMPLES: i64 = 20;

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub(crate) struct StaticWatermark {
    pub pricing: String,
    pub discounts: String,
    pub rate_cards: String,
    pub projects: String,
}

#[derive(Debug, Clone, PartialEq)]
pub struct Performance {
    pub sample_count: i64,
    pub latency_ms: f64,
    pub throughput: Option<f64>,
    pub observed_at: DateTime<Utc>,
}

#[derive(Serialize)]
struct PerformanceWire {
    latency_ms: i64,
    samples: i64,
    output_tokens_per_second: Option<i64>,
    observed_at: DateTime<Utc>,
}

impl Serialize for Performance {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        #[allow(clippy::cast_possible_truncation, reason = "bounded ceiling latency")]
        let latency_ms = self.latency_ms.ceil() as i64;
        #[allow(clippy::cast_possible_truncation, reason = "bounded floor throughput")]
        let output_tokens_per_second = self.throughput.map(|t| t.floor() as i64);
        PerformanceWire {
            latency_ms,
            samples: self.sample_count,
            output_tokens_per_second,
            observed_at: self.observed_at,
        }
        .serialize(serializer)
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutingRateCard {
    pub id: String,
    pub organization_id: Option<String>,
    pub project_id: Option<String>,
    pub revisions: Vec<RoutingCardRevision>,
}

pub fn performance_key(provider: &str, model: &str, operation: &str, mode: &str) -> String {
    format!("{provider}\x00{model}\x00{operation}\x00{mode}")
}

#[derive(Debug, Clone, Default)]
pub struct Inputs {
    pub prices: Vec<RoutingPrice>,
    pub performance: HashMap<String, Performance>,
    pub discounts: Vec<RoutingDiscount>,
    pub rate_cards: Vec<RoutingRateCard>,
    pub project_organizations: HashMap<String, String>,
    pub refreshed_at: DateTime<Utc>,
    watermark: StaticWatermark,
    static_at: Option<DateTime<Utc>>,
    price_index: HashMap<(String, String, String), Vec<usize>>,
    discount_index: HashMap<String, Vec<usize>>,
}

impl Inputs {
    pub fn build_indexes(&mut self) {
        self.price_index.clear();
        for (idx, p) in self.prices.iter().enumerate() {
            self.price_index
                .entry((
                    p.price.provider_kind.clone(),
                    p.price.model.clone(),
                    p.price.operation.clone(),
                ))
                .or_default()
                .push(idx);
        }
        self.discount_index.clear();
        for (idx, d) in self.discounts.iter().enumerate() {
            self.discount_index
                .entry(d.provider_kind.clone())
                .or_default()
                .push(idx);
        }
    }

    fn is_stale(&self, now: DateTime<Utc>) -> bool {
        let max_age =
            TimeDelta::from_std(PERFORMANCE_MAX_AGE).unwrap_or_else(|_| TimeDelta::seconds(60));
        now - self.refreshed_at > max_age
    }

    pub fn price(
        &self,
        kind: &str,
        provider: &str,
        vendor: &str,
        model: &str,
        operation: &str,
        now: DateTime<Utc>,
    ) -> Option<RoutingPrice> {
        if self.is_stale(now) {
            return None;
        }
        let candidates: Vec<&RoutingPrice> = if self.price_index.is_empty() {
            self.prices.iter().collect()
        } else {
            self.price_index
                .get(&(kind.to_owned(), model.to_owned(), operation.to_owned()))
                .map(|idxs| idxs.iter().map(|&i| &self.prices[i]).collect())
                .unwrap_or_default()
        };
        let mut found: Option<&RoutingPrice> = None;
        for v in candidates {
            if v.price.provider_kind != kind
                || v.price.model != model
                || v.price.operation != operation
                || v.effective_at > now
                || v.price
                    .provider_id
                    .as_deref()
                    .is_some_and(|p| p != provider)
                || v.price.vendor_id.as_deref().is_some_and(|vn| vn != vendor)
            {
                continue;
            }
            let better = match found {
                None => true,
                Some(prev) => {
                    v.scope_priority > prev.scope_priority
                        || (v.scope_priority == prev.scope_priority
                            && (v.effective_at > prev.effective_at
                                || (v.effective_at == prev.effective_at
                                    && v.revision > prev.revision)))
                }
            };
            if better {
                found = Some(v);
            }
        }
        let mut pinned = found?.clone();
        pinned.price.provider_id = Some(provider.to_owned());
        Some(pinned)
    }

    pub fn discount(
        &self,
        kind: &str,
        provider: &str,
        vendor: &str,
        now: DateTime<Utc>,
    ) -> Option<RoutingDiscount> {
        if self.is_stale(now) {
            return None;
        }
        let candidates: Vec<&RoutingDiscount> = if self.discount_index.is_empty() {
            self.discounts.iter().collect()
        } else {
            self.discount_index
                .get(kind)
                .map(|idxs| idxs.iter().map(|&i| &self.discounts[i]).collect())
                .unwrap_or_default()
        };
        let mut found: Option<&RoutingDiscount> = None;
        for d in candidates {
            if d.provider_kind != kind
                || d.effective_at > now
                || d.provider_id.as_deref().is_some_and(|p| p != provider)
                || d.vendor_id.as_deref().is_some_and(|v| v != vendor)
            {
                continue;
            }
            let priority =
                i32::from(d.vendor_id.is_some()) + 2 * i32::from(d.provider_id.is_some());
            let better = match found {
                None => true,
                Some(prev) => {
                    let prev_pri = i32::from(prev.vendor_id.is_some())
                        + 2 * i32::from(prev.provider_id.is_some());
                    priority > prev_pri
                        || (priority == prev_pri
                            && (d.effective_at > prev.effective_at
                                || (d.effective_at == prev.effective_at
                                    && (d.created_at > prev.created_at
                                        || (d.created_at == prev.created_at && d.id > prev.id)))))
                }
            };
            if better {
                found = Some(d);
            }
        }
        found.cloned()
    }

    pub fn rate_card_revision(
        &self,
        project_id: Option<&str>,
        now: DateTime<Utc>,
    ) -> (Option<&RoutingCardRevision>, bool) {
        if self.is_stale(now) {
            return (None, false);
        }
        let org_id = project_id
            .and_then(|pid| self.project_organizations.get(pid))
            .map(String::as_str);
        let project_card = project_id.and_then(|pid| {
            self.rate_cards
                .iter()
                .find(|c| c.project_id.as_deref() == Some(pid))
        });
        let org_card = org_id.and_then(|oid| {
            self.rate_cards
                .iter()
                .find(|c| c.organization_id.as_deref() == Some(oid))
        });
        let install_card = self
            .rate_cards
            .iter()
            .find(|c| c.project_id.is_none() && c.organization_id.is_none());

        for card in [project_card, org_card, install_card].into_iter().flatten() {
            let mut best: Option<&RoutingCardRevision> = None;
            for rev in &card.revisions {
                if rev.effective_at > now {
                    continue;
                }
                let better = match best {
                    None => true,
                    Some(prev) => {
                        rev.effective_at > prev.effective_at
                            || (rev.effective_at == prev.effective_at
                                && rev.revision > prev.revision)
                    }
                };
                if better {
                    best = Some(rev);
                }
            }
            if best.is_some() {
                return (best, true);
            }
        }
        (None, true)
    }

    pub fn metrics(
        &self,
        provider: &str,
        model: &str,
        operation: &str,
        mode: &str,
        now: DateTime<Utc>,
    ) -> Option<&Performance> {
        if self.is_stale(now) {
            return None;
        }
        let perf = self
            .performance
            .get(&performance_key(provider, model, operation, mode))?;
        if perf.sample_count < PERFORMANCE_MIN_SAMPLES
            || now - perf.observed_at > TimeDelta::minutes(5)
        {
            return None;
        }
        Some(perf)
    }
}

#[derive(Debug, thiserror::Error)]
pub enum SignalLoadError {
    #[error("signals database error: {0}")]
    Database(#[from] sqlx::Error),
    #[error("signals data error: {0}")]
    InvalidData(String),
}
