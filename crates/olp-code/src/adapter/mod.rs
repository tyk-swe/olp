mod classify;
mod classify_antigravity;
mod classify_plans;
mod classify_plans_more;
mod vendor_impl;
mod vendors;
mod vendors_plans;

use std::cmp::Ordering;
use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_connectors::{AuthMode, ConnectorKind};
use olp_domain::code::{Adapter, Protocol, Refusal, Route};
use olp_platform::upstream::Class as UpstreamClass;
use olp_plugins::abi::Manifest;
use serde::{Deserialize, Serialize};

use crate::contract::Authorization;
use crate::cooldowns::CooldownClass;
use crate::headers::Headers;

pub use classify::classify_edge;
pub use vendor_impl::{
    rejection_with_cycle_reset, route_client, route_client_protocol, route_clients, route_endpoint,
    with_cycle_reset,
};

pub const CLIENT_CODEX: &str = "codex";
pub const CLIENT_CLAUDE_CODE: &str = "claude-code";
pub const CLIENT_OPENCODE: &str = "opencode";

pub const CLAUDE_CODE_VERSION: &str = "latest";
pub const OPENCODE_VERSION: &str = "latest";

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub struct Transport(u8);

impl Transport {
    pub const NONE: Self = Self(0);
    pub const HTTP: Self = Self(1 << 0);
    pub const WEBSOCKET: Self = Self(1 << 1);
    pub const HTTP_AND_WS: Self = Self(Self::HTTP.0 | Self::WEBSOCKET.0);

    pub const fn contains(self, other: Self) -> bool {
        other.0 != 0 && (self.0 & other.0) == other.0
    }

    pub const fn is_valid(self) -> bool {
        self.0 != 0 && (self.0 & !Self::HTTP_AND_WS.0) == 0
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum IdentityPolicy {
    Codex,
    Client,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum ObservationPolicy {
    Usage,
    CodexAllowance,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Hash)]
pub enum Target {
    #[default]
    None,
    Antigravity,
}

impl Target {
    pub const fn enabled(self, route: &Route) -> bool {
        match self {
            Self::None => true,
            Self::Antigravity => route.chat_to_antigravity,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Endpoint {
    pub target: Target,
    pub client_path: &'static str,
    pub upstream_path: &'static str,
    pub stream_upstream_path: &'static str,
    pub alternate_base_url: &'static str,
    pub alternate_upstream_path: &'static str,
    pub protocol: Protocol,
    pub operation: &'static str,
    pub identity: IdentityPolicy,
    pub credential_header: &'static str,
    pub observation: ObservationPolicy,
    pub transports: Transport,
}

impl Endpoint {
    pub const fn supports(&self, transport: Transport) -> bool {
        self.transports.contains(transport)
    }

    pub const fn path(&self, stream: bool) -> &'static str {
        if stream && !self.stream_upstream_path.is_empty() {
            self.stream_upstream_path
        } else {
            self.upstream_path
        }
    }

    pub fn is_valid(&self) -> bool {
        if self.target != Target::None
            && (self.target != Target::Antigravity
                || self.protocol != Protocol::Chat
                || self.transports != Transport::HTTP)
        {
            return false;
        }
        if self.client_path.is_empty()
            || self.upstream_path.is_empty()
            || self.credential_header.is_empty()
            || !self.transports.is_valid()
        {
            return false;
        }
        if self.identity == IdentityPolicy::Codex && self.protocol != Protocol::Responses {
            return false;
        }
        if self.observation == ObservationPolicy::CodexAllowance
            && self.protocol != Protocol::Responses
        {
            return false;
        }
        if self.supports(Transport::WEBSOCKET)
            && (self.protocol != Protocol::Responses || self.operation != "responses")
        {
            return false;
        }
        match self.protocol {
            Protocol::Responses => matches!(self.operation, "responses" | "responses/compact"),
            Protocol::Messages => self.operation == "messages",
            Protocol::Chat => self.operation == "chat/completions",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ClientSpec {
    pub id: &'static str,
    pub provider: &'static str,
    pub url_suffix: &'static str,
    pub protocol: Option<Protocol>,
}

#[derive(Debug, Clone)]
pub struct Translation {
    pub client_path: &'static str,
    pub upstream_endpoint: &'static str,
    pub protocol: Protocol,
    pub client: ClientSpec,
    pub enabled: fn(&Route) -> bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum AllowanceSignal {
    #[serde(rename = "proven")]
    Proven,
    #[serde(rename = "none")]
    None,
    #[serde(rename = "remains-unqualified")]
    RemainsUnqualified,
}

impl AllowanceSignal {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Proven => "proven",
            Self::None => "none",
            Self::RemainsUnqualified => "remains-unqualified",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AllowanceSignalInfo {
    pub signal: AllowanceSignal,
    pub reason: &'static str,
    pub active_qualified: bool,
}

impl Default for AllowanceSignalInfo {
    fn default() -> Self {
        Self {
            signal: AllowanceSignal::None,
            reason: "",
            active_qualified: false,
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CooldownScope {
    Credential,
    Model,
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "mirrors Go adapter.Classification orthogonal action flags"
)]
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Classification {
    pub class: CooldownClass,
    pub scope: CooldownScope,
    pub retry_at: Option<DateTime<Utc>>,
    pub envelope: String,
    pub not_executed: bool,
    pub suppress_fallback: bool,
    pub evict_edge_pool: bool,
    pub deactivate_credential: bool,
    pub retry_in_place: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Rejection {
    pub class: UpstreamClass,
    pub envelope: String,
    pub retry_at: Option<DateTime<Utc>>,
}

type CredentialFn =
    fn(&[u8], &str, &str, &Endpoint, DateTime<Utc>) -> Result<Authorization, Refusal>;
type ClassifyFn = fn(&Endpoint, u16, &[u8], &Headers, DateTime<Utc>) -> Option<Classification>;
type InitialRejectionFn = fn(&Endpoint, u16, &[u8], &Headers, DateTime<Utc>) -> Option<Rejection>;

#[derive(Clone)]
pub struct Vendor {
    pub adapter: Adapter,
    pub name: &'static str,
    pub key_grant: bool,
    pub(crate) profiles: &'static [&'static str],
    pub(crate) manifest_fn: fn() -> Manifest,
    pub(crate) endpoints: Vec<Endpoint>,
    pub(crate) translations: Vec<Translation>,
    pub(crate) model_protocol: Option<fn(&str) -> Option<Protocol>>,
    pub(crate) credential_fn: CredentialFn,
    pub(crate) classify_fn: Option<ClassifyFn>,
    pub(crate) initial_rejection_fn: Option<InitialRejectionFn>,
    pub(crate) compatibility_originator_fn: Option<fn(&Route) -> &'static str>,
    pub(crate) allowance_signals: BTreeMap<&'static str, AllowanceSignalInfo>,
    pub(crate) extra_headers: &'static [&'static str],
    pub(crate) clients: Vec<ClientSpec>,
    pub(crate) enrollment_notes: &'static [&'static str],
    pub(crate) notes: &'static [&'static str],
    pub(crate) client_notes: BTreeMap<&'static str, &'static [&'static str]>,
}

impl std::fmt::Debug for Vendor {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Vendor")
            .field("adapter", &self.adapter)
            .field("name", &self.name)
            .field("profiles", &self.profiles)
            .finish_non_exhaustive()
    }
}

pub fn all_vendors() -> Vec<Vendor> {
    vendors::all_vendors()
}

pub fn validate_registry() -> Result<(), String> {
    let registry = all_vendors();
    let mut paths: BTreeMap<&str, Endpoint> = BTreeMap::new();
    let mut seen_profiles: BTreeMap<&str, bool> = BTreeMap::new();
    let mut seen_adapters: BTreeMap<String, bool> = BTreeMap::new();
    for v in &registry {
        let key = format!("{:?}", v.adapter);
        if seen_adapters.insert(key, true).is_some() || v.endpoints.is_empty() {
            return Err(format!("invalid code adapter {:?}", v.adapter));
        }
        for &profile in v.profiles {
            if v.address(profile).is_none() || seen_profiles.insert(profile, true).is_some() {
                return Err(format!("invalid code profile {profile:?}"));
            }
        }
        let mut seen_ep = BTreeMap::new();
        for ep in &v.endpoints {
            if seen_ep.insert(ep.client_path, true).is_some() || !ep.is_valid() {
                return Err(format!(
                    "invalid code endpoint {:?}/{}",
                    v.adapter, ep.client_path
                ));
            }
            if let Some(prior) = paths.get(ep.client_path)
                && (prior.protocol != ep.protocol
                    || prior.identity != ep.identity
                    || prior.operation != ep.operation)
            {
                return Err(format!(
                    "inconsistent code request semantics for {}",
                    ep.client_path
                ));
            }
            paths.insert(ep.client_path, ep.clone());
        }
    }
    Ok(())
}

pub fn lookup(adapter: Adapter) -> Option<Vendor> {
    all_vendors().into_iter().find(|v| v.adapter == adapter)
}

pub fn for_connection(
    kind: ConnectorKind,
    auth_mode: AuthMode,
    profile_id: &str,
) -> Option<Vendor> {
    if kind != ConnectorKind::Plugin || auth_mode != AuthMode::Grant {
        return None;
    }
    all_vendors()
        .into_iter()
        .find(|v| v.profiles.contains(&profile_id))
}

pub fn for_path(path: &str) -> Option<Endpoint> {
    for v in all_vendors() {
        if let Some(ep) = v.endpoint(path) {
            return Some(ep);
        }
    }
    None
}

pub fn compare_adapter(a: Adapter, b: Adapter) -> Ordering {
    adapter_rank(a).cmp(&adapter_rank(b))
}

fn adapter_rank(adapter: Adapter) -> usize {
    let list = all_vendors();
    list.iter()
        .position(|v| v.adapter == adapter)
        .unwrap_or(list.len())
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ProfileAdapter {
    pub profile_id: &'static str,
    pub adapter: Adapter,
}

pub fn profile_adapters() -> Vec<ProfileAdapter> {
    let mut out = Vec::new();
    for v in all_vendors() {
        for &profile_id in v.profiles {
            out.push(ProfileAdapter {
                profile_id,
                adapter: v.adapter,
            });
        }
    }
    out
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ProfileAllowanceSignal {
    pub profile_id: &'static str,
    pub info: AllowanceSignalInfo,
}

pub fn qualified_profile_ids() -> Vec<String> {
    let mut out = Vec::new();
    for v in all_vendors() {
        for &profile in v.profiles {
            if v.allowance_signal(profile).active_qualified {
                out.push(profile.to_owned());
            }
        }
    }
    out
}

pub fn profile_allowance_signals() -> Vec<ProfileAllowanceSignal> {
    let mut out = Vec::new();
    for v in all_vendors() {
        for &profile in v.profiles {
            if let Some(&info) = v.allowance_signals.get(profile) {
                out.push(ProfileAllowanceSignal {
                    profile_id: profile,
                    info,
                });
            }
        }
    }
    out
}

pub fn allowance_signal_for_profile(
    kind: ConnectorKind,
    auth_mode: AuthMode,
    profile_id: &str,
) -> Option<AllowanceSignalInfo> {
    let vendor = for_connection(kind, auth_mode, profile_id)?;
    Some(vendor.allowance_signal(profile_id))
}
