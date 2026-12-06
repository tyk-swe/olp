use std::collections::{BTreeMap, HashSet};

use olp_domain::authority::WorkflowBounds;
use serde::{Deserialize, Serialize};

use crate::metadata::ModelMetadata;
use crate::passthrough::PASSTHROUGH_OPERATION;
use crate::plan::SelectionSource;
use crate::types::Route;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WorkflowCapabilityTool {
    pub toolset_id: String,
    pub revision_id: String,
    pub alias: String,
    pub name: String,
    pub classification: String,
    pub unit_price: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WorkflowCapability {
    pub enabled: bool,
    pub default_toolsets_allowed: bool,
    pub limits: WorkflowBounds,
    pub certified_modes: Vec<String>,
    pub tools: Vec<WorkflowCapabilityTool>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RouteCapabilities {
    pub operations: Vec<String>,
    pub operation_support: BTreeMap<String, String>,
    pub input_modalities: Vec<String>,
    pub output_modalities: Vec<String>,
    pub context_length: Option<i64>,
    pub max_output_tokens: Option<i64>,
    pub supported_parameters: Option<Vec<String>>,
    pub unknown: Vec<String>,
}

pub fn effective_capabilities<S: SelectionSource + ?Sized>(
    snapshot: &S,
    route: &Route,
) -> RouteCapabilities {
    let mut operations = route.operations.clone();
    operations.sort();
    let (enabled, considered) = collect_route_target_capabilities(snapshot, route);
    let mut unknown = Vec::new();
    let context_length = minimum_metadata_int(&considered, "context_length", &mut unknown, |m| {
        m.context_length
    });
    let max_output_tokens =
        minimum_metadata_int(&considered, "max_output_tokens", &mut unknown, |m| {
            m.max_output_tokens
        });
    let input_modalities = if let Some(values) =
        intersect_metadata_strings(&considered, |m| Some(&m.input_modalities))
    {
        values
    } else {
        unknown.push("input_modalities".to_owned());
        Vec::new()
    };
    let output_modalities = if let Some(values) =
        intersect_metadata_strings(&considered, |m| Some(&m.output_modalities))
    {
        values
    } else {
        unknown.push("output_modalities".to_owned());
        Vec::new()
    };
    let supported_parameters =
        intersect_metadata_strings(&considered, |m| m.supported_parameters.as_ref());
    if supported_parameters.is_none() {
        unknown.push("supported_parameters".to_owned());
    }
    unknown.sort();
    RouteCapabilities {
        operation_support: summarize_operation_support(
            &operations,
            &enabled,
            route.is_passthrough(),
        ),
        operations,
        input_modalities,
        output_modalities,
        context_length,
        max_output_tokens,
        supported_parameters,
        unknown,
    }
}

fn collect_route_target_capabilities<S: SelectionSource + ?Sized>(
    snapshot: &S,
    route: &Route,
) -> (Vec<HashSet<String>>, Vec<ModelMetadata>) {
    let mut enabled = Vec::new();
    let mut considered = Vec::new();
    for target in &route.targets {
        let Some(provider) = snapshot.lookup_provider(&target.provider_id) else {
            continue;
        };
        if !provider.enabled {
            continue;
        }
        let mut certified = HashSet::new();
        for cap in &provider.capabilities {
            if cap.model == target.provider_model
                && route.operations.iter().any(|op| op == &cap.operation)
            {
                certified.insert(cap.operation.clone());
            }
        }
        let has_any = !certified.is_empty();
        enabled.push(certified);
        if has_any {
            let (metadata, _) = provider.metadata(&target.provider_model);
            considered.push(metadata);
        }
    }
    (enabled, considered)
}

fn summarize_operation_support(
    operations: &[String],
    enabled: &[HashSet<String>],
    passthrough: bool,
) -> BTreeMap<String, String> {
    let mut support = BTreeMap::new();
    for op in operations {
        let status = if enabled.is_empty() {
            "unknown"
        } else {
            let count = enabled.iter().filter(|set| set.contains(op)).count();
            if count == enabled.len() {
                "guaranteed"
            } else if count == 0 {
                "unknown"
            } else {
                "target_dependent"
            }
        };
        support.insert(op.clone(), status.to_owned());
    }
    if passthrough {
        support.insert(PASSTHROUGH_OPERATION.to_owned(), "uncertified".to_owned());
    }
    support
}

fn minimum_metadata_int(
    considered: &[ModelMetadata],
    name: &str,
    unknown: &mut Vec<String>,
    fact: impl Fn(&ModelMetadata) -> Option<i64>,
) -> Option<i64> {
    let mut result: Option<i64> = None;
    for metadata in considered {
        let Some(value) = fact(metadata) else {
            unknown.push(name.to_owned());
            return None;
        };
        result = Some(result.map_or(value, |cur| cur.min(value)));
    }
    if considered.is_empty() {
        unknown.push(name.to_owned());
    }
    result
}

fn intersect_metadata_strings<'a>(
    considered: &'a [ModelMetadata],
    fact: impl Fn(&'a ModelMetadata) -> Option<&'a Vec<String>>,
) -> Option<Vec<String>> {
    if considered.is_empty() {
        return None;
    }
    let mut common: Option<Vec<String>> = None;
    for metadata in considered {
        let values = fact(metadata)?;
        if values.is_empty() {
            return None;
        }
        let mut sorted = values.clone();
        sorted.sort();
        sorted.dedup();
        common = match common {
            None => Some(sorted),
            Some(mut cur) => {
                cur.retain(|v| sorted.binary_search(v).is_ok());
                Some(cur)
            }
        };
    }
    common
}
