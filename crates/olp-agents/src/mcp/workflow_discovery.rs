use chrono::{DateTime, Utc};
use olp_domain::authority::{Authority, WorkflowBounds};
use olp_limits::{WorkflowBounds as LimitWorkflowBounds, resolve_workflow_bounds};
use olp_routing::{
    FALLBACK_CONTEXT_WINDOW, ModelMetadata, Predicate, Route, Selector, Target, View,
    WorkflowCapability, WorkflowCapabilityTool,
};
use olp_runtime::{Release, allows_resource};

use crate::mcp::workflow::WorkflowResolver;

#[allow(clippy::too_many_arguments, reason = "mirrors Go DescribeWorkflow")]
pub fn describe_workflow(
    resolver: &dyn WorkflowResolver,
    authority: &Authority,
    release: &Release,
    route: &Route,
    serving: &Route,
    surface: &str,
    caller: Option<&WorkflowBounds>,
    available: bool,
    now: DateTime<Utc>,
) -> Option<WorkflowCapability> {
    describe_workflow_inner(
        resolver,
        authority,
        release,
        route,
        caller,
        available,
        now,
        |mode| {
            workflow_serving_route_allowed(authority, serving, now)
                && workflow_target_supports(release.routing(), serving, surface, mode, &[])
        },
    )
}

#[allow(
    clippy::too_many_arguments,
    reason = "mirrors Go DescribeReachableWorkflow"
)]
pub fn describe_reachable_workflow(
    resolver: &dyn WorkflowResolver,
    authority: &Authority,
    release: &Release,
    route: &Route,
    surface: &str,
    available: bool,
    now: DateTime<Utc>,
) -> Option<WorkflowCapability> {
    describe_workflow_inner(
        resolver,
        authority,
        release,
        route,
        None,
        available,
        now,
        |mode| {
            workflow_reachable_mode(release.routing(), authority, route, surface, mode, &[], now).0
        },
    )
}

#[allow(
    clippy::too_many_arguments,
    reason = "shared workflow capability builder"
)]
fn describe_workflow_inner<F>(
    resolver: &dyn WorkflowResolver,
    authority: &Authority,
    release: &Release,
    route: &Route,
    caller: Option<&WorkflowBounds>,
    available: bool,
    now: DateTime<Utc>,
    supports: F,
) -> Option<WorkflowCapability>
where
    F: Fn(&str) -> bool,
{
    if route.behavior.tool_execution != "gateway"
        || route.fidelity.is_strict()
        || !authority.allows("inference", &route.slug, route.project_id.as_deref(), now)
    {
        return None;
    }
    let mut all_permitted = true;
    let mut tools = Vec::new();
    for id in &route.behavior.toolsets {
        let Some(project_id) = route.project_id.as_deref() else {
            all_permitted = false;
            continue;
        };
        if !allows_resource(authority, "tools", id, project_id, now) {
            all_permitted = false;
            continue;
        }
        match resolver.resolve(authority, release, std::slice::from_ref(id)) {
            Ok(resolved_tools) => {
                for tool in resolved_tools {
                    let classification = if tool.definition.classification.is_empty() {
                        "approval_required".to_owned()
                    } else {
                        tool.definition.classification.clone()
                    };
                    tools.push(WorkflowCapabilityTool {
                        toolset_id: tool.toolset_id,
                        revision_id: tool.revision_id,
                        alias: tool.definition.alias,
                        name: tool.definition.name,
                        classification,
                        unit_price: tool.definition.unit_price,
                    });
                }
            }
            Err(_) => {
                all_permitted = false;
            }
        }
    }
    let default_allowed = all_permitted
        && resolver
            .resolve(authority, release, &route.behavior.toolsets)
            .is_ok();
    let modes: Vec<String> = ["unary", "streaming"]
        .into_iter()
        .filter(|m| supports(m))
        .map(str::to_owned)
        .collect();
    let route_bounds = route.behavior.run_limits.as_ref().map(to_limit_bounds);
    let key_bounds = authority.policy.run_limits.as_ref().map(to_limit_bounds);
    let caller_bounds = caller.map(to_limit_bounds);
    let resolved_limits = resolve_workflow_bounds(
        None,
        route_bounds.as_ref(),
        key_bounds.as_ref(),
        caller_bounds.as_ref(),
    );
    Some(WorkflowCapability {
        enabled: available && !modes.is_empty(),
        default_toolsets_allowed: default_allowed,
        limits: from_limit_bounds(resolved_limits),
        certified_modes: modes,
        tools,
    })
}

fn to_limit_bounds(b: &WorkflowBounds) -> LimitWorkflowBounds {
    LimitWorkflowBounds {
        max_iterations: b.max_iterations.map(i64::from),
        max_tool_calls: b.max_tool_calls.map(i64::from),
        max_duration_seconds: b.max_duration_seconds.map(i64::from),
        max_concurrent_runs: None,
        max_run_cost: b.max_cost.clone(),
    }
}

fn from_limit_bounds(b: LimitWorkflowBounds) -> WorkflowBounds {
    WorkflowBounds {
        max_iterations: b.max_iterations.and_then(|v| i32::try_from(v).ok()),
        max_tool_calls: b.max_tool_calls.and_then(|v| i32::try_from(v).ok()),
        max_duration_seconds: b.max_duration_seconds.and_then(|v| i32::try_from(v).ok()),
        max_cost: b.max_run_cost,
    }
}

fn workflow_serving_route_allowed(
    authority: &Authority,
    route: &Route,
    now: DateTime<Utc>,
) -> bool {
    !route.fidelity.is_strict()
        && route.operations.iter().any(|op| op == "generation")
        && authority.allows("inference", &route.slug, route.project_id.as_deref(), now)
}

fn workflow_target_matches(target: &Target, tags: &[String]) -> bool {
    target.shadow.is_none() && (tags.is_empty() || tags.iter().any(|tag| target.tags.contains(tag)))
}

fn workflow_target_supports(
    snapshot: &View,
    route: &Route,
    surface: &str,
    mode: &str,
    tags: &[String],
) -> bool {
    route.targets.iter().any(|target| {
        workflow_target_matches(target, tags)
            && snapshot
                .find_provider(&target.provider_id)
                .is_some_and(|p| {
                    p.enabled
                        && p.supports_tool_calls(&target.provider_model, surface, mode)
                        && p.connector()
                            .is_ok_and(|c| c.supports("generation", surface, mode))
                })
    })
}

fn workflow_target_can_exceed_context(
    snapshot: &View,
    route: &Route,
    surface: &str,
    mode: &str,
    tags: &[String],
) -> bool {
    route.targets.iter().any(|target| {
        if !workflow_target_matches(target, tags) {
            return false;
        }
        let Some(provider) = snapshot.find_provider(&target.provider_id) else {
            return false;
        };
        if !provider.enabled
            || !provider.supports(&target.provider_model, "generation", surface, mode)
        {
            return false;
        }
        provider
            .options
            .models
            .get(&target.provider_model)
            .and_then(|val| serde_json::from_value::<ModelMetadata>(val.clone()).ok())
            .is_some_and(|m| m.context_length.is_some() || m.max_output_tokens.is_some())
    })
}

fn workflow_reachable_mode(
    snapshot: &View,
    authority: &Authority,
    route: &Route,
    surface: &str,
    mode: &str,
    path: &[String],
    now: DateTime<Utc>,
) -> (bool, bool) {
    if path.contains(&route.slug) || !workflow_serving_route_allowed(authority, route, now) {
        return (false, false);
    }
    let mut next_path = path.to_vec();
    next_path.push(route.slug.clone());
    let (supported, can_fallback) = workflow_selectors_support(
        snapshot,
        authority,
        route,
        &route.behavior.selectors,
        surface,
        mode,
        &next_path,
        now,
    );
    if supported || !can_fallback {
        return (supported, can_fallback);
    }
    let via_fallback = route.behavior.fallbacks.iter().any(|fb| {
        fb.on.iter().any(|cond| cond == FALLBACK_CONTEXT_WINDOW)
            && snapshot.find_route(&fb.route).is_some_and(|next| {
                workflow_reachable_mode(snapshot, authority, next, surface, mode, &next_path, now).0
            })
    });
    (via_fallback, true)
}

#[allow(
    clippy::too_many_arguments,
    reason = "recursive route selector traversal"
)]
fn workflow_selectors_support(
    snapshot: &View,
    authority: &Authority,
    route: &Route,
    selectors: &[Selector],
    surface: &str,
    mode: &str,
    path: &[String],
    now: DateTime<Utc>,
) -> (bool, bool) {
    let Some((selector, rest)) = selectors.split_first() else {
        return (
            workflow_target_supports(snapshot, route, surface, mode, &[]),
            workflow_target_can_exceed_context(snapshot, route, surface, mode, &[]),
        );
    };
    if !workflow_predicate_can_match(&selector.when, mode) {
        return workflow_selectors_support(
            snapshot, authority, route, rest, surface, mode, path, now,
        );
    }
    if !selector.route.is_empty() {
        let Some(next) = snapshot.find_route(&selector.route) else {
            return workflow_selectors_support(
                snapshot, authority, route, rest, surface, mode, path, now,
            );
        };
        if !next.operations.iter().any(|op| op == "generation")
            || !authority.allows("inference", &next.slug, next.project_id.as_deref(), now)
        {
            return workflow_selectors_support(
                snapshot, authority, route, rest, surface, mode, path, now,
            );
        }
        let (supported, can_fallback) =
            workflow_reachable_mode(snapshot, authority, next, surface, mode, path, now);
        if supported || workflow_predicate_always_matches(&selector.when) {
            return (supported, can_fallback);
        }
        let (later_supported, later_can_fallback) =
            workflow_selectors_support(snapshot, authority, route, rest, surface, mode, path, now);
        return (later_supported, can_fallback || later_can_fallback);
    }
    if workflow_target_supports(snapshot, route, surface, mode, &selector.tags) {
        return (true, false);
    }
    let exceeds =
        workflow_target_can_exceed_context(snapshot, route, surface, mode, &selector.tags);
    if workflow_predicate_always_matches(&selector.when) {
        return (false, exceeds);
    }
    let (supported, can_fallback) =
        workflow_selectors_support(snapshot, authority, route, rest, surface, mode, path, now);
    (supported, can_fallback || exceeds)
}

fn workflow_predicate_can_match(predicate: &Predicate, mode: &str) -> bool {
    (predicate.operations.is_empty() || predicate.operations.iter().any(|op| op == "generation"))
        && predicate
            .streaming
            .is_none_or(|streaming| streaming == (mode == "streaming"))
}

const fn workflow_predicate_always_matches(predicate: &Predicate) -> bool {
    predicate.min_input_tokens.is_none()
        && predicate.max_input_tokens.is_none()
        && predicate.min_output_tokens.is_none()
        && predicate.max_output_tokens.is_none()
        && predicate.tools.is_none()
        && predicate.modalities.is_empty()
        && predicate.structured_output.is_none()
        && predicate.reasoning_effort.is_empty()
        && predicate.classifier.is_none()
        && predicate.plugin.is_none()
}
