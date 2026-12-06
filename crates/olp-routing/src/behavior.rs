use std::collections::{BTreeMap, HashMap};
use std::time::Duration;

use olp_domain::authority::WorkflowBounds;
use olp_domain::cache::{Policy as CachePolicy, PromptPolicy as PromptCachePolicy};
use olp_domain::oif;
use olp_protocols::wire::WireRequest;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::error::RoutingError;
use crate::passthrough::PassthroughConfig;
use crate::supply::CostLimits;
use crate::types::Route;

pub const FALLBACK_EXHAUSTED: &str = "exhausted";
pub const FALLBACK_CONTEXT_WINDOW: &str = "context_window";
pub const FALLBACK_CONTENT_FILTER: &str = "content_filter";
pub const FALLBACK_RATE_LIMIT: &str = "rate_limit";
pub const FALLBACK_BUDGET: &str = "budget";

pub const AFFINITY_LABEL: &str = "label";
pub const AFFINITY_CACHE_KEY: &str = "cache_key";

pub const FALLBACK_PLANNED: &str = "planned";
pub const FALLBACK_UNAVAILABLE: &str = "fallback_route_unavailable";
pub const FALLBACK_FORBIDDEN: &str = "fallback_route_forbidden";
pub const FALLBACK_REPEATED: &str = "fallback_route_repeated";

pub const MAX_ROUTE_DEPTH: usize = 3;

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Behavior {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub run_limits: Option<WorkflowBounds>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tool_execution: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub toolsets: Vec<String>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub responses_mcp_items: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cache: Option<CachePolicy>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt_cache: Option<PromptCachePolicy>,
    #[serde(default, skip_serializing_if = "is_false")]
    pub caller_cost_exempt: bool,
    #[serde(default, skip_serializing_if = "is_false")]
    pub provider_fetched_documents: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_body_bytes: Option<i64>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub fallbacks: Vec<Fallback>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub selectors: Vec<Selector>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub retry: Retry,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub affinity: Option<Affinity>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub budget: Option<CostLimits>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub passthrough: Option<PassthroughConfig>,
}

pub type Retry = BTreeMap<String, RetryRule>;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Fallback {
    pub route: String,
    #[serde(default)]
    pub on: Vec<String>,
}

impl Fallback {
    pub fn met(&self, conditions: &[String]) -> Vec<String> {
        self.on
            .iter()
            .filter(|cond| conditions.contains(cond))
            .cloned()
            .collect()
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct FallbackStep {
    pub from: String,
    pub route: String,
    pub conditions: Vec<String>,
    #[serde(default)]
    pub outcome: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Selector {
    pub id: String,
    #[serde(default)]
    pub when: Predicate,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub tags: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route: String,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Predicate {
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub operations: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_input_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_input_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_output_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_output_tokens: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub streaming: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub tools: Option<bool>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub modalities: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub structured_output: Option<bool>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub reasoning_effort: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub classifier: Option<ClassifierPredicate>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub plugin: Option<PluginPredicate>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ClassifierPredicate {
    pub route: String,
    #[serde(default)]
    pub labels: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub min_score: Option<f64>,
    pub timeout_ms: i64,
}

impl ClassifierPredicate {
    pub fn accepts(&self, label: &str, score: Option<f64>) -> bool {
        if !self.labels.iter().any(|l| l == label) {
            return false;
        }
        match (self.min_score, score) {
            (Some(min_score), Some(s)) => s >= min_score,
            _ => true,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct PluginPredicate {
    pub digest: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RetryRule {
    pub max_retries: i32,
    pub base_backoff_ms: i64,
    pub max_backoff_ms: i64,
    #[serde(default)]
    pub respect_retry_after: bool,
}

impl RetryRule {
    #[allow(
        clippy::cast_precision_loss,
        clippy::cast_possible_truncation,
        clippy::cast_sign_loss,
        reason = "exponential backoff uses bounded millisecond floats matching Go duration math"
    )]
    pub fn backoff(&self, retry: i32, u: f64, retry_after: Duration) -> Duration {
        if self.respect_retry_after && !retry_after.is_zero() {
            return retry_after;
        }
        let mut ceiling = self.max_backoff_ms as f64;
        if retry < 32 {
            let scaled = (self.base_backoff_ms as f64) * 2_f64.powi(retry - 1);
            ceiling = ceiling.min(scaled);
        }
        let nanos = (u * ceiling * 1_000_000.0).max(0.0) as u64;
        Duration::from_nanos(nanos)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Affinity {
    pub source: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub label: String,
}

impl Affinity {
    pub fn session_key(
        &self,
        labels: &BTreeMap<String, String>,
        request: Option<&WireRequest>,
    ) -> String {
        match self.source.as_str() {
            AFFINITY_LABEL => labels.get(&self.label).cloned().unwrap_or_default(),
            AFFINITY_CACHE_KEY => request
                .and_then(|req| req.field("prompt_cache_key"))
                .and_then(|raw| serde_json::from_str::<String>(raw).ok())
                .unwrap_or_default(),
            _ => String::new(),
        }
    }

    pub fn seed(
        &self,
        labels: &BTreeMap<String, String>,
        request: Option<&WireRequest>,
        fallback: &[u8],
    ) -> Vec<u8> {
        let key = self.session_key(labels, request);
        if key.is_empty() {
            return fallback.to_vec();
        }
        let mut out = Vec::with_capacity(8 + key.len());
        out.extend_from_slice(b"session\0");
        out.extend_from_slice(key.as_bytes());
        out
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Shadow {
    pub sample_rate: f64,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Features {
    pub operation: String,
    pub input_tokens: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_tokens: Option<i64>,
    pub streaming: bool,
    pub tools: bool,
    #[serde(default)]
    pub modalities: Vec<String>,
    pub structured_output: bool,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub reasoning_effort: String,
}

impl Predicate {
    pub const fn is_static(&self) -> bool {
        self.classifier.is_none() && self.plugin.is_none()
    }

    pub fn matches(&self, f: &Features) -> bool {
        let within = |v: i64, lo: Option<i64>, hi: Option<i64>| {
            lo.is_none_or(|l| v >= l) && hi.is_none_or(|h| v <= h)
        };
        if !self.operations.is_empty() && !self.operations.contains(&f.operation) {
            return false;
        }
        if !within(f.input_tokens, self.min_input_tokens, self.max_input_tokens) {
            return false;
        }
        if (self.min_output_tokens.is_some() || self.max_output_tokens.is_some())
            && f.output_tokens
                .is_none_or(|out| !within(out, self.min_output_tokens, self.max_output_tokens))
        {
            return false;
        }
        if self.streaming.is_some_and(|s| s != f.streaming)
            || self.tools.is_some_and(|t| t != f.tools)
            || self
                .structured_output
                .is_some_and(|s| s != f.structured_output)
        {
            return false;
        }
        if !self.reasoning_effort.is_empty() && !self.reasoning_effort.contains(&f.reasoning_effort)
        {
            return false;
        }
        if !self.modalities.is_empty() && !self.modalities.iter().any(|m| f.modalities.contains(m))
        {
            return false;
        }
        true
    }
}

pub fn decode_behavior(raw: &[u8]) -> Result<Behavior, RoutingError> {
    let trimmed = raw.trim_ascii();
    if trimmed.is_empty() || trimmed == b"null" {
        return Ok(Behavior::default());
    }
    let doc = oif::parse_json(trimmed, oif::Limits::default())
        .map_err(|_| RoutingError::invalid("route behavior is malformed"))?;
    if doc.root().kind() != oif::Kind::Object {
        return Err(RoutingError::invalid("route behavior is malformed"));
    }
    serde_json::from_slice(trimmed)
        .map_err(|_| RoutingError::invalid("route behavior is malformed"))
}

impl Behavior {
    pub fn is_zero(&self) -> bool {
        self.run_limits.is_none()
            && self.tool_execution.is_empty()
            && self.toolsets.is_empty()
            && !self.responses_mcp_items
            && self.cache.is_none()
            && self.prompt_cache.is_none()
            && !self.caller_cost_exempt
            && !self.provider_fetched_documents
            && self.fallbacks.is_empty()
            && self.selectors.is_empty()
            && self.retry.is_empty()
            && self.affinity.is_none()
            && self.budget.is_none()
            && self.max_body_bytes.is_none()
            && self.passthrough.is_none()
    }

    pub(crate) fn edges(&self) -> Vec<RouteEdge<'_>> {
        let mut out = Vec::new();
        if let Some(cache) = &self.cache
            && cache.mode == "semantic"
        {
            out.push(RouteEdge {
                to: &cache.embedding_route,
                serving: false,
            });
        }
        for f in &self.fallbacks {
            out.push(RouteEdge {
                to: &f.route,
                serving: true,
            });
        }
        for s in &self.selectors {
            if !s.route.is_empty() {
                out.push(RouteEdge {
                    to: &s.route,
                    serving: true,
                });
            }
            if let Some(c) = &s.when.classifier {
                out.push(RouteEdge {
                    to: &c.route,
                    serving: false,
                });
            }
        }
        out
    }

    pub fn references(&self) -> Vec<String> {
        let mut out = Vec::new();
        for edge in self.edges() {
            if !out.iter().any(|s| s == edge.to) {
                out.push(edge.to.to_owned());
            }
        }
        out
    }
}

pub(crate) struct RouteEdge<'a> {
    pub to: &'a str,
    pub serving: bool,
}

#[allow(
    clippy::cast_precision_loss,
    reason = "53-bit uniform mantissa division matches Go shadow sampling formula"
)]
pub fn sampled(target_id: &str, seed: &[u8], rate: f64) -> bool {
    if rate >= 1.0 {
        return true;
    }
    let mut h = Sha256::new();
    h.update(b"olp-shadow-sample\0");
    h.update(target_id.as_bytes());
    h.update([0]);
    h.update(seed);
    let digest = h.finalize();
    let mut first_eight = [0_u8; 8];
    first_eight.copy_from_slice(&digest[..8]);
    let u = ((u64::from_be_bytes(first_eight) >> 11) as f64) / ((1_u64 << 53) as f64);
    u < rate
}

pub(crate) fn check_route_graph(routes: &BTreeMap<String, Route>) -> Result<(), RoutingError> {
    for (slug, route) in routes {
        for edge in route.behavior.edges() {
            let Some(next) = routes.get(edge.to) else {
                continue;
            };
            if route.project_id != next.project_id {
                return Err(RoutingError::refusal(
                    "route_graph_project_mismatch",
                    format!("Route `{slug}` refers to `{}` in another project.", edge.to),
                ));
            }
            if edge.serving && route.fidelity.is_strict() && !next.fidelity.is_strict() {
                return Err(RoutingError::refusal(
                    "route_graph_fidelity_mismatch",
                    format!(
                        "Strict route `{slug}` may fall back or delegate only to strict routes; `{}` is transformed.",
                        edge.to
                    ),
                ));
            }
        }
    }
    let mut state: HashMap<&str, u8> = HashMap::new();
    let mut depth: HashMap<&str, usize> = HashMap::new();
    for slug in routes.keys() {
        visit_route_graph(slug, routes, &mut state, &mut depth)?;
    }
    Ok(())
}

fn visit_route_graph<'a>(
    slug: &'a str,
    routes: &'a BTreeMap<String, Route>,
    state: &mut HashMap<&'a str, u8>,
    depth: &mut HashMap<&'a str, usize>,
) -> Result<(), RoutingError> {
    match state.get(slug).copied().unwrap_or(0) {
        1 => {
            return Err(RoutingError::refusal(
                "route_graph_cycle",
                format!(
                    "Route `{slug}` reaches itself through fallbacks, selectors or classifiers."
                ),
            ));
        }
        2 => return Ok(()),
        _ => {}
    }
    state.insert(slug, 1);
    let mut longest = 0_usize;
    if let Some(route) = routes.get(slug) {
        for edge in route.behavior.edges() {
            let Some((next_key, _)) = routes.get_key_value(edge.to) else {
                continue;
            };
            visit_route_graph(next_key, routes, state, depth)?;
            if edge.serving {
                longest = longest.max(depth.get(next_key.as_str()).copied().unwrap_or(0));
            }
        }
    }
    state.insert(slug, 2);
    let current_depth = longest + 1;
    depth.insert(slug, current_depth);
    if current_depth > MAX_ROUTE_DEPTH {
        return Err(RoutingError::refusal(
            "route_graph_too_deep",
            format!(
                "Route `{slug}` chains more than {MAX_ROUTE_DEPTH} routes through fallbacks and selectors."
            ),
        ));
    }
    Ok(())
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if signature"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}
