use olp_protocols::wire::WireRequest;
use serde::{Deserialize, Serialize};

use crate::behavior::{Features, Selector};
use crate::plan::{Options, SelectionSource};
use crate::signals::TokenDemand;
use crate::types::{Route, Target};

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct PredicateResult {
    pub matched: bool,
    pub label: String,
    pub failure: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SelectorOutcome {
    pub id: String,
    pub matched: bool,
    pub outcome: String,
    pub label: Option<String>,
}

#[derive(Debug, Clone, Default)]
pub(crate) struct Selection {
    pub selector: Option<Selector>,
    pub trace: Vec<SelectorOutcome>,
}

impl Selection {
    pub fn admits(&self, target: &Target) -> bool {
        let Some(selector) = &self.selector else {
            return true;
        };
        if selector.tags.is_empty() {
            return true;
        }
        selector.tags.iter().any(|tag| target.tags.contains(tag))
    }
}

pub(crate) fn select_targets<S: SelectionSource + ?Sized>(
    source: &S,
    route: &Route,
    operation: &str,
    options: &Options<'_>,
) -> Selection {
    let mut out = Selection::default();
    let Some(raw_features) = options.features else {
        return out;
    };
    if route.behavior.selectors.is_empty() {
        return out;
    }
    let mut features = raw_features.clone();
    operation.clone_into(&mut features.operation);
    for selector in &route.behavior.selectors {
        let outcome = evaluate_selector(source, selector, &features, options);
        let matched = outcome.matched;
        out.trace.push(outcome);
        if matched {
            out.selector = Some(selector.clone());
            return out;
        }
    }
    out
}

fn evaluate_selector<S: SelectionSource + ?Sized>(
    source: &S,
    selector: &Selector,
    features: &Features,
    options: &Options<'_>,
) -> SelectorOutcome {
    let mut out = SelectorOutcome {
        id: selector.id.clone(),
        matched: false,
        outcome: "not_matched".to_owned(),
        label: None,
    };
    if !selector.when.matches(features) {
        return out;
    }
    if !selector.when.is_static() {
        let Some(evaluate) = options.evaluate else {
            "predicate_unavailable".clone_into(&mut out.outcome);
            return out;
        };
        let result = evaluate(selector);
        if !result.label.is_empty() {
            out.label = Some(result.label);
        }
        if !result.failure.is_empty() {
            out.outcome = result.failure;
            return out;
        }
        if !result.matched {
            return out;
        }
    }
    if !selector.route.is_empty() {
        let Some(next) = source.lookup_route(&selector.route) else {
            "selector_route_unavailable".clone_into(&mut out.outcome);
            return out;
        };
        if !next.operations.iter().any(|op| op == &features.operation) {
            "selector_route_unavailable".clone_into(&mut out.outcome);
            return out;
        }
        if options.permitted.is_some_and(|perm| !perm(next)) {
            "selector_route_forbidden".clone_into(&mut out.outcome);
            return out;
        }
    }
    out.matched = true;
    "matched".clone_into(&mut out.outcome);
    out
}

pub fn describe_request(
    operation: &str,
    request: Option<&WireRequest>,
    demand: Option<&TokenDemand>,
) -> Features {
    let mut features = Features {
        operation: operation.to_owned(),
        ..Features::default()
    };
    if let Some(d) = demand {
        features.input_tokens = d.estimated_input_tokens;
        features.output_tokens = d.max_output_tokens;
    }
    if let Some(req) = request {
        features.streaming = req.stream;
        features.tools = req.field("tools").is_some();
        features.structured_output = req.field("response_format").is_some()
            || req.oif().document().lookup("/text/format").is_some();
        if let Some(effort) = req
            .oif()
            .document()
            .lookup("/reasoning_effort")
            .or_else(|| req.oif().document().lookup("/reasoning/effort"))
            .and_then(|v| v.text())
        {
            features.reasoning_effort = effort;
        }
        features.modalities = vec!["text".to_owned()];
    }
    features
}
