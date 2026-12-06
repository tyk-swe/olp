use std::fmt;
use std::sync::atomic::{AtomicU64, Ordering};

use prometheus_client::encoding::{EncodeLabel, EncodeLabelSet, LabelSetEncoder};
use prometheus_client::metrics::MetricType;

use super::metrics::{BusinessLabels, TenantLabel};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub(crate) enum FamilyId {
    Requests,
    RequestDuration,
    Attempts,
    AttemptDuration,
    Overhead,
    Tokens,
    Cost,
    FirstToken,
    OutputRate,
    GuardrailDecisions,
    GuardrailDuration,
    CacheRequests,
    CacheBytesStored,
    CacheErrors,
}

impl FamilyId {
    pub(crate) const ALL: [Self; 14] = [
        Self::Requests,
        Self::RequestDuration,
        Self::Attempts,
        Self::AttemptDuration,
        Self::Overhead,
        Self::Tokens,
        Self::Cost,
        Self::FirstToken,
        Self::OutputRate,
        Self::GuardrailDecisions,
        Self::GuardrailDuration,
        Self::CacheRequests,
        Self::CacheBytesStored,
        Self::CacheErrors,
    ];

    pub(crate) const fn base_name(self) -> &'static str {
        match self {
            Self::Requests => "olp_requests",
            Self::RequestDuration => "olp_request_duration_seconds",
            Self::Attempts => "olp_attempts",
            Self::AttemptDuration => "olp_attempt_duration_seconds",
            Self::Overhead => "olp_gateway_overhead_seconds",
            Self::Tokens => "olp_tokens",
            Self::Cost => "olp_cost",
            Self::FirstToken => "olp_time_to_first_token_seconds",
            Self::OutputRate => "olp_output_tokens_per_second",
            Self::GuardrailDecisions => "olp_guardrail_decisions",
            Self::GuardrailDuration => "olp_guardrail_duration_seconds",
            Self::CacheRequests => "olp_cache_requests",
            Self::CacheBytesStored => "olp_cache_bytes_stored",
            Self::CacheErrors => "olp_cache_errors",
        }
    }

    pub(crate) const fn help(self) -> &'static str {
        match self {
            Self::Requests => "Completed gateway requests.",
            Self::RequestDuration => "Time to complete a gateway request.",
            Self::Attempts => "Upstream attempts.",
            Self::AttemptDuration => "Time to complete an upstream attempt.",
            Self::Overhead => "Request time outside admission queue waits and upstream attempts.",
            Self::Tokens => "Observed provider attempt tokens; unknown usage is omitted.",
            Self::Cost => {
                "Approximate process-local cost from pinned attempt prices, not the durable ledger."
            }
            Self::FirstToken => "Time to first meaningful streaming output token.",
            Self::OutputRate => {
                "Observed streaming output tokens per second after first meaningful output."
            }
            Self::GuardrailDecisions => "Guardrail decisions by phase, action and outcome.",
            Self::GuardrailDuration => {
                "Guardrail evaluation duration by phase, action and outcome."
            }
            Self::CacheRequests => "Response cache lookups by result.",
            Self::CacheBytesStored => "Response bytes written to the response cache.",
            Self::CacheErrors => "Response cache operations that failed.",
        }
    }

    pub(crate) const fn metric_type(self) -> MetricType {
        match self {
            Self::RequestDuration
            | Self::AttemptDuration
            | Self::Overhead
            | Self::FirstToken
            | Self::OutputRate
            | Self::GuardrailDuration => MetricType::Histogram,
            _ => MetricType::Counter,
        }
    }

    pub(crate) const fn includes_tenants(self) -> bool {
        !matches!(
            self,
            Self::RequestDuration | Self::AttemptDuration | Self::Overhead
        )
    }

    pub(crate) const fn static_label_names(self) -> &'static [&'static str] {
        match self {
            Self::Requests => &["route", "operation", "status_class", "error_kind"],
            Self::RequestDuration => &["route", "outcome"],
            Self::Attempts => &[
                "route",
                "provider_kind",
                "outcome_class",
                "upstream_status_class",
            ],
            Self::AttemptDuration => &["route", "provider_kind", "outcome_class"],
            Self::Overhead
            | Self::FirstToken
            | Self::OutputRate
            | Self::CacheBytesStored
            | Self::CacheErrors => &["route"],
            Self::Tokens => &["route", "provider_kind", "direction"],
            Self::Cost => &["route", "currency"],
            Self::GuardrailDecisions | Self::GuardrailDuration => {
                &["route", "phase", "action", "outcome"]
            }
            Self::CacheRequests => &["route", "result"],
        }
    }
}

#[derive(Debug)]
pub(crate) struct SeriesData {
    pub(crate) family: FamilyId,
    pub(crate) labels: Vec<(&'static str, String)>,
    sum_bits: AtomicU64,
    pub(crate) buckets: Option<&'static [f64]>,
    counts: Vec<AtomicU64>,
}

impl SeriesData {
    pub(crate) fn new(
        family: FamilyId,
        labels: Vec<(&'static str, String)>,
        buckets: Option<&'static [f64]>,
    ) -> Self {
        let counts = buckets.map_or_else(Vec::new, |b| {
            (0..=b.len()).map(|_| AtomicU64::new(0)).collect()
        });
        Self {
            family,
            labels,
            sum_bits: AtomicU64::new(0.0f64.to_bits()),
            buckets,
            counts,
        }
    }

    pub(crate) fn observe(&self, value: f64) {
        let mut current = self.sum_bits.load(Ordering::Acquire);
        loop {
            let next = (f64::from_bits(current) + value).to_bits();
            match self.sum_bits.compare_exchange_weak(
                current,
                next,
                Ordering::AcqRel,
                Ordering::Acquire,
            ) {
                Ok(_) => break,
                Err(observed) => current = observed,
            }
        }
        if let Some(bounds) = self.buckets {
            let idx = bounds.partition_point(|&bound| bound < value);
            self.counts[idx].fetch_add(1, Ordering::Relaxed);
        }
    }

    pub(crate) fn sum(&self) -> f64 {
        f64::from_bits(self.sum_bits.load(Ordering::Acquire))
    }

    pub(crate) fn histogram_snapshot(&self) -> (Vec<(f64, u64)>, u64) {
        let Some(bounds) = self.buckets else {
            return (Vec::new(), 0);
        };
        let mut cumulative = Vec::with_capacity(bounds.len());
        let mut running: u64 = 0;
        for (idx, &bound) in bounds.iter().enumerate() {
            running += self.counts[idx].load(Ordering::Relaxed);
            cumulative.push((bound, running));
        }
        let total = running + self.counts[bounds.len()].load(Ordering::Relaxed);
        (cumulative, total)
    }
}

pub(crate) struct DynamicLabelSet<'a>(pub(crate) &'a [(&'static str, String)]);

impl EncodeLabelSet for DynamicLabelSet<'_> {
    fn encode(&self, encoder: &mut LabelSetEncoder<'_>) -> Result<(), fmt::Error> {
        for (name, value) in self.0 {
            (*name, value.as_str()).encode(encoder.encode_label())?;
        }
        Ok(())
    }
}

pub(crate) fn build_series_key(
    family: FamilyId,
    labels: &BusinessLabels,
    extra: &[&str],
    tenants: &[TenantLabel],
) -> Vec<u8> {
    let mut key = Vec::with_capacity(64);
    key.push(family as u8);
    key.extend_from_slice(labels.route.as_bytes());
    for value in extra {
        key.push(0xff);
        key.extend_from_slice(value.as_bytes());
    }
    for &tenant in tenants {
        key.push(0xff);
        key.extend_from_slice(labels.tenant_value(tenant).as_bytes());
    }
    key
}

pub(crate) fn build_label_pairs(
    family: FamilyId,
    labels: &BusinessLabels,
    extra: &[&str],
    tenants: &[TenantLabel],
) -> Vec<(&'static str, String)> {
    let names = family.static_label_names();
    let mut pairs = Vec::with_capacity(names.len() + tenants.len());
    pairs.push((names[0], labels.route.clone()));
    for (&name, &value) in names[1..].iter().zip(extra.iter()) {
        pairs.push((name, value.to_owned()));
    }
    for &tenant in tenants {
        pairs.push((tenant.as_str(), labels.tenant_value(tenant).to_owned()));
    }
    pairs
}
