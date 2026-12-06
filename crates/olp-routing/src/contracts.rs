use std::collections::BTreeMap;
use std::sync::Arc;

use olp_connectors::{
    DuplexConfig, DuplexTemplate, InteractionConfig, InteractionTemplate, MediaConfig,
    MediaTemplate, UnaryConfig, UnaryTemplate, is_duplex_profile,
};
use olp_domain::{retained, vendors};
use olp_protocols::operations::registry as op_registry;
use olp_protocols::wire::{WireFormat, WireRequest};

use crate::contracts_durable::DurableTemplate;
use crate::contracts_realtime::{RealtimeTemplate, compile_realtime_template};
use crate::error::RoutingError;
use crate::passthrough::PASSTHROUGH_OPERATION;
use crate::types::{Provider, Route};

pub fn effective_output_limit(request: &WireRequest) -> Option<i64> {
    let paths: &[&str] = match request.family {
        WireFormat::Completions => &["/max_tokens"],
        WireFormat::Responses => &["/max_output_tokens"],
        WireFormat::Bedrock => &["/inferenceConfig/maxTokens"],
        WireFormat::Gemini | WireFormat::GeminiStream => &["/generationConfig/maxOutputTokens"],
        _ => &["/max_completion_tokens", "/max_tokens"],
    };
    for path in paths {
        if let Some(val) = request.oif().document().lookup(path)
            && let Ok(num) = val.raw().parse::<i64>()
            && num >= 0
        {
            return Some(num);
        }
    }
    None
}

pub(crate) fn compile_route_execution(
    route: &Route,
    routes: &BTreeMap<String, Route>,
    providers: &BTreeMap<String, Provider>,
) -> Result<BTreeMap<String, Arc<InteractionTemplate>>, RoutingError> {
    if let Some(cache) = &route.behavior.cache
        && cache.mode == "semantic"
    {
        let valid = routes
            .get(&cache.embedding_route)
            .is_some_and(|emb| emb.operations.iter().any(|op| op == "embeddings"));
        if !valid {
            return Err(RoutingError::invalid(
                "semantic cache requires a published embeddings route",
            ));
        }
    }
    route.validate_caching()?;
    route.fidelity.validate()?;
    if !route.fidelity.is_strict() || !route.operations.iter().any(|op| op == "generation") {
        return Ok(BTreeMap::new());
    }
    let mut templates = BTreeMap::new();
    for target in &route.targets {
        let provider = providers.get(&target.provider_id).ok_or_else(|| {
            RoutingError::invalid("route target references an unavailable provider")
        })?;
        if provider.identity.profile_id == "gemini-interactions" {
            continue;
        }
        let template = InteractionTemplate::compile(InteractionConfig {
            provider: provider.connector()?,
            provider_id: provider.id.clone(),
            revision_id: provider.revision_id.clone(),
            model: target.provider_model.clone(),
            max_body_bytes: 0,
            max_event_bytes: 0,
        })
        .map_err(|e| RoutingError::Incompatibility(e.message))?;
        templates.insert(target.id.clone(), Arc::new(template));
    }
    Ok(templates)
}

pub(crate) fn compile_operations(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
) -> Result<BTreeMap<String, Arc<UnaryTemplate>>, RoutingError> {
    let mut templates = BTreeMap::new();
    for op in &route.operations {
        if op == PASSTHROUGH_OPERATION {
            continue;
        }
        if op == "agent_resource" {
            if !route.fidelity.is_strict() {
                return Err(RoutingError::invalid(
                    "agent resources require a strict route",
                ));
            }
            for target in &route.targets {
                let provider = providers.get(&target.provider_id).ok_or_else(|| {
                    RoutingError::invalid("route target cannot serve the agent resource contract")
                })?;
                if !provider.connector()?.supports(op, "gemini", "unary") {
                    return Err(RoutingError::invalid(
                        "route target cannot serve the agent resource contract",
                    ));
                }
            }
            continue;
        }
        if retained::is_operation(op) {
            validate_retained_targets(route, providers, op)?;
            continue;
        }
        if !route.fidelity.is_strict() && !op_registry::policy_for(op).transformed_unary {
            continue;
        }
        if matches!(op.as_str(), "generation" | "batch" | "realtime")
            || vendors::is_media_operation(op)
        {
            continue;
        }
        for target in &route.targets {
            let provider = providers.get(&target.provider_id).ok_or_else(|| {
                RoutingError::invalid("route target references an unavailable provider")
            })?;
            let template = UnaryTemplate::compile(UnaryConfig {
                provider: provider.connector()?,
                provider_id: provider.id.clone(),
                revision_id: provider.revision_id.clone(),
                model: target.provider_model.clone(),
                operation: op.clone(),
                allow_provider_fetched_documents: route.behavior.provider_fetched_documents,
            })?;
            templates.insert(format!("{op}/{}", target.id), Arc::new(template));
        }
    }
    Ok(templates)
}

fn validate_retained_targets(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
    op: &str,
) -> Result<(), RoutingError> {
    for target in &route.targets {
        let provider = providers.get(&target.provider_id).ok_or_else(|| {
            RoutingError::invalid("route target references an unavailable provider")
        })?;
        let conn = provider.connector()?;
        let served = (op == "retrieval" && conn.supports(op, "openai", "unary"))
            || retained::supports(&provider.identity.kind, op, "openai", "unary")
            || retained::supports(&provider.identity.kind, op, "anthropic", "unary")
            || retained::supports(&provider.identity.kind, op, "gemini", "unary");
        if !served {
            return Err(RoutingError::invalid(format!(
                "route target cannot serve the {op} contract"
            )));
        }
    }
    Ok(())
}

pub(crate) fn compile_media(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
) -> Result<BTreeMap<String, Arc<MediaTemplate>>, RoutingError> {
    if !route.fidelity.is_strict() {
        return Ok(BTreeMap::new());
    }
    let mut templates = BTreeMap::new();
    for op in &route.operations {
        if !vendors::is_media_operation(op) {
            continue;
        }
        for target in &route.targets {
            let provider = providers.get(&target.provider_id).ok_or_else(|| {
                RoutingError::invalid("route target references an unavailable provider")
            })?;
            let template = MediaTemplate::compile(MediaConfig {
                provider: provider.connector()?,
                provider_id: provider.id.clone(),
                revision_id: provider.revision_id.clone(),
                model: target.provider_model.clone(),
                operation: op.clone(),
            })?;
            templates.insert(format!("{op}/{}", target.id), Arc::new(template));
        }
    }
    Ok(templates)
}

pub(crate) fn compile_durable(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
) -> Result<BTreeMap<String, DurableTemplate>, RoutingError> {
    if !route.fidelity.is_strict() || !route.operations.iter().any(|op| op == "batch") {
        return Ok(BTreeMap::new());
    }
    let mut templates = BTreeMap::new();
    for target in &route.targets {
        let provider = providers.get(&target.provider_id).ok_or_else(|| {
            RoutingError::invalid("route target references an unavailable provider")
        })?;
        if !matches!(provider.identity.kind.as_str(), "openai" | "azure_openai")
            || !provider.supports(&target.provider_model, "batch", "openai", "unary")
        {
            continue;
        }
        let conn = provider.connector()?;
        let profile = conn.validate_profile().map_err(|_| {
            RoutingError::Incompatibility(
                "Strict batch requires a registered provider profile.".to_owned(),
            )
        })?;
        if !profile.operations.iter().any(|op| op == "batch")
            || !matches!(
                profile.hosting.as_str(),
                "direct-openai" | "azure-deployment" | "azure-v1"
            )
            || !conn.supports("batch", "openai", "unary")
        {
            return Err(RoutingError::Incompatibility(
                "This provider profile has no strict batch contract.".to_owned(),
            ));
        }
        let model = conn.model(&target.provider_model);
        if !conn.valid_model(&model) {
            return Err(RoutingError::Incompatibility(
                "The batch serving model is invalid.".to_owned(),
            ));
        }
        let (defaults, _) = conn
            .defaults_for("batch", &target.provider_model)
            .map_err(RoutingError::Incompatibility)?;
        if !defaults.is_empty() {
            return Err(RoutingError::Incompatibility(
                "Strict batch has no qualified omission defaults.".to_owned(),
            ));
        }
        let serving =
            conn.serving_identity(&provider.id, &provider.revision_id, &target.provider_model);
        templates.insert(
            target.id.clone(),
            DurableTemplate {
                provider: conn,
                profile,
                model,
                serving,
            },
        );
    }
    Ok(templates)
}

pub(crate) fn compile_realtime(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
    webrtc: bool,
) -> Result<BTreeMap<String, RealtimeTemplate>, RoutingError> {
    if !route.fidelity.is_strict() || !route.operations.iter().any(|op| op == "realtime") {
        return Ok(BTreeMap::new());
    }
    let mut templates = BTreeMap::new();
    for target in &route.targets {
        let provider = providers.get(&target.provider_id).ok_or_else(|| {
            RoutingError::invalid("route target references an unavailable provider")
        })?;
        if provider.identity.profile_id == "gemini-live"
            || (!webrtc && is_duplex_profile(&provider.identity.profile_id))
        {
            continue;
        }
        if webrtc {
            if !provider.supports(&target.provider_model, "realtime", "openai", "webrtc") {
                continue;
            }
        } else if !provider.supports(&target.provider_model, "realtime", "openai", "realtime") {
            if provider.supports(&target.provider_model, "realtime", "openai", "webrtc") {
                continue;
            }
            return Err(RoutingError::invalid(format!(
                "target {} has no certified OpenAI realtime capability",
                target.id
            )));
        }
        let template =
            compile_realtime_template(&provider.connector()?, &target.provider_model, webrtc)?;
        templates.insert(target.id.clone(), template);
    }
    Ok(templates)
}

pub(crate) fn compile_duplex(
    route: &Route,
    providers: &BTreeMap<String, Provider>,
) -> Result<BTreeMap<String, Arc<DuplexTemplate>>, RoutingError> {
    if !route.fidelity.is_strict() || !route.operations.iter().any(|op| op == "realtime") {
        return Ok(BTreeMap::new());
    }
    let mut templates = BTreeMap::new();
    for target in &route.targets {
        let provider = providers.get(&target.provider_id).ok_or_else(|| {
            RoutingError::invalid("route target references an unavailable provider")
        })?;
        if !is_duplex_profile(&provider.identity.profile_id) {
            continue;
        }
        if !provider.supports(&target.provider_model, "realtime", "native", "realtime") {
            return Err(RoutingError::invalid(format!(
                "target {} has no certified native duplex capability",
                target.id
            )));
        }
        let template = DuplexTemplate::compile(&DuplexConfig {
            provider: provider.connector()?,
            model: target.provider_model.clone(),
        })?;
        templates.insert(target.id.clone(), Arc::new(template));
    }
    Ok(templates)
}
