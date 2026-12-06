pub mod results;
pub mod store;
pub mod syncer;
pub mod workflow_models;

use std::collections::{BTreeMap, HashSet};
use std::fmt;

use chrono::{DateTime, Utc};
use olp_domain::{ids, pricing};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};

use crate::owners::{Owner, OwnerKind};
use crate::types::{Basis, LimitsError, valid_decimal};

pub use results::{
    resolve_not_accepted_tx, result_replay_tx, settle_agent_tx, settle_tool_tx, settle_tx,
};
pub use store::{
    Store, abandon_dispatch_tx, bump_owner_versions_tx, mark_dispatched_tx, mark_unknown_tx,
    prepare_tx,
};
pub use syncer::Syncer;
pub use workflow_models::WORKFLOW_MODEL_LEASE_DURATION;

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Affinity {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tool_alias: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub input_digest: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub transcript_digest: String,
    pub release_id: String,
    pub revision_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub route_revision_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub provider_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub provider_revision_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub target_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub slot_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub credential_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub pricing_revision_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub rate_card_revision_id: String,
}

impl Affinity {
    pub fn is_valid(&self) -> bool {
        let optional = [
            &self.route_revision_id,
            &self.provider_id,
            &self.provider_revision_id,
            &self.target_id,
            &self.slot_id,
            &self.credential_id,
            &self.pricing_revision_id,
            &self.rate_card_revision_id,
        ];
        ids::valid(&self.release_id)
            && ids::valid(&self.revision_id)
            && optional.iter().all(|id| optional_id(id))
            && digest_text(&self.input_digest)
            && digest_text(&self.transcript_digest)
            && (self.tool_alias.is_empty() || ids::valid_tool_alias(&self.tool_alias))
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Kind {
    Api,
    Model,
    Tool,
    Agent,
}

impl Kind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Api => "api",
            Self::Model => "model",
            Self::Tool => "tool",
            Self::Agent => "agent",
        }
    }

    pub const fn is_priced(self) -> bool {
        matches!(self, Self::Tool | Self::Agent)
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "api" => Some(Self::Api),
            "model" => Some(Self::Model),
            "tool" => Some(Self::Tool),
            "agent" => Some(Self::Agent),
            _ => None,
        }
    }
}

impl fmt::Display for Kind {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum State {
    Prepared,
    Ready,
    Dispatched,
    #[serde(rename = "outcome_unknown")]
    Unknown,
    Settled,
    Released,
    NotAccepted,
    Conflict,
}

impl State {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Prepared => "prepared",
            Self::Ready => "ready",
            Self::Dispatched => "dispatched",
            Self::Unknown => "outcome_unknown",
            Self::Settled => "settled",
            Self::Released => "released",
            Self::NotAccepted => "not_accepted",
            Self::Conflict => "conflict",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "prepared" => Some(Self::Prepared),
            "ready" => Some(Self::Ready),
            "dispatched" => Some(Self::Dispatched),
            "outcome_unknown" => Some(Self::Unknown),
            "settled" => Some(Self::Settled),
            "released" => Some(Self::Released),
            "not_accepted" => Some(Self::NotAccepted),
            "conflict" => Some(Self::Conflict),
            _ => None,
        }
    }
}

impl fmt::Display for State {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Intent {
    pub id: String,
    pub api_key_id: String,
    pub project_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub run_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub step_id: String,
    pub kind: Kind,
    #[serde(skip)]
    pub claim_id: String,
    pub affinity: Affinity,
    pub currency: String,
    pub cost_bound: String,
    pub charge_bound: String,
    pub prepared_until: DateTime<Utc>,
}

impl Intent {
    pub fn validate(&self) -> Result<(), LimitsError> {
        let identified = ids::valid(&self.id)
            && ids::valid(&self.api_key_id)
            && ids::valid(&self.claim_id)
            && optional_id(&self.project_id)
            && optional_id(&self.run_id)
            && optional_id(&self.step_id)
            && (!self.kind.is_priced() || !self.project_id.is_empty())
            && (self.run_id.is_empty() == self.step_id.is_empty());
        let bounded = pricing::valid_currency(&self.currency)
            && valid_amount(&self.cost_bound)
            && valid_amount(&self.charge_bound);
        if !identified || !bounded || !self.affinity.is_valid() {
            return Err(LimitsError::Conflict);
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ResultRecord {
    pub dispatch_id: String,
    pub result_digest: Vec<u8>,
    pub evidence_digest: Vec<u8>,
    pub event_id: String,
    pub cost: String,
    pub charge: String,
    pub final_result: bool,
    pub complete: bool,
    pub unpriced: bool,
    pub observed_at: Option<DateTime<Utc>>,
    pub resolves_result_digests: Vec<Vec<u8>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NonAcceptanceProof {
    pub dispatch_id: String,
    pub actor_id: String,
    pub evidence_digest: Vec<u8>,
}

pub struct Session {
    pub store: std::sync::Arc<Store>,
    pub syncer: std::sync::Arc<Syncer>,
}

impl Session {
    pub const fn new(store: std::sync::Arc<Store>, syncer: std::sync::Arc<Syncer>) -> Self {
        Self { store, syncer }
    }
}

pub fn optional_id(id: &str) -> bool {
    id.is_empty() || ids::valid(id)
}

pub fn digest_text(digest: &str) -> bool {
    if digest.is_empty() {
        return true;
    }
    digest.len() == 64
        && digest
            .bytes()
            .all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

pub fn valid_amount(raw: &str) -> bool {
    if !valid_decimal(raw) {
        return false;
    }
    let whole = raw.split_once('.').map_or(raw, |(w, _)| w);
    whole.trim_start_matches('0').len() <= 16
}

pub fn normalized_owners(owners: &[Owner]) -> Result<Vec<Owner>, LimitsError> {
    if owners.is_empty() || owners.len() > 128 {
        return Err(LimitsError::Conflict);
    }
    let mut kinds: BTreeMap<&str, OwnerKind> = BTreeMap::new();
    let mut seen: HashSet<(&str, Basis)> = HashSet::with_capacity(owners.len());
    for owner in owners {
        if !ids::valid(&owner.id) {
            return Err(LimitsError::Conflict);
        }
        let basis = owner.basis.normalized();
        if let Some(&existing_kind) = kinds.get(owner.id.as_str())
            && existing_kind != owner.kind
        {
            return Err(LimitsError::Conflict);
        }
        if !seen.insert((owner.id.as_str(), basis)) {
            return Err(LimitsError::Conflict);
        }
        kinds.insert(owner.id.as_str(), owner.kind);
    }
    let mut out = Vec::with_capacity(kinds.len() * 2);
    for (id, kind) in kinds {
        out.push(Owner::new(id, kind, Basis::Charge));
        out.push(Owner::new(id, kind, Basis::Cost));
    }
    Ok(out)
}

pub fn intent_digest(intent: &Intent, owners: &[Owner]) -> Result<[u8; 32], LimitsError> {
    #[derive(Serialize)]
    struct IdentityPayload<'a> {
        #[serde(rename = "Intent")]
        intent: &'a Intent,
        #[serde(rename = "Owners")]
        owners: &'a [Owner],
    }
    let bytes = serde_json::to_vec(&IdentityPayload { intent, owners })
        .map_err(|_| LimitsError::Conflict)?;
    let sum = Sha256::digest(&bytes);
    let mut out = [0_u8; 32];
    out.copy_from_slice(&sum);
    Ok(out)
}

pub fn resolution_digest(values: &[Vec<u8>]) -> Result<Vec<u8>, LimitsError> {
    if values.len() > 128 {
        return Err(LimitsError::Conflict);
    }
    let mut normalized = Vec::with_capacity(values.len());
    for v in values {
        if v.len() != 32 {
            return Err(LimitsError::Conflict);
        }
        normalized.push(hex::encode(v));
    }
    normalized.sort();
    for pair in normalized.windows(2) {
        if pair[0] == pair[1] {
            return Err(LimitsError::Conflict);
        }
    }
    let raw = serde_json::to_vec(&normalized).map_err(|_| LimitsError::Conflict)?;
    Ok(Sha256::digest(&raw).to_vec())
}
