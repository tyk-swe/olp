mod offers;
mod render;
mod render_opencode;

use std::collections::BTreeMap;

use olp_domain::code::{self, Adapter, Protocol, Route};
use olp_domain::ids;
use olp_domain::problem::Problem;

use crate::adapter::{
    self, CLAUDE_CODE_VERSION, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE, OPENCODE_VERSION,
    Vendor,
};
use crate::aliases::RouteExt as _;
use crate::auth::codex;
use crate::client::offers::{
    client_base_url, model_capabilities, model_clients, offer_through, paid_capability,
    route_reaches,
};
use crate::contract::{ClientConfiguration, Model, Operation};

pub use render::qualification_gaps;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Offer {
    pub paid_streaming: bool,
    pub paid_protocol: Option<Protocol>,
    pub adapter: Option<Adapter>,
    pub models: Vec<String>,
}

pub type Offers = Vec<Offer>;

#[derive(Debug, Clone, Default)]
pub struct ConfigRequest {
    pub gateway_url: String,
    pub client: String,
    pub platform: String,
    pub model: String,
    pub plan_model: String,
    pub small_model: String,
}

const NATIVE_MODEL_MSG: &str =
    "Choose a published model or exact alias this route serves for the client.";

pub fn catalog(route: &Route, offers: &[Offer]) -> Vec<Model> {
    if !route.enabled || route.revision_id.is_empty() {
        return Vec::new();
    }
    let mut out = Vec::new();
    for id in route.public_models() {
        let declarations: Vec<Vendor> = offer_adapters(offers, route, &id)
            .into_iter()
            .filter_map(adapter::lookup)
            .collect();
        let Ok(resolved) = route.resolve_model(&Operation {
            model: id.clone(),
            ..Operation::default()
        }) else {
            continue;
        };
        if route.paid_targets.contains_key(&resolved.model) {
            if let Some((protocol, streaming)) = native_paid_protocol(offers, route, &id) {
                let (cap, clients) = paid_capability(protocol, streaming);
                out.push(Model {
                    model_pool: Vec::new(),
                    paid: true,
                    id,
                    object: "model".to_owned(),
                    capabilities: vec![cap],
                    clients,
                });
            }
            continue;
        }
        let paid_info = native_paid_protocol(offers, route, &id);
        let paid = paid_info.is_some();
        let (extra_caps, extra_clients) = match paid_info {
            Some((proto, streaming)) => {
                let (cap, clients) = paid_capability(proto, streaming);
                (vec![cap], clients)
            }
            None => (Vec::new(), Vec::new()),
        };
        let capabilities = model_capabilities(route, &resolved.model, &declarations, extra_caps);
        if !capabilities.is_empty() {
            let clients = model_clients(route, &resolved.model, &declarations, extra_clients);
            out.push(Model {
                model_pool: route.model_pools.get(&id).cloned().unwrap_or_default(),
                paid,
                id,
                object: "model".to_owned(),
                capabilities,
                clients,
            });
        }
    }
    out
}

pub fn generate(
    route: &Route,
    offers: &[Offer],
    req: &ConfigRequest,
) -> Result<ClientConfiguration, Problem> {
    if !route.enabled || route.revision_id.is_empty() || !ids::valid_route_slug(&route.slug) {
        return Err(Problem::fail(
            409,
            "code_route_unpublished",
            "Publish an enabled code-mode route first.",
        ));
    }
    let platform = if req.platform.is_empty() {
        "linux"
    } else {
        req.platform.as_str()
    };
    if !matches!(platform, "linux" | "macos" | "windows") {
        return Err(Problem::invalid(
            "platform",
            "Choose Linux, macOS or Windows.",
        ));
    }
    code::validate_models(&route.models).map_err(|msg| Problem::invalid("models", msg))?;
    route
        .validate_aliases()
        .map_err(|msg| Problem::invalid("aliases", msg))?;

    let models = catalog(route, offers);
    let (client, supported, native, adapters) = client_models(route, offers, &models, &req.client)?;
    let (model, plan, small, through) =
        resolve_model_selection(route, offers, &client, &native, req)?;

    let base_url = client_base_url(&req.gateway_url, &route.base_path())?;
    let (version, format, configuration) = render_client_document(
        route,
        &adapters,
        offers,
        &through,
        &native,
        &client,
        platform,
        &base_url,
        &model,
        plan.as_deref(),
        small.as_deref(),
    )?;

    let (file, native_instructions) = render::platform_instructions(&client, platform);
    let instructions = format!(
        "{native_instructions}{}",
        render::route_instructions(route, &client, &adapters)
    );
    let mut gaps = qualification_gaps(&adapters, &client);
    gaps.push(
        "Generated configuration is not evidence of native platform startup or live subscription qualification."
            .to_owned(),
    );
    let paid_models: Vec<String> = models
        .iter()
        .filter(|m| m.paid)
        .map(|m| m.id.clone())
        .collect();
    let mut out = ClientConfiguration {
        paid_models,
        models,
        additional_files: Vec::new(),
        route_slug: route.slug.clone(),
        revision_id: route.revision_id.clone(),
        revision: route.revision,
        base_url,
        native_models: native,
        adapters,
        client,
        platform: platform.to_owned(),
        instructions,
        supported_clients: supported,
        client_version: version.to_owned(),
        model,
        plan_model: plan,
        small_model: small,
        format: format.to_owned(),
        file: file.map(str::to_owned),
        configuration,
        qualification_gaps: gaps,
    };
    if let Some(tools) = &route.tools {
        render::add_research_configuration(&mut out, tools)?;
    }
    Ok(out)
}

type ModelSelection = (
    String,
    Option<String>,
    Option<String>,
    BTreeMap<String, Adapter>,
);

fn resolve_model_selection(
    route: &Route,
    offers: &[Offer],
    client: &str,
    native: &[String],
    req: &ConfigRequest,
) -> Result<ModelSelection, Problem> {
    let model = if req.model.is_empty() {
        native[0].clone()
    } else {
        req.model.clone()
    };
    if !native.iter().any(|m| m == &model) {
        return Err(Problem::invalid("model", NATIVE_MODEL_MSG));
    }
    let plan = companion_model(
        client,
        "plan_model",
        "planning",
        &req.plan_model,
        &model,
        native,
    )?;
    let small = companion_model(
        client,
        "small_model",
        "background",
        &req.small_model,
        &model,
        native,
    )?;
    let mut selected = vec![model.clone()];
    let mut through = offer_through(offers, route, client, &selected).unwrap_or_default();
    for (field, companion) in [("plan_model", &plan), ("small_model", &small)] {
        let Some(comp_model) = companion else {
            continue;
        };
        if selected.iter().any(|m| m == comp_model) {
            continue;
        }
        selected.push(comp_model.clone());
        let Some(next) = offer_through(offers, route, client, &selected) else {
            return Err(Problem::invalid(
                field,
                "These models cannot share a conversation. Choose models from compatible subscriptions or only paid API targets.",
            ));
        };
        through = next;
    }
    Ok((model, plan, small, through))
}

#[allow(
    clippy::too_many_arguments,
    reason = "dispatches client configuration document rendering by client and platform"
)]
fn render_client_document(
    route: &Route,
    adapters: &[Adapter],
    offers: &[Offer],
    through: &BTreeMap<String, Adapter>,
    native: &[String],
    client: &str,
    platform: &str,
    base_url: &str,
    model: &str,
    plan: Option<&str>,
    small: Option<&str>,
) -> Result<(&'static str, &'static str, String), Problem> {
    match client {
        CLIENT_CODEX => {
            let paid = paid_protocol(offers, route, model, client).is_some();
            Ok((
                codex::CLIENT_VERSION,
                "toml",
                render::codex_configuration(base_url, model, !paid),
            ))
        }
        CLIENT_CLAUDE_CODE => {
            let plan_str = plan.unwrap_or(model);
            let small_str = small.unwrap_or(model);
            if platform == "windows" {
                Ok((
                    CLAUDE_CODE_VERSION,
                    "powershell",
                    render::claude_powershell_configuration(base_url, model, plan_str, small_str),
                ))
            } else {
                Ok((
                    CLAUDE_CODE_VERSION,
                    "shell",
                    render::claude_shell_configuration(base_url, model, plan_str, small_str),
                ))
            }
        }
        CLIENT_OPENCODE => {
            let plan_str = plan.unwrap_or(model);
            let small_str = small.unwrap_or(model);
            let text = render_opencode::opencode_configuration(
                route, adapters, offers, through, native, base_url, model, plan_str, small_str,
            )?;
            Ok((OPENCODE_VERSION, "json", text))
        }
        _ => Ok(("", "", String::new())),
    }
}

fn companion_model(
    client: &str,
    field: &'static str,
    role: &str,
    selected: &str,
    model: &str,
    native: &[String],
) -> Result<Option<String>, Problem> {
    if client == CLIENT_CODEX {
        if !selected.is_empty() {
            return Err(Problem::invalid(
                field,
                format!("Codex takes no separate {role} model."),
            ));
        }
        return Ok(None);
    }
    if selected.is_empty() {
        return Ok(Some(model.to_owned()));
    }
    if !native.iter().any(|m| m == selected) {
        return Err(Problem::invalid(field, NATIVE_MODEL_MSG));
    }
    Ok(Some(selected.to_owned()))
}

type ClientModels = (String, Vec<String>, Vec<String>, Vec<Adapter>);

fn client_models(
    route: &Route,
    offers: &[Offer],
    models: &[Model],
    requested: &str,
) -> Result<ClientModels, Problem> {
    let mut supported: Vec<String> = Vec::new();
    for m in models {
        for c in &m.clients {
            if !supported.contains(c) {
                supported.push(c.clone());
            }
        }
    }
    if supported.is_empty() {
        return Err(Problem::fail(
            409,
            "code_route_adapter_unsupported",
            "This route's accounts have no supported client.",
        ));
    }
    let client = if requested.is_empty() {
        supported[0].clone()
    } else {
        requested.to_owned()
    };
    if !supported.contains(&client) {
        let names: Vec<&str> = supported
            .iter()
            .map(|c| match c.as_str() {
                CLIENT_CODEX => "Codex",
                CLIENT_CLAUDE_CODE => "Claude Code",
                CLIENT_OPENCODE => "OpenCode",
                other => other,
            })
            .collect();
        return Err(Problem::invalid(
            "client",
            format!("This route's accounts support {}.", conjoin(&names)),
        ));
    }
    let mut native = Vec::new();
    let mut adapters = Vec::new();
    for m in models {
        if !m.clients.contains(&client) {
            continue;
        }
        native.push(m.id.clone());
        for a in offer_adapters(offers, route, &m.id) {
            if let Some(vendor) = adapter::lookup(a)
                && route_reaches(route, &vendor, &client, &m.id)
                && !adapters.contains(&a)
            {
                adapters.push(a);
            }
        }
    }
    adapters.sort_by(|a, b| adapter::compare_adapter(*a, *b));
    Ok((client, supported, native, adapters))
}

fn conjoin(names: &[&str]) -> String {
    match names.len() {
        0 => String::new(),
        1 => names[0].to_owned(),
        n => format!("{} and {}", names[..n - 1].join(", "), names[n - 1]),
    }
}

pub(crate) fn offer_adapters(offers: &[Offer], route: &Route, model: &str) -> Vec<Adapter> {
    let Ok(resolved) = route.resolve_model(&Operation {
        model: model.to_owned(),
        ..Operation::default()
    }) else {
        return Vec::new();
    };
    if route.paid_targets.contains_key(&resolved.model) {
        return Vec::new();
    }
    let mut adapters = Vec::new();
    for offer in offers {
        if offer.paid_protocol.is_none()
            && offer.models.iter().any(|m| m == &resolved.model)
            && let Some(a) = offer.adapter
            && !adapters.contains(&a)
        {
            adapters.push(a);
        }
    }
    adapters.sort_by(|a, b| adapter::compare_adapter(*a, *b));
    adapters
}

fn native_paid_protocol(offers: &[Offer], route: &Route, model: &str) -> Option<(Protocol, bool)> {
    let resolved = route
        .resolve_model(&Operation {
            model: model.to_owned(),
            ..Operation::default()
        })
        .ok()?;
    if !route.paid_participation {
        return None;
    }
    let target = if route.paid_targets.contains_key(&resolved.model) {
        resolved.model
    } else if route.initial_recovery_attempts >= 1 {
        route
            .paid_fallback_model(
                &Operation {
                    model: model.to_owned(),
                    ..Operation::default()
                },
                &[],
            )
            .ok()??
            .model
    } else {
        return None;
    };
    for offer in offers {
        if let Some(proto) = offer.paid_protocol
            && offer.models.iter().any(|m| m == &target)
        {
            return Some((proto, offer.paid_streaming));
        }
    }
    None
}

pub(crate) fn paid_protocol(
    offers: &[Offer],
    route: &Route,
    model: &str,
    client: &str,
) -> Option<Protocol> {
    let (protocol, streaming) = native_paid_protocol(offers, route, model)?;
    let (_, clients) = paid_capability(protocol, streaming);
    if !clients.iter().any(|c| c == client) {
        return None;
    }
    let resolved = route
        .resolve_model(&Operation {
            model: model.to_owned(),
            ..Operation::default()
        })
        .ok()?;
    if !route.paid_targets.contains_key(&resolved.model) {
        for a in offer_adapters(offers, route, model) {
            if let Some(vendor) = adapter::lookup(a)
                && route_reaches(route, &vendor, client, &resolved.model)
            {
                return None;
            }
        }
    }
    Some(protocol)
}
