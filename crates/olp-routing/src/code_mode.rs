use std::collections::BTreeMap;

use olp_domain::code::{
    self, Adapter as CodeAdapter, Protocol as CodeProtocol, Route as CodeRoute,
};
use olp_domain::surface;
use olp_protocols::wire::WireFormat;

use crate::error::RoutingError;
use crate::types::{Configuration, Limits, Provider, Route, Slot};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum CodeTransport {
    Http,
    WebSocket,
}

#[derive(Debug, Clone, Copy)]
pub(crate) struct CodeEndpointSpec {
    pub client_path: &'static str,
    pub protocol: CodeProtocol,
    pub http: bool,
    pub websocket: bool,
    pub target_antigravity: bool,
}

#[derive(Debug, Clone, Copy)]
pub(crate) struct CodeVendorSpec {
    pub adapter: CodeAdapter,
    pub profiles: &'static [&'static str],
    pub endpoints: &'static [CodeEndpointSpec],
    pub messages_to_codex: bool,
    pub chat_to_codex: bool,
}

const CODEX_ENDPOINTS: &[CodeEndpointSpec] = &[
    CodeEndpointSpec {
        client_path: "responses",
        protocol: CodeProtocol::Responses,
        http: true,
        websocket: true,
        target_antigravity: false,
    },
    CodeEndpointSpec {
        client_path: "responses/compact",
        protocol: CodeProtocol::Responses,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
];

const CLAUDE_ENDPOINTS: &[CodeEndpointSpec] = &[CodeEndpointSpec {
    client_path: "v1/messages",
    protocol: CodeProtocol::Messages,
    http: true,
    websocket: false,
    target_antigravity: false,
}];

const ANTIGRAVITY_ENDPOINTS: &[CodeEndpointSpec] = &[CodeEndpointSpec {
    client_path: "v1/chat/completions",
    protocol: CodeProtocol::Chat,
    http: true,
    websocket: false,
    target_antigravity: true,
}];

const OPENCODE_ENDPOINTS: &[CodeEndpointSpec] = &[
    CodeEndpointSpec {
        client_path: "v1/chat/completions",
        protocol: CodeProtocol::Chat,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
    CodeEndpointSpec {
        client_path: "v1/messages",
        protocol: CodeProtocol::Messages,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
    CodeEndpointSpec {
        client_path: "v1/responses",
        protocol: CodeProtocol::Responses,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
];

const DUAL_HTTP_ENDPOINTS: &[CodeEndpointSpec] = &[
    CodeEndpointSpec {
        client_path: "v1/messages",
        protocol: CodeProtocol::Messages,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
    CodeEndpointSpec {
        client_path: "v1/chat/completions",
        protocol: CodeProtocol::Chat,
        http: true,
        websocket: false,
        target_antigravity: false,
    },
];

const CODE_VENDORS: &[CodeVendorSpec] = &[
    CodeVendorSpec {
        adapter: CodeAdapter::Codex,
        profiles: &["codex-subscription"],
        endpoints: CODEX_ENDPOINTS,
        messages_to_codex: true,
        chat_to_codex: true,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::Claude,
        profiles: &["claude-subscription"],
        endpoints: CLAUDE_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::Antigravity,
        profiles: &["antigravity-subscription"],
        endpoints: ANTIGRAVITY_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::OpenCodeGo,
        profiles: &["opencode-go"],
        endpoints: OPENCODE_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::ZaiCoding,
        profiles: &["zai-coding-plan", "bigmodel-coding-plan"],
        endpoints: DUAL_HTTP_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::MiniMaxPlan,
        profiles: &["minimax-plan", "minimax-plan-cn"],
        endpoints: DUAL_HTTP_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::KimiCode,
        profiles: &["kimi-code", "kimi-code-cn"],
        endpoints: DUAL_HTTP_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
    CodeVendorSpec {
        adapter: CodeAdapter::QwenTokenPlan,
        profiles: &["qwen-token-plan", "qwen-token-plan-cn"],
        endpoints: DUAL_HTTP_ENDPOINTS,
        messages_to_codex: false,
        chat_to_codex: false,
    },
];

impl CodeVendorSpec {
    fn for_connection(kind: &str, auth_mode: &str, profile_id: &str) -> Option<&'static Self> {
        if kind != "plugin" || auth_mode != "grant" {
            return None;
        }
        CODE_VENDORS
            .iter()
            .find(|v| v.profiles.contains(&profile_id))
    }

    fn route_endpoint(&self, route: &CodeRoute, path: &str) -> Option<CodeEndpointSpec> {
        if let Some(ep) = self.endpoints.iter().find(|e| e.client_path == path) {
            if !ep.target_antigravity || route.chat_to_antigravity {
                return Some(*ep);
            }
            return None;
        }
        if path == "v1/messages" && self.messages_to_codex && route.messages_to_codex {
            return self
                .endpoints
                .iter()
                .find(|e| e.client_path == "responses")
                .copied();
        }
        if path == "v1/chat/completions" && self.chat_to_codex && route.chat_to_codex {
            return self
                .endpoints
                .iter()
                .find(|e| e.client_path == "responses")
                .copied();
        }
        None
    }

    fn serves_model(&self, protocol: CodeProtocol, model: &str) -> bool {
        match self.adapter {
            CodeAdapter::Antigravity => {
                model.starts_with("gemini-") && protocol == CodeProtocol::Chat
            }
            CodeAdapter::OpenCodeGo => {
                let lower = model.to_ascii_lowercase();
                let expected = if lower.starts_with("minimax") || lower.starts_with("qwen") {
                    CodeProtocol::Messages
                } else if lower.starts_with("gpt") || lower.starts_with("grok") {
                    CodeProtocol::Responses
                } else {
                    CodeProtocol::Chat
                };
                expected == protocol
            }
            _ => true,
        }
    }
}

#[derive(Debug, Clone, Default)]
pub(crate) struct CodeRevision {
    pub adapters: Vec<CodeAdapter>,
    pub providers: BTreeMap<(String, CodeTransport), Vec<String>>,
    pub vendors: BTreeMap<String, &'static CodeVendorSpec>,
}

impl CodeRevision {
    pub fn providers_for(&self, path: &str, transport: CodeTransport) -> Vec<String> {
        self.providers
            .get(&(path.to_owned(), transport))
            .cloned()
            .unwrap_or_default()
    }

    pub fn has_providers_for(&self, path: &str, transport: CodeTransport) -> bool {
        self.providers
            .get(&(path.to_owned(), transport))
            .is_some_and(|list| !list.is_empty())
    }

    pub fn model_providers(
        &self,
        route: &CodeRoute,
        path: &str,
        model: &str,
        transport: CodeTransport,
    ) -> Vec<String> {
        let resolved = resolve_code_model(route, model);
        let Some(resolved_model) = resolved else {
            return Vec::new();
        };
        let mut providers = self.providers_for(path, transport);
        providers.retain(|provider_id| {
            self.vendors
                .get(provider_id)
                .and_then(|vendor| {
                    vendor
                        .route_endpoint(route, path)
                        .map(|ep| vendor.serves_model(ep.protocol, &resolved_model))
                })
                .unwrap_or(false)
        });
        providers
    }
}

fn resolve_code_model(route: &CodeRoute, model: &str) -> Option<String> {
    if route.models.is_empty() {
        return Some(model.to_owned());
    }
    let mapped = route.aliases.get(model).map_or(model, String::as_str);
    if route.models.iter().any(|m| m == mapped) {
        Some(mapped.to_owned())
    } else {
        None
    }
}

pub(crate) fn validate_code_mode(
    code_routes: &BTreeMap<String, CodeRoute>,
    routes: &BTreeMap<String, Route>,
) -> Result<(), RoutingError> {
    for (slug, route) in code_routes {
        route.validate_paid_targets()?;
        validate_code_aliases(route)?;
        if !(0..=2).contains(&route.initial_recovery_attempts) {
            return Err(RoutingError::invalid(format!(
                "invalid initial recovery policy for {slug}"
            )));
        }
        if let Some(tools) = &route.tools {
            tools
                .validate()
                .map_err(|msg| RoutingError::invalid(msg.to_owned()))?;
        }
        if let Some(bytes) = route.max_body_bytes
            && !(1..=surface::MAX_BODY_BYTES).contains(&bytes)
        {
            return Err(RoutingError::invalid(format!(
                "invalid code route body limit for {slug}"
            )));
        }
        if route.slug != *slug
            || route.id.is_empty()
            || route.project_id.is_empty()
            || route.pool_id.is_empty()
            || route.revision_id.is_empty()
            || route.revision < 1
            || route.published_at.is_none()
        {
            return Err(RoutingError::invalid(format!("invalid code route {slug}")));
        }
        code::validate_models(&route.models)
            .map_err(|msg| RoutingError::invalid(msg.to_owned()))?;
        if routes.contains_key(slug) {
            return Err(RoutingError::invalid(format!(
                "code route slug conflicts with ordinary route {slug}"
            )));
        }
    }
    Ok(())
}

fn validate_code_aliases(route: &CodeRoute) -> Result<(), RoutingError> {
    if !route.aliases.is_empty() && !route.model_rewriting {
        return Err(RoutingError::invalid(
            "code route aliases require model_rewriting",
        ));
    }
    for (alias, target) in &route.aliases {
        if alias.trim().is_empty() || target.trim().is_empty() {
            return Err(RoutingError::invalid("code route alias is malformed"));
        }
        if !route.models.is_empty() && !route.models.iter().any(|m| m == target) {
            return Err(RoutingError::invalid(format!(
                "code route alias {alias} targets unlisted model {target}"
            )));
        }
    }
    Ok(())
}

pub(crate) fn compile_code_mode(
    code_routes: &BTreeMap<String, CodeRoute>,
    code_connections: &BTreeMap<String, Configuration>,
) -> BTreeMap<String, CodeRevision> {
    let mut revisions: BTreeMap<String, CodeRevision> = BTreeMap::new();
    for (key, cfg) in code_connections {
        let Some(vendor) = CodeVendorSpec::for_connection(
            &cfg.identity.kind,
            &cfg.identity.auth_mode,
            &cfg.identity.profile_id,
        ) else {
            continue;
        };
        let (rev_id, provider_id) = key.split_once(':').unwrap_or((key.as_str(), ""));
        let revision = revisions.entry(rev_id.to_owned()).or_default();
        if !revision.adapters.contains(&vendor.adapter) {
            revision.adapters.push(vendor.adapter);
        }
        for ep in vendor.endpoints {
            if ep.target_antigravity {
                continue;
            }
            if ep.http {
                revision
                    .providers
                    .entry((ep.client_path.to_owned(), CodeTransport::Http))
                    .or_default()
                    .push(provider_id.to_owned());
            }
            if ep.websocket {
                revision
                    .providers
                    .entry((ep.client_path.to_owned(), CodeTransport::WebSocket))
                    .or_default()
                    .push(provider_id.to_owned());
            }
        }
        revision.vendors.insert(provider_id.to_owned(), vendor);
    }

    for revision in revisions.values_mut() {
        revision.adapters.sort_by_key(|a| format!("{a:?}"));
        for providers in revision.providers.values_mut() {
            providers.sort();
            providers.dedup();
        }
    }

    for route in code_routes.values() {
        let Some(revision) = revisions.get_mut(&route.revision_id) else {
            continue;
        };
        if route.messages_to_codex {
            let list = translated_http_providers(revision, route, "v1/messages");
            revision
                .providers
                .insert(("v1/messages".to_owned(), CodeTransport::Http), list);
        }
        if route.chat_to_antigravity || route.chat_to_codex {
            let list = translated_http_providers(revision, route, "v1/chat/completions");
            revision.providers.insert(
                ("v1/chat/completions".to_owned(), CodeTransport::Http),
                list,
            );
        }
    }
    revisions
}

fn translated_http_providers(
    revision: &CodeRevision,
    route: &CodeRoute,
    path: &str,
) -> Vec<String> {
    let mut out: Vec<String> = revision
        .vendors
        .iter()
        .filter_map(|(provider_id, vendor)| {
            vendor
                .route_endpoint(route, path)
                .filter(|ep| ep.http)
                .map(|_| provider_id.clone())
        })
        .collect();
    out.sort();
    out
}

pub fn code_paid_protocol(
    provider: &Provider,
    model: &str,
    delivery_modes: &[&str],
) -> Option<CodeProtocol> {
    let connector = provider.connector().ok()?;
    if connector.credential_source == "caller"
        || !provider.options.operation_defaults.is_empty()
        || !provider.options.models.is_empty()
        || provider.plugin.is_some()
        || connector.envelops_messages()
    {
        return None;
    }
    let family = connector.target_family(WireFormat::Chat).ok()?;
    let protocol = match family {
        WireFormat::Responses => CodeProtocol::Responses,
        WireFormat::Anthropic => CodeProtocol::Messages,
        WireFormat::Chat => CodeProtocol::Chat,
        _ => return None,
    };
    let surface = family.surface();
    let deliveries: &[&str] = if delivery_modes.is_empty() {
        &["unary", "streaming"]
    } else {
        delivery_modes
    };
    let supported = deliveries
        .iter()
        .any(|mode| provider.supports(model, "generation", surface, mode));
    supported.then_some(protocol)
}

pub fn code_paid_limits_match(
    live_provider: Option<&Limits>,
    frozen_provider: Option<&Limits>,
    live_slot: &Slot,
    frozen_slot: &Slot,
) -> bool {
    live_provider == frozen_provider && live_slot.limits == frozen_slot.limits
}
