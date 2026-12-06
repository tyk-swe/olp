use std::collections::BTreeMap;
use std::net::IpAddr;

use olp_domain::code::{Adapter, Protocol, Route};
use olp_domain::problem::Problem;

use crate::adapter::{self, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE, Transport, Vendor};
use crate::aliases::RouteExt;
use crate::client::{Offer, offer_adapters, paid_protocol};
use crate::contract::{ModelCapability, Operation};

pub(crate) fn paid_capability(
    protocol: Protocol,
    streaming: bool,
) -> (ModelCapability, Vec<String>) {
    let clients = |list: &[&str]| -> Vec<String> {
        if streaming {
            list.iter().map(|&s| s.to_owned()).collect()
        } else {
            Vec::new()
        }
    };
    match protocol {
        Protocol::Responses => (
            ModelCapability {
                protocol,
                path: "v1/responses".to_owned(),
                transports: vec!["http".to_owned()],
            },
            clients(&[CLIENT_CODEX, CLIENT_OPENCODE]),
        ),
        Protocol::Messages => (
            ModelCapability {
                protocol,
                path: "v1/messages".to_owned(),
                transports: vec!["http".to_owned()],
            },
            clients(&[CLIENT_CLAUDE_CODE, CLIENT_OPENCODE]),
        ),
        Protocol::Chat => (
            ModelCapability {
                protocol,
                path: "v1/chat/completions".to_owned(),
                transports: vec!["http".to_owned()],
            },
            clients(&[CLIENT_OPENCODE]),
        ),
    }
}

pub(crate) fn model_capabilities(
    route: &Route,
    id: &str,
    declarations: &[Vendor],
    mut extra: Vec<ModelCapability>,
) -> Vec<ModelCapability> {
    for decl in declarations {
        for (path, proto) in [
            ("v1/messages", Protocol::Messages),
            ("v1/chat/completions", Protocol::Chat),
        ] {
            if let Some(target) = adapter::route_endpoint(route, decl, path)
                && target.client_path != path
                && decl.serves_model(target.protocol, id)
            {
                extra.push(ModelCapability {
                    protocol: proto,
                    path: path.to_owned(),
                    transports: vec!["http".to_owned()],
                });
            }
        }
        for ep in decl.endpoints() {
            if !ep.target.enabled(route) || !decl.serves_model(ep.protocol, id) {
                continue;
            }
            let mut transports = Vec::new();
            if ep.supports(Transport::HTTP) {
                transports.push("http".to_owned());
            }
            if ep.supports(Transport::WEBSOCKET) {
                transports.push("websocket".to_owned());
            }
            extra.push(ModelCapability {
                protocol: ep.protocol,
                path: ep.client_path.to_owned(),
                transports,
            });
        }
    }
    let mut deduped = Vec::new();
    for cap in extra {
        if !deduped.contains(&cap) {
            deduped.push(cap);
        }
    }
    deduped
}

pub(crate) fn model_clients(
    route: &Route,
    id: &str,
    declarations: &[Vendor],
    mut extra: Vec<String>,
) -> Vec<String> {
    for decl in declarations {
        for client in adapter::route_clients(route, decl) {
            if adapter::route_client_protocol(route, decl, client, id).is_some() {
                extra.push(client.to_owned());
            }
        }
    }
    let mut deduped = Vec::new();
    for c in extra {
        if !deduped.contains(&c) {
            deduped.push(c);
        }
    }
    deduped
}

pub(crate) fn offer_through(
    offers: &[Offer],
    route: &Route,
    client: &str,
    models: &[String],
) -> Option<BTreeMap<String, Adapter>> {
    let any_paid = models
        .iter()
        .any(|m| paid_protocol(offers, route, m, client).is_some());
    let any_sub = models
        .iter()
        .any(|m| paid_protocol(offers, route, m, client).is_none());
    if any_paid && any_sub {
        return None;
    }
    let mut chosen: Vec<Option<Adapter>> = vec![None; models.len()];
    if !choose_adapters(offers, route, client, models, 0, &mut chosen) {
        return None;
    }
    let mut out = BTreeMap::new();
    for (m, a) in models.iter().zip(chosen) {
        if let Some(adapter) = a {
            out.insert(m.clone(), adapter);
        }
    }
    Some(out)
}

fn choose_adapters(
    offers: &[Offer],
    route: &Route,
    client: &str,
    models: &[String],
    idx: usize,
    chosen: &mut [Option<Adapter>],
) -> bool {
    if idx == models.len() {
        return offers_reach(offers, route, client, models, chosen);
    }
    if paid_protocol(offers, route, &models[idx], client).is_some() {
        return choose_adapters(offers, route, client, models, idx + 1, chosen);
    }
    for a in offer_adapters(offers, route, &models[idx]) {
        if let Some(vendor) = adapter::lookup(a)
            && route_reaches(route, &vendor, client, &models[idx])
        {
            chosen[idx] = Some(a);
            if choose_adapters(offers, route, client, models, idx + 1, chosen) {
                return true;
            }
            chosen[idx] = None;
        }
    }
    false
}

fn offers_reach(
    offers: &[Offer],
    route: &Route,
    client: &str,
    models: &[String],
    through: &[Option<Adapter>],
) -> bool {
    let mut alike: Vec<(Adapter, Vec<String>)> = Vec::new();
    for offer in offers {
        let Some(offer_adapter) = offer.adapter else {
            continue;
        };
        let Some(vendor) = adapter::lookup(offer_adapter) else {
            continue;
        };
        let mut served = Vec::new();
        for (i, model) in models.iter().enumerate() {
            let Ok(resolved) = route.resolve_model(&Operation {
                model: model.clone(),
                ..Operation::default()
            }) else {
                return false;
            };
            let Some(sender_adapter) = through[i] else {
                continue;
            };
            let Some(sender) = adapter::lookup(sender_adapter) else {
                continue;
            };
            if let (Some(proto), Some(sent)) = (
                adapter::route_client_protocol(route, &vendor, client, &resolved.model),
                adapter::route_client_protocol(route, &sender, client, &resolved.model),
            ) && proto == sent
                && offer.models.iter().any(|m| m == &resolved.model)
            {
                served.push(model.clone());
            }
        }
        if !served.is_empty()
            && !alike
                .iter()
                .any(|(a, ms)| *a == offer_adapter && ms == &served)
        {
            alike.push((offer_adapter, served));
        }
    }
    let unpaid: Vec<String> = models
        .iter()
        .filter(|m| paid_protocol(offers, route, m, client).is_none())
        .cloned()
        .collect();
    joins(&alike, &[], &unpaid)
}

fn joins(
    alike: &[(Adapter, Vec<String>)],
    tree: &[(Adapter, Vec<String>)],
    models: &[String],
) -> bool {
    for (i, model) in models.iter().enumerate() {
        let mut rest = Vec::with_capacity(models.len() - 1);
        rest.extend_from_slice(&models[..i]);
        rest.extend_from_slice(&models[i + 1..]);
        if tree.iter().any(|(_, ms)| ms.contains(model)) {
            if !joins(alike, tree, &rest) {
                return false;
            }
            continue;
        }
        let mut joined = false;
        for entry in alike {
            if entry.1.contains(model) && !tree.iter().any(|(a, _)| *a == entry.0) {
                let mut next_tree = tree.to_vec();
                next_tree.push(entry.clone());
                if !joins(alike, &next_tree, &rest) {
                    return false;
                }
                joined = true;
            }
        }
        if !joined {
            return false;
        }
    }
    true
}

pub(crate) fn route_reaches(route: &Route, vendor: &Vendor, client: &str, model: &str) -> bool {
    let Ok(resolved) = route.resolve_model(&Operation {
        model: model.to_owned(),
        ..Operation::default()
    }) else {
        return false;
    };
    adapter::route_client_protocol(route, vendor, client, &resolved.model).is_some()
}

pub(crate) fn client_base_url(raw: &str, path: &str) -> Result<String, Problem> {
    if raw.contains('?') || raw.contains('#') || raw.contains('@') {
        return Err(Problem::invalid(
            "gateway_url",
            "Use the public HTTPS gateway URL without credentials, query or fragment.",
        ));
    }
    let Some((scheme, rest)) = raw.split_once("://") else {
        return Err(Problem::invalid(
            "gateway_url",
            "Use the public HTTPS gateway URL without credentials, query or fragment.",
        ));
    };
    let (authority, existing_path) = match rest.find('/') {
        Some(idx) => (&rest[..idx], &rest[idx..]),
        None => (rest, ""),
    };
    if authority.is_empty() {
        return Err(Problem::invalid(
            "gateway_url",
            "Use the public HTTPS gateway URL without credentials, query or fragment.",
        ));
    }
    let host = extract_hostname(authority);
    let local = host.eq_ignore_ascii_case("localhost")
        || host.parse::<IpAddr>().is_ok_and(|ip| ip.is_loopback());
    if scheme != "https" && !(scheme == "http" && local) {
        return Err(Problem::invalid(
            "gateway_url",
            "Use HTTPS, or HTTP on loopback for local development.",
        ));
    }
    let trimmed = existing_path.trim_end_matches('/');
    Ok(format!("{scheme}://{authority}{trimmed}{path}"))
}

fn extract_hostname(authority: &str) -> &str {
    if let Some(rest) = authority.strip_prefix('[') {
        return rest.split(']').next().unwrap_or("");
    }
    authority.split(':').next().unwrap_or("")
}
