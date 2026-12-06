use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::code::{Protocol, Refusal, Route};
use olp_platform::upstream::Class as UpstreamClass;
use olp_plugins::abi::Manifest;

use crate::adapter::classify;
use crate::adapter::classify_plans_more::QWEN_QUOTA_ENVELOPE;
use crate::adapter::{
    AllowanceSignalInfo, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE, Classification,
    ClientSpec, Endpoint, Rejection, Vendor,
};
use crate::contract::{Authorization, Dispatch};
use crate::cycle::next_monthly_reset;
use crate::headers::{Headers, canonical_header_key, is_valid_header_value};

impl Vendor {
    pub fn manifest(&self) -> Manifest {
        (self.manifest_fn)()
    }

    pub fn profiles(&self) -> &'static [&'static str] {
        self.profiles
    }

    pub fn compatibility_originator(&self, route: &Route) -> &'static str {
        self.compatibility_originator_fn.map_or("", |f| f(route))
    }

    pub fn endpoints(&self) -> &[Endpoint] {
        &self.endpoints
    }

    pub fn endpoint(&self, path: &str) -> Option<Endpoint> {
        self.endpoints
            .iter()
            .find(|e| e.client_path == path)
            .cloned()
    }

    pub fn clients(&self) -> Vec<&'static str> {
        self.clients.iter().map(|c| c.id).collect()
    }

    pub fn client(&self, id: &str) -> Option<ClientSpec> {
        self.clients.iter().find(|c| c.id == id).cloned()
    }

    pub fn enrollment_notes(&self) -> &'static [&'static str] {
        self.enrollment_notes
    }

    pub fn notes(&self) -> &'static [&'static str] {
        self.notes
    }

    pub fn client_notes(&self, client: &str) -> &'static [&'static str] {
        self.client_notes.get(client).copied().unwrap_or(&[])
    }

    pub fn serves(&self, protocol: Protocol) -> bool {
        self.endpoints.iter().any(|e| e.protocol == protocol)
    }

    pub fn serves_model(&self, protocol: Protocol, model: &str) -> bool {
        if !self.serves(protocol) {
            return false;
        }
        if let Some(f) = self.model_protocol {
            return f(model) == Some(protocol);
        }
        true
    }

    pub fn protocol(&self, client: &str, model: &str) -> Option<Protocol> {
        let spec = self.client(client)?;
        let protocols: &[Protocol] = if let Some(p) = spec.protocol {
            match p {
                Protocol::Responses => &[Protocol::Responses],
                Protocol::Messages => &[Protocol::Messages],
                Protocol::Chat => &[Protocol::Chat],
            }
        } else {
            client_protocols(client)
        };
        protocols
            .iter()
            .copied()
            .find(|&p| self.serves_model(p, model))
    }

    pub fn address(&self, profile_id: &str) -> Option<String> {
        if !self.profiles.contains(&profile_id) {
            return None;
        }
        self.manifest()
            .profiles
            .into_iter()
            .find(|p| p.id == profile_id)
            .map(|p| p.hosting.address)
    }

    pub fn allowance_signal(&self, profile_id: &str) -> AllowanceSignalInfo {
        if !self.profiles.contains(&profile_id) {
            return AllowanceSignalInfo::default();
        }
        self.allowance_signals
            .get(profile_id)
            .copied()
            .unwrap_or_default()
    }

    pub fn authorize(
        &self,
        secret: &[u8],
        profile_id: &str,
        principal: &str,
        dispatch: &Dispatch,
        now: DateTime<Utc>,
    ) -> Result<Authorization, Refusal> {
        let Some(endpoint) = self.endpoint(&dispatch.client_path) else {
            return Err(Refusal::new(503, "code_configuration_unsupported"));
        };
        if dispatch.adapter != self.adapter
            || endpoint.protocol != dispatch.protocol
            || !self.profiles.contains(&profile_id)
        {
            return Err(Refusal::new(503, "code_configuration_unsupported"));
        }
        (self.credential_fn)(secret, profile_id, principal, &endpoint, now)
    }

    pub fn validate_authorization(
        &self,
        endpoint: &Endpoint,
        auth: &Authorization,
        principal: &str,
    ) -> Result<(), Refusal> {
        if auth.principal.is_empty() || auth.principal != principal {
            return Err(Refusal::new(409, "code_principal_mismatch"));
        }
        let mut seen = BTreeMap::new();
        let mut has_credential = false;
        let expected_cred = canonical_header_key(endpoint.credential_header);
        for (raw_name, values) in auth.headers.iter() {
            let name = canonical_header_key(raw_name);
            let allowed_extra = self
                .extra_headers
                .iter()
                .any(|extra| extra.eq_ignore_ascii_case(&name));
            if seen.insert(name.clone(), true).is_some()
                || (name != expected_cred && !allowed_extra)
                || values.len() != 1
            {
                return Err(Refusal::new(503, "code_authorization_invalid"));
            }
            if !is_valid_header_value(&values[0]) {
                return Err(Refusal::new(503, "code_authorization_invalid"));
            }
            if name == expected_cred {
                has_credential = !values[0].trim().is_empty();
            }
        }
        if !has_credential {
            return Err(Refusal::new(503, "code_authorization_invalid"));
        }
        Ok(())
    }

    pub fn classify(
        &self,
        endpoint: &Endpoint,
        status: u16,
        body: &[u8],
        headers: &Headers,
        now: DateTime<Utc>,
    ) -> Option<Classification> {
        if let Some(edge) = classify::classify_edge(status, body, headers, now) {
            return Some(edge);
        }
        self.classify_fn
            .and_then(|f| f(endpoint, status, body, headers, now))
    }

    pub fn initial_rejection(
        &self,
        endpoint: &Endpoint,
        status: u16,
        body: &[u8],
        headers: &Headers,
        now: DateTime<Utc>,
    ) -> Option<Rejection> {
        if let Some(f) = self.initial_rejection_fn
            && let Some(rej) = f(endpoint, status, body, headers, now)
        {
            return Some(rej);
        }
        if status == 429 {
            let classification = self.classify(endpoint, status, body, headers, now)?;
            if !classification.not_executed {
                return None;
            }
            return Some(Rejection {
                class: UpstreamClass::RateLimit,
                envelope: classification.envelope,
                retry_at: classification.retry_at,
            });
        }
        None
    }
}

fn client_protocols(client: &str) -> &'static [Protocol] {
    match client {
        CLIENT_CODEX => &[Protocol::Responses],
        CLIENT_CLAUDE_CODE => &[Protocol::Messages],
        CLIENT_OPENCODE => &[Protocol::Chat, Protocol::Messages, Protocol::Responses],
        _ => &[],
    }
}

pub fn route_endpoint(route: &Route, vendor: &Vendor, path: &str) -> Option<Endpoint> {
    if let Some(ep) = vendor.endpoint(path) {
        return ep.target.enabled(route).then_some(ep);
    }
    for tr in &vendor.translations {
        if tr.client_path == path && (tr.enabled)(route) {
            return vendor.endpoint(tr.upstream_endpoint);
        }
    }
    None
}

pub fn route_client_protocol(
    route: &Route,
    vendor: &Vendor,
    client: &str,
    model: &str,
) -> Option<Protocol> {
    if let Some(protocol) = vendor.protocol(client, model) {
        let enabled = vendor
            .endpoints
            .iter()
            .any(|ep| ep.protocol == protocol && ep.target.enabled(route));
        return enabled.then_some(protocol);
    }
    for tr in &vendor.translations {
        if tr.client.id == client && (tr.enabled)(route) {
            let ep = route_endpoint(route, vendor, tr.client_path)?;
            if vendor.serves_model(ep.protocol, model) {
                return Some(tr.protocol);
            }
            return None;
        }
    }
    None
}

pub fn route_client(route: &Route, vendor: &Vendor, client: &str) -> Option<ClientSpec> {
    if let Some(native) = vendor.client(client) {
        return Some(native);
    }
    for tr in &vendor.translations {
        if tr.client.id == client && !tr.client.provider.is_empty() && (tr.enabled)(route) {
            return Some(tr.client.clone());
        }
    }
    None
}

pub fn route_clients(route: &Route, vendor: &Vendor) -> Vec<&'static str> {
    let mut out = vendor.clients();
    for tr in &vendor.translations {
        if (tr.enabled)(route) {
            out.push(tr.client.id);
        }
    }
    out
}

pub fn with_cycle_reset(
    mut classification: Classification,
    cycle_anchor: Option<&str>,
    now: DateTime<Utc>,
) -> Classification {
    classification.retry_at = cycle_reset_at(
        &classification.envelope,
        classification.retry_at,
        cycle_anchor,
        now,
    );
    classification
}

pub fn rejection_with_cycle_reset(
    mut rejection: Rejection,
    cycle_anchor: Option<&str>,
    now: DateTime<Utc>,
) -> Rejection {
    rejection.retry_at = cycle_reset_at(&rejection.envelope, rejection.retry_at, cycle_anchor, now);
    rejection
}

fn cycle_reset_at(
    envelope: &str,
    retry_at: Option<DateTime<Utc>>,
    cycle_anchor: Option<&str>,
    now: DateTime<Utc>,
) -> Option<DateTime<Utc>> {
    if envelope != QWEN_QUOTA_ENVELOPE {
        return retry_at;
    }
    let anchor = cycle_anchor?;
    let reset = next_monthly_reset(anchor, now)?;
    if retry_at.is_none_or(|r| reset > r) {
        Some(reset)
    } else {
        retry_at
    }
}
