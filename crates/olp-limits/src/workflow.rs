use std::str::FromStr;

use olp_domain::oif::decode_strict;
use olp_domain::pricing;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WorkflowBounds {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_iterations: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_tool_calls: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_duration_seconds: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_concurrent_runs: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_run_cost: Option<String>,
}

impl WorkflowBounds {
    pub fn is_valid(&self) -> bool {
        valid_workflow_integer(self.max_iterations, 1, 32)
            && valid_workflow_integer(self.max_tool_calls, 0, 128)
            && valid_workflow_integer(self.max_duration_seconds, 1, 600)
            && valid_workflow_integer(self.max_concurrent_runs, 1, i64::from(i32::MAX))
            && self
                .max_run_cost
                .as_deref()
                .is_none_or(pricing::valid_amount)
    }
}

pub fn parse_workflow_bounds(raw: &[u8]) -> Option<WorkflowBounds> {
    if raw.is_empty() {
        return Some(WorkflowBounds::default());
    }
    let trimmed = raw
        .iter()
        .copied()
        .skip_while(u8::is_ascii_whitespace)
        .collect::<Vec<_>>();
    let trimmed_slice = match trimmed.iter().rposition(|b| !b.is_ascii_whitespace()) {
        Some(end) => &trimmed[..=end],
        None => &[],
    };
    if trimmed_slice == b"null" {
        return None;
    }
    let bounds: WorkflowBounds = decode_strict(raw).ok()?;
    bounds.is_valid().then_some(bounds)
}

const fn valid_workflow_integer(value: Option<i64>, minimum: i64, maximum: i64) -> bool {
    match value {
        None => true,
        Some(v) => v >= minimum && v <= maximum,
    }
}

pub fn min_workflow_integer(fallback: i64, values: &[Option<i64>]) -> i64 {
    values.iter().flatten().copied().min().unwrap_or(fallback)
}

pub fn min_workflow_cost(values: &[Option<&str>]) -> Option<String> {
    let mut best: Option<(&str, Decimal)> = None;
    for raw in values.iter().flatten() {
        let parsed = Decimal::from_str(raw).ok()?;
        let replace = best.as_ref().is_none_or(|(_, current)| parsed < *current);
        if replace {
            best = Some((*raw, parsed));
        }
    }
    best.map(|(raw, _)| raw.to_owned())
}

pub fn resolve_workflow_bounds(
    prior: Option<&WorkflowBounds>,
    route: Option<&WorkflowBounds>,
    key: Option<&WorkflowBounds>,
    caller: Option<&WorkflowBounds>,
) -> WorkflowBounds {
    let empty = WorkflowBounds::default();
    let p = prior.unwrap_or(&empty);
    let r = route.unwrap_or(&empty);
    let k = key.unwrap_or(&empty);
    let c = caller.unwrap_or(&empty);

    let iterations = min_workflow_integer(
        8,
        &[
            p.max_iterations,
            r.max_iterations,
            k.max_iterations,
            c.max_iterations,
        ],
    );
    let tools = min_workflow_integer(
        32,
        &[
            p.max_tool_calls,
            r.max_tool_calls,
            k.max_tool_calls,
            c.max_tool_calls,
        ],
    );
    let duration = min_workflow_integer(
        120,
        &[
            p.max_duration_seconds,
            r.max_duration_seconds,
            k.max_duration_seconds,
            c.max_duration_seconds,
        ],
    );
    let concurrency = min_workflow_integer(
        0,
        &[
            p.max_concurrent_runs,
            r.max_concurrent_runs,
            k.max_concurrent_runs,
            c.max_concurrent_runs,
        ],
    );
    let run_cost = min_workflow_cost(&[
        p.max_run_cost.as_deref(),
        r.max_run_cost.as_deref(),
        k.max_run_cost.as_deref(),
        c.max_run_cost.as_deref(),
    ]);

    WorkflowBounds {
        max_iterations: Some(iterations),
        max_tool_calls: Some(tools),
        max_duration_seconds: Some(duration),
        max_concurrent_runs: (concurrency > 0).then_some(concurrency),
        max_run_cost: run_cost,
    }
}
