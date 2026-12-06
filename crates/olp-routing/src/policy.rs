use std::str::FromStr;

use olp_domain::oif;
use olp_domain::pricing;
use olp_domain::priority::Priority;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use sha2::{Digest, Sha256};
use uuid::Uuid;

use crate::error::RoutingError;
use crate::types::Provider;

pub const STRATEGY_WEIGHTED: &str = "weighted";
pub const STRATEGY_PRICE: &str = "price";
pub const STRATEGY_LATENCY: &str = "latency";
pub const STRATEGY_THROUGHPUT: &str = "throughput";
pub const STRATEGY_CAPACITY: &str = "capacity";
pub const STRATEGY_BOUNDED_COST: &str = "bounded_cost";

pub const ALL_STRATEGIES: [&str; 6] = [
    STRATEGY_WEIGHTED,
    STRATEGY_PRICE,
    STRATEGY_LATENCY,
    STRATEGY_THROUGHPUT,
    STRATEGY_CAPACITY,
    STRATEGY_BOUNDED_COST,
];

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct PriceCeiling {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub input_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub output_per_million: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unit_price: Option<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Preferences {
    #[serde(default)]
    pub strategy: Option<String>,
    #[serde(default)]
    pub allow_fallbacks: Option<bool>,
    #[serde(default)]
    pub order: Option<Vec<String>>,
    #[serde(default)]
    pub preferred_max_latency_ms: Option<i64>,
    #[serde(default)]
    pub preferred_min_throughput: Option<i64>,
    #[serde(default)]
    pub deny_data_collection: Option<bool>,
    #[serde(default)]
    pub ignore: Option<Vec<String>>,
    #[serde(default)]
    pub max_price: Option<Value>,
    #[serde(default)]
    pub max_cost: Option<String>,
    #[serde(default)]
    pub only: Option<Vec<String>>,
    #[serde(default)]
    pub quantizations: Option<Vec<String>>,
    #[serde(default)]
    pub regions: Option<Vec<String>>,
    #[serde(default)]
    pub require_parameters: Option<bool>,
    #[serde(default)]
    pub require_zero_data_retention: Option<bool>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_attempts: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority: Option<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Policy {
    #[serde(default)]
    pub allowed_strategies: Option<Vec<String>>,
    #[serde(default)]
    pub constraints: Preferences,
    #[serde(default)]
    pub defaults: Preferences,
}

#[derive(Debug, Clone, Default)]
pub(crate) struct ParsedPriceCeiling {
    pub active: bool,
    pub invalid: bool,
    pub input: Option<Decimal>,
    pub output: Option<Decimal>,
    pub unit: Option<Decimal>,
}

#[derive(Debug, Clone)]
pub struct EffectivePolicy {
    pub strategy: String,
    pub preferences: Preferences,
    pub constraints: Vec<Preferences>,
    pub allowed: Vec<String>,
    pub digest: String,
    pub max_cost: Option<String>,
    pub(crate) max_cost_dec: Option<Decimal>,
    pub(crate) ceilings: Vec<ParsedPriceCeiling>,
}

impl Default for EffectivePolicy {
    fn default() -> Self {
        Self {
            strategy: STRATEGY_WEIGHTED.to_owned(),
            preferences: Preferences::default(),
            constraints: Vec::new(),
            allowed: ALL_STRATEGIES.iter().map(|s| (*s).to_owned()).collect(),
            digest: empty_policy_digest(),
            max_cost: None,
            max_cost_dec: None,
            ceilings: Vec::new(),
        }
    }
}

pub fn empty_policy_digest() -> String {
    let sum = Sha256::digest(b"[null,null,null,null]");
    hex::encode(sum)
}

impl Preferences {
    pub fn validate(&self, field: &str) -> Result<(), RoutingError> {
        let invalid = |msg: &str| Err(RoutingError::validation(field, msg));
        if let Some(strategy) = &self.strategy
            && !ALL_STRATEGIES.contains(&strategy.as_str())
        {
            return invalid("Unknown routing strategy");
        }
        if self.preferred_max_latency_ms.is_some_and(|v| v < 0)
            || self.preferred_min_throughput.is_some_and(|v| v < 0)
        {
            return invalid("Performance preferences must be non-negative");
        }
        if self.max_attempts.is_some_and(|v| !(1..=32767).contains(&v)) {
            return invalid("max_attempts must be positive and bounded");
        }
        if let Some(prio) = &self.priority
            && Priority::from_name(prio).is_none()
        {
            return invalid("priority must be critical, high, normal or low");
        }
        for list in [&self.only, &self.ignore, &self.order]
            .into_iter()
            .flatten()
        {
            if list.len() > 128 {
                return invalid("Use at most 128 selectors");
            }
            for sel in list {
                if let Some(problem) = selector_problem(sel) {
                    return invalid(problem);
                }
            }
        }
        for list in [&self.regions, &self.quantizations].into_iter().flatten() {
            if list.len() > 128 {
                return invalid("Use at most 128 fact constraints");
            }
            for item in list {
                if item.trim().is_empty() || item.len() > 128 {
                    return invalid("Invalid fact constraint");
                }
            }
        }
        if let Some(max_cost) = &self.max_cost
            && !pricing::valid_amount(max_cost)
        {
            return invalid("The maximum cost must be a non-negative decimal string");
        }
        if let Some(raw_price) = &self.max_price
            && !raw_price.is_null()
        {
            validate_max_price_value(raw_price, field)?;
        }
        Ok(())
    }

    pub fn budget(&self, published: i32) -> i32 {
        let mut budget = published;
        if let Some(max_attempts) = self.max_attempts {
            budget = budget.min(max_attempts);
        }
        if self.allow_fallbacks == Some(false) && self.order.as_ref().is_none_or(Vec::is_empty) {
            budget = budget.min(1);
        }
        budget
    }
}

fn validate_max_price_value(value: &Value, field: &str) -> Result<(), RoutingError> {
    let invalid = |msg: &str| Err(RoutingError::validation(field, msg));
    let Some(obj) = value.as_object() else {
        return invalid("Invalid price ceiling");
    };
    for key in obj.keys() {
        if !matches!(
            key.as_str(),
            "input_per_million" | "output_per_million" | "unit_price"
        ) {
            return invalid("Invalid price ceiling");
        }
    }
    let ceiling: PriceCeiling = serde_json::from_value(value.clone())
        .map_err(|_| RoutingError::validation(field, "Invalid price ceiling"))?;
    for amount in [
        &ceiling.input_per_million,
        &ceiling.output_per_million,
        &ceiling.unit_price,
    ]
    .into_iter()
    .flatten()
    {
        if !pricing::valid_amount(amount) {
            return invalid("Price ceilings must be non-negative decimal strings");
        }
    }
    Ok(())
}

impl Policy {
    pub fn validate(&self) -> Result<(), RoutingError> {
        if let Some(allowed) = &self.allowed_strategies {
            for s in allowed {
                if !ALL_STRATEGIES.contains(&s.as_str()) {
                    return Err(RoutingError::validation(
                        "allowed_strategies",
                        "Unknown routing strategy",
                    ));
                }
            }
        }
        self.constraints.validate("constraints")?;
        self.defaults.validate("defaults")?;
        let c = &self.constraints;
        if c.strategy.is_some()
            || c.allow_fallbacks.is_some()
            || c.order.is_some()
            || c.preferred_max_latency_ms.is_some()
            || c.preferred_min_throughput.is_some()
            || c.max_attempts.is_some()
            || self.defaults.max_attempts.is_some()
        {
            return Err(RoutingError::validation(
                "constraints",
                "Policy constraints accept hard constraints only",
            ));
        }
        if c.priority.is_some() || self.defaults.priority.is_some() {
            return Err(RoutingError::validation(
                "defaults",
                "Priority belongs to API key policies and the routing header",
            ));
        }
        Ok(())
    }

    pub fn requires_parameters(&self) -> bool {
        self.constraints.require_parameters == Some(true)
            || self.defaults.require_parameters == Some(true)
    }
}

pub fn parse_preferences(data: &[u8]) -> Result<Preferences, RoutingError> {
    if data.len() > 16_384 {
        return Err(RoutingError::validation(
            "preferences",
            "Routing preferences exceed 16 KiB",
        ));
    }
    let doc = oif::parse_json(data, oif::Limits::default()).map_err(|_| {
        RoutingError::validation(
            "preferences",
            "Use one routing preferences JSON object with supported controls",
        )
    })?;
    if doc.root().kind() != oif::Kind::Object {
        return Err(RoutingError::validation(
            "preferences",
            "Use one routing preferences JSON object with supported controls",
        ));
    }
    let prefs: Preferences = serde_json::from_slice(data).map_err(|_| {
        RoutingError::validation(
            "preferences",
            "Use one routing preferences JSON object with supported controls",
        )
    })?;
    prefs.validate("preferences")?;
    Ok(prefs)
}

pub fn resolve_policy(
    installation: Option<&Policy>,
    route: Option<&Policy>,
    key: Option<&Policy>,
    requested: Option<&Preferences>,
) -> Result<EffectivePolicy, RoutingError> {
    if installation.is_none() && route.is_none() && key.is_none() && requested.is_none() {
        return Ok(EffectivePolicy::default());
    }
    let mut eff = EffectivePolicy {
        strategy: STRATEGY_WEIGHTED.to_owned(),
        preferences: Preferences::default(),
        constraints: Vec::new(),
        allowed: ALL_STRATEGIES.iter().map(|s| (*s).to_owned()).collect(),
        digest: String::new(),
        max_cost: None,
        max_cost_dec: None,
        ceilings: Vec::new(),
    };

    for policy in [installation, route, key].into_iter().flatten() {
        if let Some(allowed) = &policy.allowed_strategies {
            eff.allowed.retain(|s| allowed.contains(s));
        }
        eff.constraints.push(policy.constraints.clone());
        narrow_max_cost(&mut eff.max_cost, policy.constraints.max_cost.as_deref());
        narrow_max_cost(&mut eff.max_cost, policy.defaults.max_cost.as_deref());
        apply_preferences(&mut eff, &policy.defaults);
    }

    let request_stripped = if let Some(req) = requested {
        req.validate("preferences")?;
        let mut stripped = req.clone();
        stripped.priority = None;
        narrow_max_cost(&mut eff.max_cost, stripped.max_cost.as_deref());
        apply_preferences(&mut eff, &stripped);
        Some(stripped)
    } else {
        None
    };

    if !eff.allowed.contains(&eff.strategy) {
        return Err(RoutingError::validation(
            "strategy",
            "The selected strategy is forbidden by routing policy",
        ));
    }
    let digest_tuple = (installation, route, key, request_stripped.as_ref());
    let encoded = serde_json::to_vec(&digest_tuple).unwrap_or_default();
    eff.digest = hex::encode(Sha256::digest(&encoded));
    eff.compile_ceilings();
    Ok(eff)
}

fn narrow_max_cost(current: &mut Option<String>, candidate: Option<&str>) {
    let Some(cand) = candidate else {
        return;
    };
    if current
        .as_deref()
        .is_none_or(|cur| decimal_less_or_equal(Some(cand), Some(cur)))
    {
        *current = Some(cand.to_owned());
    }
}

fn apply_preferences(eff: &mut EffectivePolicy, prefs: &Preferences) {
    eff.constraints.push(prefs.clone());
    if let Some(strategy) = &prefs.strategy {
        eff.strategy.clone_from(strategy);
    }
    if let Some(order) = &prefs.order {
        eff.preferences.order = Some(order.clone());
    }
    if let Some(allow_fallbacks) = prefs.allow_fallbacks {
        eff.preferences.allow_fallbacks = Some(allow_fallbacks);
    }
    if let Some(lat) = prefs.preferred_max_latency_ms {
        eff.preferences.preferred_max_latency_ms = Some(lat);
    }
    if let Some(tput) = prefs.preferred_min_throughput {
        eff.preferences.preferred_min_throughput = Some(tput);
    }
    if let Some(attempts) = prefs.max_attempts {
        eff.preferences.max_attempts = Some(attempts);
    }
}

impl EffectivePolicy {
    pub(crate) fn compile_ceilings(&mut self) {
        self.max_cost_dec = self
            .max_cost
            .as_deref()
            .and_then(|s| Decimal::from_str(s).ok());
        self.ceilings = self.constraints.iter().map(parse_price_ceiling).collect();
    }
}

fn parse_price_ceiling(prefs: &Preferences) -> ParsedPriceCeiling {
    let Some(raw) = &prefs.max_price else {
        return ParsedPriceCeiling::default();
    };
    if raw.is_null() {
        return ParsedPriceCeiling::default();
    }
    let Ok(ceiling) = serde_json::from_value::<PriceCeiling>(raw.clone()) else {
        return ParsedPriceCeiling {
            active: true,
            invalid: true,
            ..ParsedPriceCeiling::default()
        };
    };
    let parse_opt = |opt: &Option<String>| -> Result<Option<Decimal>, ()> {
        match opt {
            None => Ok(None),
            Some(s) => Decimal::from_str(s).map(Some).map_err(|_| ()),
        }
    };
    match (
        parse_opt(&ceiling.input_per_million),
        parse_opt(&ceiling.output_per_million),
        parse_opt(&ceiling.unit_price),
    ) {
        (Ok(input), Ok(output), Ok(unit)) => ParsedPriceCeiling {
            active: true,
            invalid: false,
            input,
            output,
            unit,
        },
        _ => ParsedPriceCeiling {
            active: true,
            invalid: true,
            ..ParsedPriceCeiling::default()
        },
    }
}

pub fn selector_problem(selector: &str) -> Option<&'static str> {
    let Some((kind, value)) = selector.split_once(':') else {
        return Some("Selectors must be vendor:<catalog-id> or provider:<uuid>");
    };
    if value.is_empty() || value.len() > 200 {
        return Some("Selectors must be vendor:<catalog-id> or provider:<uuid>");
    }
    match kind {
        "provider" => {
            if Uuid::parse_str(value).is_err() {
                return Some("Invalid provider selector");
            }
        }
        "vendor" => {
            if !value
                .bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-' || b == b'_')
            {
                return Some("Invalid vendor selector");
            }
        }
        _ => return Some("Unknown selector kind"),
    }
    None
}

pub fn valid_selector(selector: &str) -> bool {
    selector_problem(selector).is_none()
}

pub fn selector_matches(selector: &str, id: &str, vendor: &str) -> bool {
    selector.strip_prefix("provider:").is_some_and(|v| v == id)
        || selector
            .strip_prefix("vendor:")
            .is_some_and(|v| v == vendor)
}

pub(crate) fn provider_matches_selector(selector: &str, provider: &Provider) -> bool {
    selector_matches(selector, &provider.id, &provider.options.vendor_id)
}

pub(crate) fn any_selector_matches(selectors: Option<&[String]>, provider: &Provider) -> bool {
    selectors.is_some_and(|list| list.iter().any(|s| provider_matches_selector(s, provider)))
}

pub(crate) fn decimal_less_or_equal(value: Option<&str>, ceiling: Option<&str>) -> bool {
    let Some(ceiling) = ceiling else {
        return true;
    };
    value
        .and_then(|v| Decimal::from_str(v).ok())
        .zip(Decimal::from_str(ceiling).ok())
        .is_some_and(|(a, b)| a <= b)
}

pub(crate) fn decimal_less_or_equal_parsed(value: Option<&str>, ceiling: Option<Decimal>) -> bool {
    let Some(ceiling) = ceiling else {
        return true;
    };
    value.is_some_and(|v| Decimal::from_str(v).is_ok_and(|a| a <= ceiling))
}
