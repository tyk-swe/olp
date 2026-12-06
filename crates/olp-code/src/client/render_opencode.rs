use std::collections::BTreeMap;

use olp_domain::code::{Adapter, Protocol, Route};
use olp_domain::problem::Problem;
use serde::Serialize;

use crate::adapter::{self, CLIENT_OPENCODE};
use crate::aliases::RouteExt;
use crate::client::offers::route_reaches;
use crate::client::{Offer, offer_adapters, paid_protocol};
use crate::contract::Operation;

#[derive(Serialize)]
struct OpenCodeDoc {
    #[serde(rename = "$schema")]
    schema: &'static str,
    model: String,
    small_model: String,
    agent: BTreeMap<&'static str, OpenCodeAgent>,
    enabled_providers: Vec<String>,
    provider: BTreeMap<String, OpenCodeSettings>,
}

#[derive(Serialize)]
struct OpenCodeAgent {
    model: String,
}

#[derive(Serialize)]
struct OpenCodeSettings {
    options: OpenCodeOptions,
    whitelist: Vec<String>,
    models: BTreeMap<String, OpenCodeModelDef>,
}

#[derive(Serialize)]
struct OpenCodeOptions {
    #[serde(rename = "baseURL")]
    base_url: String,
    #[serde(rename = "apiKey")]
    api_key: String,
}

#[derive(Serialize)]
struct OpenCodeModelDef {
    id: String,
    name: String,
    provider: OpenCodeModelProvider,
}

#[derive(Serialize)]
struct OpenCodeModelProvider {
    npm: String,
}

#[allow(
    clippy::too_many_arguments,
    reason = "matches exact OpenCode document renderer inputs"
)]
pub fn opencode_configuration(
    route: &Route,
    adapters: &[Adapter],
    offers: &[Offer],
    through: &BTreeMap<String, Adapter>,
    native: &[String],
    base_url: &str,
    model: &str,
    plan: &str,
    small: &str,
) -> Result<String, Problem> {
    let (whitelists, qualified) = classify_opencode_models(route, offers, through, native);
    let mut enabled_providers = Vec::new();
    let mut providers = BTreeMap::new();
    append_subscription_providers(
        route,
        adapters,
        &whitelists,
        base_url,
        &mut enabled_providers,
        &mut providers,
    );
    append_paid_providers(
        route,
        offers,
        native,
        base_url,
        &mut enabled_providers,
        &mut providers,
    );
    let doc = OpenCodeDoc {
        schema: "https://opencode.ai/config.json",
        model: qualified.get(model).cloned().unwrap_or_default(),
        small_model: qualified.get(small).cloned().unwrap_or_default(),
        agent: BTreeMap::from([(
            "plan",
            OpenCodeAgent {
                model: qualified.get(plan).cloned().unwrap_or_default(),
            },
        )]),
        enabled_providers,
        provider: providers,
    };
    let mut text = serde_json::to_string_pretty(&doc)
        .map_err(|_| Problem::fail(500, "internal_error", "Failed to render OpenCode setup."))?;
    text.push('\n');
    Ok(text)
}

fn classify_opencode_models(
    route: &Route,
    offers: &[Offer],
    through: &BTreeMap<String, Adapter>,
    native: &[String],
) -> (BTreeMap<String, Vec<String>>, BTreeMap<String, String>) {
    let mut whitelists: BTreeMap<String, Vec<String>> = BTreeMap::new();
    let mut qualified: BTreeMap<String, String> = BTreeMap::new();
    for m in native {
        if let Some(proto) = paid_protocol(offers, route, m, CLIENT_OPENCODE) {
            qualified.insert(m.clone(), format!("olp-paid-{}/{m}", protocol_str(proto)));
            continue;
        }
        let candidates = match through.get(m) {
            Some(&a) => vec![a],
            None => offer_adapters(offers, route, m),
        };
        for a in candidates {
            let Some(vendor) = adapter::lookup(a) else {
                continue;
            };
            let Ok(resolved) = route.resolve_model(&Operation {
                model: m.clone(),
                ..Operation::default()
            }) else {
                continue;
            };
            if !route_reaches(route, &vendor, CLIENT_OPENCODE, &resolved.model) {
                continue;
            }
            if let Some(client_spec) = adapter::route_client(route, &vendor, CLIENT_OPENCODE)
                && !client_spec.provider.is_empty()
            {
                whitelists
                    .entry(format!("{a:?}"))
                    .or_default()
                    .push(m.clone());
                qualified.insert(m.clone(), format!("{}/{m}", client_spec.provider));
                break;
            }
        }
    }
    (whitelists, qualified)
}

fn append_subscription_providers(
    route: &Route,
    adapters: &[Adapter],
    whitelists: &BTreeMap<String, Vec<String>>,
    base_url: &str,
    enabled_providers: &mut Vec<String>,
    providers: &mut BTreeMap<String, OpenCodeSettings>,
) {
    for &a in adapters {
        let Some(models) = whitelists.get(&format!("{a:?}")) else {
            continue;
        };
        if models.is_empty() {
            continue;
        }
        let Some(vendor) = adapter::lookup(a) else {
            continue;
        };
        let Some(client_spec) = adapter::route_client(route, &vendor, CLIENT_OPENCODE) else {
            continue;
        };
        let mut defs = BTreeMap::new();
        for m in models {
            let resolved = route
                .resolve_model(&Operation {
                    model: m.clone(),
                    ..Operation::default()
                })
                .ok();
            let proto = resolved
                .as_ref()
                .and_then(|r| {
                    adapter::route_client_protocol(route, &vendor, CLIENT_OPENCODE, &r.model)
                })
                .unwrap_or(Protocol::Chat);
            defs.insert(
                m.clone(),
                OpenCodeModelDef {
                    id: m.clone(),
                    name: m.clone(),
                    provider: OpenCodeModelProvider {
                        npm: opencode_sdk(proto).to_owned(),
                    },
                },
            );
        }
        enabled_providers.push(client_spec.provider.to_owned());
        providers.insert(
            client_spec.provider.to_owned(),
            OpenCodeSettings {
                options: OpenCodeOptions {
                    base_url: format!("{base_url}{}", client_spec.url_suffix),
                    api_key: "{env:OLP_API_KEY}".to_owned(),
                },
                whitelist: models.clone(),
                models: defs,
            },
        );
    }
}

fn append_paid_providers(
    route: &Route,
    offers: &[Offer],
    native: &[String],
    base_url: &str,
    enabled_providers: &mut Vec<String>,
    providers: &mut BTreeMap<String, OpenCodeSettings>,
) {
    for proto in [Protocol::Responses, Protocol::Messages, Protocol::Chat] {
        let models: Vec<String> = native
            .iter()
            .filter(|m| paid_protocol(offers, route, m, CLIENT_OPENCODE) == Some(proto))
            .cloned()
            .collect();
        if models.is_empty() {
            continue;
        }
        let sdk = opencode_sdk(proto);
        let mut defs = BTreeMap::new();
        for m in &models {
            defs.insert(
                m.clone(),
                OpenCodeModelDef {
                    id: m.clone(),
                    name: m.clone(),
                    provider: OpenCodeModelProvider {
                        npm: sdk.to_owned(),
                    },
                },
            );
        }
        let name = format!("olp-paid-{}", protocol_str(proto));
        enabled_providers.push(name.clone());
        providers.insert(
            name,
            OpenCodeSettings {
                options: OpenCodeOptions {
                    base_url: format!("{base_url}/v1"),
                    api_key: "{env:OLP_API_KEY}".to_owned(),
                },
                whitelist: models,
                models: defs,
            },
        );
    }
}

const fn opencode_sdk(protocol: Protocol) -> &'static str {
    match protocol {
        Protocol::Responses => "@ai-sdk/openai",
        Protocol::Messages => "@ai-sdk/anthropic",
        Protocol::Chat => "@ai-sdk/openai-compatible",
    }
}

const fn protocol_str(protocol: Protocol) -> &'static str {
    match protocol {
        Protocol::Responses => "responses",
        Protocol::Messages => "messages",
        Protocol::Chat => "chat",
    }
}
