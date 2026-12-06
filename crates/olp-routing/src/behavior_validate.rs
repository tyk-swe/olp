use std::collections::HashSet;
use std::sync::LazyLock;

use olp_domain::{attribution, ids, surface};
use regex::Regex;

use crate::behavior::{
    AFFINITY_CACHE_KEY, AFFINITY_LABEL, Behavior, FALLBACK_BUDGET, FALLBACK_CONTENT_FILTER,
    FALLBACK_CONTEXT_WINDOW, FALLBACK_EXHAUSTED, FALLBACK_RATE_LIMIT, Predicate, Shadow,
};
use crate::error::RoutingError;

const MAX_FALLBACKS: usize = 4;
const MAX_SELECTORS: usize = 16;
const MAX_SELECTOR_TAGS: usize = 8;
const MAX_TARGET_TAGS: usize = 8;
const MAX_RETRIES: i32 = 10;
const MAX_BACKOFF_MS: i64 = 60_000;
const MAX_CLASSIFIER_MS: i64 = 30_000;
const MAX_PREDICATE_LIST: usize = 16;

const FALLBACK_CONDITIONS: [&str; 5] = [
    FALLBACK_EXHAUSTED,
    FALLBACK_CONTEXT_WINDOW,
    FALLBACK_CONTENT_FILTER,
    FALLBACK_RATE_LIMIT,
    FALLBACK_BUDGET,
];

const RETRY_CLASSES: [&str; 4] = ["connect", "timeout", "rate_limit", "server_error"];

const REQUEST_MODALITIES: [&str; 5] = ["text", "image", "audio", "video", "file"];

static TARGET_TAG_RE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^[a-z0-9][a-z0-9_-]{0,31}$").unwrap_or_else(|_| unreachable!()));

static EFFORT_NAME_RE: LazyLock<Regex> =
    LazyLock::new(|| Regex::new(r"^[a-z]{1,16}$").unwrap_or_else(|_| unreachable!()));

impl Behavior {
    pub fn validate(
        &self,
        slug: &str,
        tagged: Option<&dyn Fn(&str) -> bool>,
    ) -> Result<(), RoutingError> {
        self.validate_tools_and_cache()?;
        self.validate_fallbacks(slug)?;
        self.validate_selectors(slug, tagged)?;
        self.validate_retry_affinity_budget()
    }

    fn validate_tools_and_cache(&self) -> Result<(), RoutingError> {
        if let Some(limits) = &self.run_limits
            && (!workflow_bounds_valid(limits) || self.tool_execution != "gateway")
        {
            return Err(RoutingError::validation(
                "run_limits",
                "Use valid workflow limits on a gateway tool route.",
            ));
        }
        if !self.tool_execution.is_empty() && self.tool_execution != "gateway" {
            return Err(RoutingError::validation(
                "tool_execution",
                "Use gateway or omit tool execution.",
            ));
        }
        if !self.toolsets.is_empty() && self.tool_execution != "gateway" {
            return Err(RoutingError::validation(
                "toolsets",
                "Toolsets require gateway tool execution.",
            ));
        }
        if self.responses_mcp_items && self.tool_execution != "gateway" {
            return Err(RoutingError::validation(
                "responses_mcp_items",
                "Responses MCP items require gateway tool execution.",
            ));
        }
        let mut seen = HashSet::new();
        for id in &self.toolsets {
            if !ids::valid_or_nil(id) || !seen.insert(id.as_str()) {
                return Err(RoutingError::validation(
                    "toolsets",
                    "Use distinct canonical toolset IDs.",
                ));
            }
        }
        if let Some(cache) = &self.cache {
            cache
                .validate()
                .map_err(|e| RoutingError::validation("cache", e.to_string()))?;
        }
        if let Some(prompt_cache) = &self.prompt_cache {
            prompt_cache
                .validate()
                .map_err(|e| RoutingError::validation("prompt_cache", e.to_string()))?;
        }
        if let Some(bytes) = self.max_body_bytes
            && !(1..=surface::MAX_BODY_BYTES).contains(&bytes)
        {
            return Err(RoutingError::validation(
                "max_body_bytes",
                "Use a body limit from 1 to 1073741824 bytes, or null to inherit the installation limit.",
            ));
        }
        Ok(())
    }

    fn validate_fallbacks(&self, slug: &str) -> Result<(), RoutingError> {
        if self.fallbacks.len() > MAX_FALLBACKS {
            return Err(RoutingError::validation(
                "fallbacks",
                format!("A route declares at most {MAX_FALLBACKS} fallbacks"),
            ));
        }
        let mut seen = HashSet::new();
        for f in &self.fallbacks {
            if !ids::valid_route_slug(&f.route) || f.route == slug {
                return Err(RoutingError::validation(
                    "fallbacks",
                    "Each fallback names another route by slug",
                ));
            }
            if !seen.insert(f.route.as_str()) {
                return Err(RoutingError::validation(
                    "fallbacks",
                    "Each fallback route appears once",
                ));
            }
            if f.on.is_empty() || !distinct_members(&f.on, &FALLBACK_CONDITIONS) {
                return Err(RoutingError::validation(
                    "fallbacks",
                    "Each fallback names distinct conditions among exhausted, context_window, content_filter, rate_limit and budget",
                ));
            }
        }
        Ok(())
    }

    fn validate_selectors(
        &self,
        slug: &str,
        tagged: Option<&dyn Fn(&str) -> bool>,
    ) -> Result<(), RoutingError> {
        if self.selectors.len() > MAX_SELECTORS {
            return Err(RoutingError::validation(
                "selectors",
                format!("A route declares at most {MAX_SELECTORS} selectors"),
            ));
        }
        let mut seen = HashSet::new();
        for s in &self.selectors {
            if !ids::valid_selector_id(&s.id) || !seen.insert(s.id.as_str()) {
                return Err(RoutingError::validation(
                    "selectors",
                    "Each selector has a distinct lowercase identifier",
                ));
            }
            let sel_err = |msg: &str| {
                RoutingError::validation("selectors", format!("Selector `{}`: {msg}", s.id))
            };
            match (!s.tags.is_empty(), !s.route.is_empty()) {
                (true, false) => {
                    if s.tags.len() > MAX_SELECTOR_TAGS || !distinct(&s.tags) {
                        return Err(sel_err("name at most 8 distinct target tags"));
                    }
                    for tag in &s.tags {
                        if !TARGET_TAG_RE.is_match(tag) || tagged.is_some_and(|check| !check(tag)) {
                            return Err(sel_err(&format!("tag `{tag}` is carried by no target")));
                        }
                    }
                }
                (false, true) => {
                    if !ids::valid_route_slug(&s.route) || s.route == slug {
                        return Err(sel_err("delegate to another route by slug"));
                    }
                }
                _ => return Err(sel_err("choose target tags or delegate to a route")),
            }
            s.when.validate(slug, &s.id)?;
        }
        Ok(())
    }

    fn validate_retry_affinity_budget(&self) -> Result<(), RoutingError> {
        for (class, rule) in &self.retry {
            if !RETRY_CLASSES.contains(&class.as_str()) {
                return Err(RoutingError::validation(
                    "retry",
                    "Retries apply to connect, timeout, rate_limit and server_error failures",
                ));
            }
            if !(1..=MAX_RETRIES).contains(&rule.max_retries)
                || rule.base_backoff_ms < 1
                || rule.max_backoff_ms < rule.base_backoff_ms
                || rule.max_backoff_ms > MAX_BACKOFF_MS
            {
                return Err(RoutingError::validation(
                    "retry",
                    "Each retry rule allows 1 to 10 retries with a base backoff no larger than its maximum of at most 60000 ms",
                ));
            }
        }
        if let Some(a) = &self.affinity {
            let valid = (a.source == AFFINITY_LABEL && attribution::valid_key(&a.label))
                || (a.source == AFFINITY_CACHE_KEY && a.label.is_empty());
            if !valid {
                return Err(RoutingError::validation(
                    "affinity",
                    "Affinity reads an attribution label or the dialect's cache key",
                ));
            }
        }
        if let Some(budget) = &self.budget {
            budget.validate("budget")?;
        }
        Ok(())
    }
}

impl Predicate {
    fn validate(&self, slug: &str, selector_id: &str) -> Result<(), RoutingError> {
        let sel_err = |msg: &str| {
            RoutingError::validation("selectors", format!("Selector `{selector_id}`: {msg}"))
        };
        for bound in [
            self.min_input_tokens,
            self.max_input_tokens,
            self.min_output_tokens,
            self.max_output_tokens,
        ]
        .into_iter()
        .flatten()
        {
            if bound < 0 {
                return Err(sel_err("token bounds are non-negative"));
            }
        }
        if matches!((self.min_input_tokens, self.max_input_tokens), (Some(lo), Some(hi)) if lo > hi)
            || matches!((self.min_output_tokens, self.max_output_tokens), (Some(lo), Some(hi)) if lo > hi)
        {
            return Err(sel_err("a minimum exceeds its maximum"));
        }
        if self.operations.len() > MAX_PREDICATE_LIST || !distinct(&self.operations) {
            return Err(sel_err("operations are distinct"));
        }
        if !self.modalities.is_empty() && !distinct_members(&self.modalities, &REQUEST_MODALITIES) {
            return Err(sel_err(
                "modalities are distinct among text, image, audio, video and file",
            ));
        }
        if self.reasoning_effort.len() > MAX_PREDICATE_LIST || !distinct(&self.reasoning_effort) {
            return Err(sel_err("reasoning efforts are distinct"));
        }
        for effort in &self.reasoning_effort {
            if !EFFORT_NAME_RE.is_match(effort) {
                return Err(sel_err("reasoning efforts are lowercase names"));
            }
        }
        if let Some(c) = &self.classifier {
            if !ids::valid_route_slug(&c.route) || c.route == slug {
                return Err(sel_err("the classifier is another route"));
            }
            if c.labels.is_empty() || c.labels.len() > MAX_PREDICATE_LIST || !distinct(&c.labels) {
                return Err(sel_err("the classifier matches 1 to 16 distinct labels"));
            }
            if c.labels.iter().any(|l| l.is_empty() || l.len() > 128) {
                return Err(sel_err("classifier labels are 1 to 128 bytes"));
            }
            if c.min_score
                .is_some_and(|s| s.is_nan() || !(0.0..=1.0).contains(&s))
            {
                return Err(sel_err("min_score is between 0 and 1"));
            }
            if !(1..=MAX_CLASSIFIER_MS).contains(&c.timeout_ms) {
                return Err(sel_err("the classifier timeout is 1 to 30000 ms"));
            }
        }
        if let Some(p) = &self.plugin
            && !ids::valid_plugin_digest(&p.digest)
        {
            return Err(sel_err(
                "the plugin is named by its lowercase SHA-256 digest",
            ));
        }
        Ok(())
    }
}

impl Shadow {
    pub fn validate(&self) -> Result<(), RoutingError> {
        if self.sample_rate.is_nan() || self.sample_rate <= 0.0 || self.sample_rate > 1.0 {
            return Err(RoutingError::validation(
                "targets",
                "A shadow sample_rate is greater than 0 and at most 1",
            ));
        }
        Ok(())
    }
}

pub fn valid_target_tags(tags: &[String]) -> bool {
    tags.len() <= MAX_TARGET_TAGS
        && distinct(tags)
        && tags.iter().all(|t| TARGET_TAG_RE.is_match(t))
}

pub(crate) fn distinct(values: &[String]) -> bool {
    let mut seen = HashSet::with_capacity(values.len());
    values.iter().all(|v| seen.insert(v.as_str()))
}

pub(crate) fn distinct_members(values: &[String], allowed: &[&str]) -> bool {
    distinct(values) && values.iter().all(|v| allowed.contains(&v.as_str()))
}

fn workflow_bounds_valid(bounds: &olp_domain::authority::WorkflowBounds) -> bool {
    if bounds
        .max_iterations
        .is_some_and(|v| !(1..=128).contains(&v))
    {
        return false;
    }
    if bounds
        .max_tool_calls
        .is_some_and(|v| !(1..=512).contains(&v))
    {
        return false;
    }
    if bounds
        .max_duration_seconds
        .is_some_and(|v| !(1..=3_600).contains(&v))
    {
        return false;
    }
    if let Some(cost) = &bounds.max_cost
        && (!olp_domain::pricing::valid_amount(cost)
            || cost.trim_matches(|c| c == '0' || c == '.').is_empty())
    {
        return false;
    }
    true
}
