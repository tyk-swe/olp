use std::collections::HashMap;
use std::fmt;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, RwLock};
use std::time::Duration;

use olp_domain::problem::ErrorKind;
use prometheus_client::collector::Collector;
use prometheus_client::encoding::{DescriptorEncoder, NoLabelSet, prometheus_text};
use prometheus_client::metrics::MetricType;
use prometheus_client::registry::Registry;

use super::metrics_encode::{
    DynamicLabelSet, FamilyId, SeriesData, build_label_pairs, build_series_key,
};
use super::span::status_class;

pub const DEFAULT_SERIES_CAP: usize = 20_000;

const DURATION_BUCKETS: &[f64] = &[
    0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0,
];
const OVERHEAD_BUCKETS: &[f64] = &[
    0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1.0,
];
const BUSINESS_LATENCY_BUCKETS: &[f64] = &[0.01, 0.05, 0.1, 0.25, 0.5, 1.0, 2.0, 5.0, 10.0, 30.0];
const BUSINESS_THROUGHPUT_BUCKETS: &[f64] =
    &[1.0, 5.0, 10.0, 25.0, 50.0, 100.0, 250.0, 500.0, 1000.0];

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum TenantLabel {
    Project,
    Key,
    EndUser,
}

impl TenantLabel {
    pub const ALL: [Self; 3] = [Self::Project, Self::Key, Self::EndUser];

    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Project => "project",
            Self::Key => "key",
            Self::EndUser => "end_user",
        }
    }
}

pub fn parse_metrics_tenant_labels(raw: &str) -> Result<Vec<TenantLabel>, String> {
    if raw.is_empty() {
        return Ok(Vec::new());
    }
    let mut requested = Vec::new();
    for item in raw.split(',') {
        let label = match item.trim() {
            "project" => TenantLabel::Project,
            "key" => TenantLabel::Key,
            "end_user" => TenantLabel::EndUser,
            _ => return Err("accepts project, key and end_user".to_owned()),
        };
        if requested.contains(&label) {
            return Err("must not repeat labels".to_owned());
        }
        requested.push(label);
    }
    Ok(TenantLabel::ALL
        .into_iter()
        .filter(|candidate| requested.contains(candidate))
        .collect())
}

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BusinessLabels {
    pub route: String,
    pub provider_kind: String,
    pub project: String,
    pub key: String,
    pub end_user: String,
}

impl BusinessLabels {
    pub(crate) fn tenant_value(&self, label: TenantLabel) -> &str {
        match label {
            TenantLabel::Project => &self.project,
            TenantLabel::Key => &self.key,
            TenantLabel::EndUser => &self.end_user,
        }
    }
}

#[derive(Debug, Default)]
struct SeriesStore {
    used: usize,
    series: HashMap<Vec<u8>, Arc<SeriesData>>,
}

#[derive(Debug)]
pub struct BusinessMetrics {
    tenants: Vec<TenantLabel>,
    cap: usize,
    store: RwLock<SeriesStore>,
    overflow: AtomicU64,
}

impl BusinessMetrics {
    pub fn new(series_cap: usize, tenants: Vec<TenantLabel>) -> Arc<Self> {
        Arc::new(Self {
            tenants,
            cap: series_cap,
            store: RwLock::new(SeriesStore::default()),
            overflow: AtomicU64::new(0),
        })
    }

    pub fn active_series(&self) -> usize {
        self.store
            .read()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .used
    }

    pub fn overflow_total(&self) -> u64 {
        self.overflow.load(Ordering::Relaxed)
    }

    pub fn record_request(
        &self,
        labels: &BusinessLabels,
        operation: &str,
        status: u16,
        error_kind: Option<ErrorKind>,
        duration: Duration,
    ) {
        let outcome = if error_kind.is_some() {
            "error"
        } else {
            "success"
        };
        let kind_str = error_kind.map_or("", ErrorKind::as_str);
        self.record(
            FamilyId::Requests,
            labels,
            1.0,
            None,
            &[operation, status_class(status), kind_str],
        );
        self.record(
            FamilyId::RequestDuration,
            labels,
            duration.as_secs_f64(),
            Some(DURATION_BUCKETS),
            &[outcome],
        );
    }

    pub fn record_attempt(
        &self,
        labels: &BusinessLabels,
        outcome: &str,
        upstream_status: Option<u16>,
        duration: Duration,
    ) {
        let status_bucket = upstream_status
            .filter(|&code| code != 0)
            .map_or("", status_class);
        self.record(
            FamilyId::Attempts,
            labels,
            1.0,
            None,
            &[&labels.provider_kind, outcome, status_bucket],
        );
        self.record(
            FamilyId::AttemptDuration,
            labels,
            duration.as_secs_f64(),
            Some(DURATION_BUCKETS),
            &[&labels.provider_kind, outcome],
        );
    }

    pub fn record_overhead(&self, labels: &BusinessLabels, elapsed: Duration) {
        self.record(
            FamilyId::Overhead,
            labels,
            elapsed.as_secs_f64().max(0.0),
            Some(OVERHEAD_BUCKETS),
            &[],
        );
    }

    pub fn record_tokens(
        &self,
        labels: &BusinessLabels,
        input_tokens: Option<u64>,
        output_tokens: Option<u64>,
    ) {
        if labels.route.is_empty() {
            return;
        }
        if let Some(input) = input_tokens {
            #[allow(clippy::cast_precision_loss, reason = "Prometheus counters use f64")]
            self.record(
                FamilyId::Tokens,
                labels,
                input as f64,
                None,
                &[&labels.provider_kind, "input"],
            );
        }
        if let Some(output) = output_tokens {
            #[allow(clippy::cast_precision_loss, reason = "Prometheus counters use f64")]
            self.record(
                FamilyId::Tokens,
                labels,
                output as f64,
                None,
                &[&labels.provider_kind, "output"],
            );
        }
    }

    pub fn record_cost(&self, labels: &BusinessLabels, currency: &str, amount: f64) {
        if !labels.route.is_empty() && !currency.is_empty() {
            self.record(FamilyId::Cost, labels, amount, None, &[currency]);
        }
    }

    pub fn record_first_token(&self, labels: &BusinessLabels, seconds: f64) {
        if !labels.route.is_empty() {
            self.record(
                FamilyId::FirstToken,
                labels,
                seconds,
                Some(BUSINESS_LATENCY_BUCKETS),
                &[],
            );
        }
    }

    pub fn record_output_rate(&self, labels: &BusinessLabels, tokens: u64, seconds: f64) {
        if !labels.route.is_empty() && seconds > 0.0 {
            #[allow(clippy::cast_precision_loss, reason = "Prometheus histograms use f64")]
            let rate = (tokens as f64) / seconds;
            self.record(
                FamilyId::OutputRate,
                labels,
                rate,
                Some(BUSINESS_THROUGHPUT_BUCKETS),
                &[],
            );
        }
    }

    pub fn record_guardrail(
        &self,
        labels: &BusinessLabels,
        phase: &str,
        action: &str,
        outcome: &str,
        latency: Duration,
    ) {
        self.record(
            FamilyId::GuardrailDecisions,
            labels,
            1.0,
            None,
            &[phase, action, outcome],
        );
        self.record(
            FamilyId::GuardrailDuration,
            labels,
            latency.as_secs_f64(),
            Some(BUSINESS_LATENCY_BUCKETS),
            &[phase, action, outcome],
        );
    }

    pub fn record_cache(&self, route: &str, result: &str, stored_bytes: u64, failed: bool) {
        if route.is_empty() {
            return;
        }
        let labels = BusinessLabels {
            route: route.to_owned(),
            ..BusinessLabels::default()
        };
        self.record(FamilyId::CacheRequests, &labels, 1.0, None, &[result]);
        if stored_bytes > 0 {
            #[allow(clippy::cast_precision_loss, reason = "Prometheus counters use f64")]
            self.record(
                FamilyId::CacheBytesStored,
                &labels,
                stored_bytes as f64,
                None,
                &[],
            );
        }
        if failed {
            self.record(FamilyId::CacheErrors, &labels, 1.0, None, &[]);
        }
    }

    pub fn encode_prometheus_text(self: &Arc<Self>) -> Result<String, fmt::Error> {
        let mut registry = Registry::default();
        registry.register_collector(Box::new(Arc::clone(self)));
        let mut out = String::new();
        prometheus_text::encode(&mut out, &registry)?;
        Ok(out)
    }

    fn record(
        &self,
        family: FamilyId,
        labels: &BusinessLabels,
        value: f64,
        buckets: Option<&'static [f64]>,
        extra: &[&str],
    ) {
        if value.is_nan() || value.is_infinite() || value < 0.0 {
            return;
        }
        let tenants: &[TenantLabel] = if family.includes_tenants() {
            &self.tenants
        } else {
            &[]
        };
        let key = build_series_key(family, labels, extra, tenants);

        if let Some(existing) = {
            let guard = self
                .store
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            guard.series.get(&key).cloned()
        } {
            existing.observe(value);
            return;
        }

        let series = {
            let mut guard = self
                .store
                .write()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if let Some(existing) = guard.series.get(&key).cloned() {
                existing
            } else {
                let weight = buckets.map_or(1, |b| b.len() + 3);
                if guard.used + weight > self.cap {
                    drop(guard);
                    self.overflow.fetch_add(1, Ordering::Relaxed);
                    return;
                }
                let built = Arc::new(SeriesData::new(
                    family,
                    build_label_pairs(family, labels, extra, tenants),
                    buckets,
                ));
                guard.series.insert(key, Arc::clone(&built));
                guard.used += weight;
                built
            }
        };
        series.observe(value);
    }
}

impl Collector for BusinessMetrics {
    fn encode(&self, mut encoder: DescriptorEncoder<'_>) -> Result<(), fmt::Error> {
        let (grouped, used) = {
            let guard = self
                .store
                .read()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            let mut by_family: HashMap<FamilyId, Vec<Arc<SeriesData>>> = HashMap::new();
            for series in guard.series.values() {
                by_family
                    .entry(series.family)
                    .or_default()
                    .push(Arc::clone(series));
            }
            (by_family, guard.used)
        };

        for family in FamilyId::ALL {
            let Some(mut entries) = grouped.get(&family).cloned() else {
                continue;
            };
            entries.sort_by(|a, b| a.labels.cmp(&b.labels));
            let mut metric_encoder = encoder.encode_descriptor(
                family.base_name(),
                family.help(),
                None,
                family.metric_type(),
            )?;
            for entry in entries {
                let label_set = DynamicLabelSet(&entry.labels);
                let mut family_encoder = metric_encoder.encode_family(&label_set)?;
                if entry.buckets.is_some() {
                    let (buckets, total) = entry.histogram_snapshot();
                    family_encoder.encode_histogram::<NoLabelSet>(
                        entry.sum(),
                        total,
                        &buckets,
                        None,
                    )?;
                } else {
                    family_encoder.encode_counter::<NoLabelSet, f64, f64>(&entry.sum(), None)?;
                }
            }
        }

        let mut active_encoder = encoder.encode_descriptor(
            "olp_metrics_series_active",
            "Business metric sample series admitted under the cap.",
            None,
            MetricType::Gauge,
        )?;
        let used_i64 = i64::try_from(used).unwrap_or(i64::MAX);
        active_encoder.encode_gauge(&used_i64)?;

        let mut overflow_encoder = encoder.encode_descriptor(
            "olp_metrics_series_overflow",
            "Observations refused because admitting new series would exceed the cap.",
            None,
            MetricType::Counter,
        )?;
        let overflow_val = self.overflow.load(Ordering::Relaxed);
        overflow_encoder.encode_counter::<NoLabelSet, u64, u64>(&overflow_val, None)?;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn enforces_series_cap_and_preserves_exact_olp_metric_names() {
        let Ok(tenants) = parse_metrics_tenant_labels("end_user,project,key") else {
            panic!("valid tenant labels");
        };
        assert_eq!(
            tenants,
            vec![TenantLabel::Project, TenantLabel::Key, TenantLabel::EndUser]
        );
        assert!(parse_metrics_tenant_labels("key,key").is_err());
        assert!(parse_metrics_tenant_labels("unknown").is_err());

        let metrics = BusinessMetrics::new(17, vec![TenantLabel::Key]);
        for key in ["a", "b", "c", "a"] {
            metrics.record_request(
                &BusinessLabels {
                    route: "chat".to_owned(),
                    key: key.to_owned(),
                    ..BusinessLabels::default()
                },
                "generation",
                200,
                None,
                Duration::from_secs(1),
            );
        }

        assert_eq!(metrics.active_series(), 17);
        assert_eq!(metrics.overflow_total(), 1);

        let Ok(text) = metrics.encode_prometheus_text() else {
            panic!("encode prometheus text");
        };
        assert!(
            text.contains("olp_metrics_series_active 17"),
            "got:\n{text}"
        );
        assert!(
            text.contains("olp_metrics_series_overflow_total 1"),
            "got:\n{text}"
        );
        assert!(
            text.contains(
                r#"olp_requests_total{route="chat",operation="generation",status_class="2xx",error_kind="",key="a"} 2"#
            ),
            "got:\n{text}"
        );
        assert!(
            text.contains(
                r#"olp_requests_total{route="chat",operation="generation",status_class="2xx",error_kind="",key="b"} 1"#
            ),
            "got:\n{text}"
        );
        assert!(
            !text.contains(r#"key="c""#),
            "overflowed series must not appear:\n{text}"
        );
        assert!(text.contains("olp_request_duration_seconds_bucket"));
        assert!(!text.contains("_total_total"));
    }

    #[test]
    fn exposes_all_business_metric_families_with_help_lines() {
        let metrics = BusinessMetrics::new(DEFAULT_SERIES_CAP, vec![TenantLabel::Project]);
        let labels = BusinessLabels {
            route: "chat".to_owned(),
            provider_kind: "openai".to_owned(),
            project: "proj-1".to_owned(),
            ..BusinessLabels::default()
        };
        metrics.record_request(&labels, "generation", 200, None, Duration::from_millis(250));
        metrics.record_attempt(&labels, "success", Some(200), Duration::from_millis(200));
        metrics.record_overhead(&labels, Duration::from_millis(5));
        metrics.record_tokens(&labels, Some(10), Some(20));
        metrics.record_cost(&labels, "USD", 0.01);
        metrics.record_first_token(&labels, 0.12);
        metrics.record_output_rate(&labels, 20, 0.5);
        metrics.record_guardrail(
            &labels,
            "input",
            "block",
            "matched",
            Duration::from_millis(12),
        );
        metrics.record_cache("chat", "miss", 128, true);

        let Ok(text) = metrics.encode_prometheus_text() else {
            panic!("encode prometheus text");
        };
        for expected in [
            "olp_requests_total",
            "olp_request_duration_seconds",
            "olp_attempts_total",
            "olp_attempt_duration_seconds",
            "olp_gateway_overhead_seconds",
            "olp_tokens_total",
            "olp_cost_total",
            "olp_time_to_first_token_seconds",
            "olp_output_tokens_per_second",
            "olp_guardrail_decisions_total",
            "olp_guardrail_duration_seconds",
            "olp_cache_requests_total",
            "olp_cache_bytes_stored_total",
            "olp_cache_errors_total",
            "olp_metrics_series_active",
            "olp_metrics_series_overflow_total",
        ] {
            assert!(
                text.contains(&format!("# HELP {expected} ")),
                "missing HELP for {expected} in:\n{text}"
            );
        }
    }
}
