use std::fmt;

use olp_domain::authority::OwnerKind as DomainOwnerKind;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::types::Basis;

const AGGREGATE_NAMESPACE: Uuid = Uuid::from_bytes([
    0xe7, 0xd0, 0x30, 0x5c, 0x72, 0x2f, 0x54, 0x84, 0x99, 0xa2, 0x69, 0xa0, 0x19, 0xfd, 0x74, 0xd5,
]);
const END_USER_NAMESPACE: Uuid = Uuid::from_bytes([
    0x15, 0xdc, 0x46, 0x71, 0xa7, 0x80, 0x57, 0x23, 0x82, 0x75, 0xfd, 0xb6, 0xc9, 0xf9, 0x0e, 0xb4,
]);
const SHARED_QUOTA_NAMESPACE: Uuid = Uuid::from_bytes([
    0x4c, 0x2f, 0x8a, 0x61, 0xb7, 0xd3, 0x5e, 0x09, 0xa4, 0x16, 0x9d, 0x2b, 0x6f, 0x83, 0xc1, 0xa7,
]);

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum OwnerKind {
    Key,
    Group,
    EndUser,
    Aggregate,
    Supply,
}

impl OwnerKind {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Key => "key",
            Self::Group => "group",
            Self::EndUser => "end_user",
            Self::Aggregate => "aggregate",
            Self::Supply => "supply",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "key" => Some(Self::Key),
            "group" => Some(Self::Group),
            "end_user" => Some(Self::EndUser),
            "aggregate" => Some(Self::Aggregate),
            "supply" => Some(Self::Supply),
            _ => None,
        }
    }
}

impl From<DomainOwnerKind> for OwnerKind {
    fn from(value: DomainOwnerKind) -> Self {
        match value {
            DomainOwnerKind::Key => Self::Key,
            DomainOwnerKind::Group => Self::Group,
            DomainOwnerKind::EndUser => Self::EndUser,
            DomainOwnerKind::Aggregate => Self::Aggregate,
            DomainOwnerKind::Supply => Self::Supply,
        }
    }
}

impl From<OwnerKind> for DomainOwnerKind {
    fn from(value: OwnerKind) -> Self {
        match value {
            OwnerKind::Key => Self::Key,
            OwnerKind::Group => Self::Group,
            OwnerKind::EndUser => Self::EndUser,
            OwnerKind::Aggregate => Self::Aggregate,
            OwnerKind::Supply => Self::Supply,
        }
    }
}

impl fmt::Display for OwnerKind {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
pub struct Owner {
    #[serde(rename = "ID")]
    pub id: String,
    #[serde(rename = "Kind")]
    pub kind: OwnerKind,
    #[serde(rename = "Basis")]
    pub basis: Basis,
}

impl Owner {
    pub fn new(id: impl Into<String>, kind: OwnerKind, basis: Basis) -> Self {
        Self {
            id: id.into(),
            kind,
            basis,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SharedMembership {
    pub lookup: String,
    pub ceiling: i64,
    pub members: Vec<String>,
}

pub fn aggregate_budget_id(level: &str, subject: &str) -> String {
    let mut name = Vec::with_capacity(level.len() + 1 + subject.len());
    name.extend_from_slice(level.as_bytes());
    name.push(0);
    name.extend_from_slice(subject.as_bytes());
    uuid_v5(AGGREGATE_NAMESPACE, &name).to_string()
}

pub fn key_route_budget_id(key: &str, route: &str) -> String {
    aggregate_budget_id("key_route", &format!("{key}\0{route}"))
}

pub fn attribution_budget_id(project: &str, key: &str, value: &str) -> String {
    aggregate_budget_id("attribution", &format!("{project}\0{key}\0{value}"))
}

pub fn end_user_key_id(key_id: &str, digest: &str) -> String {
    uuid_v5(
        END_USER_NAMESPACE,
        format!("key\0{key_id}\0{digest}").as_bytes(),
    )
    .to_string()
}

pub fn end_user_project_id(project_id: &str, digest: &str) -> String {
    uuid_v5(
        END_USER_NAMESPACE,
        format!("project\0{project_id}\0{digest}").as_bytes(),
    )
    .to_string()
}

pub fn simple_uuid(value: &str) -> String {
    Uuid::parse_str(value).map_or_else(|_| value.to_owned(), |id| hex::encode(id.as_bytes()))
}

pub fn hyphenated_uuid(value: &str) -> String {
    Uuid::parse_str(value).map_or_else(|_| value.to_owned(), |id| id.to_string())
}

pub fn connection_lookup(provider_id: &str) -> String {
    format!("pc_{}", simple_uuid(provider_id))
}

pub fn slot_lookup(slot_id: &str) -> String {
    format!("ps_{}", simple_uuid(slot_id))
}

pub fn budget_group_lookup(id: &str) -> String {
    format!("bg_{}", simple_uuid(id))
}

pub fn route_lookup(route_id: &str) -> String {
    format!("rt_{}", simple_uuid(route_id))
}

pub fn aggregate_budget_lookup(owner: &str) -> String {
    format!("ab_{}", simple_uuid(owner))
}

pub fn end_user_lookup(account_id: &str) -> String {
    format!("eu_{}", simple_uuid(account_id))
}

pub fn shared_quota_lookup(group_id: &str) -> String {
    format!("sg_{}", simple_uuid(group_id))
}

pub fn shared_quota_member(provider_id: &str, model: &str) -> String {
    let id = uuid_v5(
        SHARED_QUOTA_NAMESPACE,
        format!("{provider_id}\0{model}").as_bytes(),
    );
    hex::encode(id.as_bytes())
}

fn uuid_v5(namespace: Uuid, name: &[u8]) -> Uuid {
    let mut input = Vec::with_capacity(16 + name.len());
    input.extend_from_slice(namespace.as_bytes());
    input.extend_from_slice(name);
    let digest = sha1_digest(&input);
    let mut bytes = [0_u8; 16];
    bytes.copy_from_slice(&digest[..16]);
    bytes[6] = (bytes[6] & 0x0f) | 0x50;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    Uuid::from_bytes(bytes)
}

fn sha1_digest(data: &[u8]) -> [u8; 20] {
    let mut state = [
        0x6745_2301_u32,
        0xefcd_ab89_u32,
        0x98ba_dcfe_u32,
        0x1032_5476_u32,
        0xc3d2_e1f0_u32,
    ];
    let bit_len = (data.len() as u64).wrapping_mul(8);
    let mut padded = Vec::with_capacity(data.len() + 72);
    padded.extend_from_slice(data);
    padded.push(0x80);
    while padded.len() % 64 != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());

    let (blocks, _) = padded.as_chunks::<64>();
    for chunk in blocks {
        sha1_compress(&mut state, chunk);
    }
    let mut out = [0_u8; 20];
    for (idx, word) in state.iter().enumerate() {
        out[idx * 4..(idx + 1) * 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

fn sha1_compress(state: &mut [u32; 5], block: &[u8; 64]) {
    let mut schedule = [0_u32; 80];
    let (word_bytes, _) = block.as_chunks::<4>();
    for (idx, word) in word_bytes.iter().enumerate() {
        schedule[idx] = u32::from_be_bytes(*word);
    }
    for idx in 16..80 {
        schedule[idx] =
            (schedule[idx - 3] ^ schedule[idx - 8] ^ schedule[idx - 14] ^ schedule[idx - 16])
                .rotate_left(1);
    }
    let [mut h0, mut h1, mut h2, mut h3, mut h4] = *state;
    for (idx, &word) in schedule.iter().enumerate() {
        let (mix, constant) = match idx {
            0..=19 => ((h1 & h2) | ((!h1) & h3), 0x5a82_7999_u32),
            20..=39 => (h1 ^ h2 ^ h3, 0x6ed9_eba1_u32),
            40..=59 => ((h1 & h2) | (h1 & h3) | (h2 & h3), 0x8f1b_bcdc_u32),
            _ => (h1 ^ h2 ^ h3, 0xca62_c1d6_u32),
        };
        let temp = h0
            .rotate_left(5)
            .wrapping_add(mix)
            .wrapping_add(h4)
            .wrapping_add(constant)
            .wrapping_add(word);
        h4 = h3;
        h3 = h2;
        h2 = h1.rotate_left(30);
        h1 = h0;
        h0 = temp;
    }
    state[0] = state[0].wrapping_add(h0);
    state[1] = state[1].wrapping_add(h1);
    state[2] = state[2].wrapping_add(h2);
    state[3] = state[3].wrapping_add(h3);
    state[4] = state[4].wrapping_add(h4);
}
