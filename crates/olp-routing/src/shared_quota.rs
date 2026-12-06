use std::collections::{BTreeMap, HashSet};

use serde::{Deserialize, Serialize};
use uuid::Uuid;

use crate::error::RoutingError;
use crate::types::Provider;

const MAX_SHARED_TOKENS_PER_MINUTE: i64 = (1_i64 << 53) - 1;

const SHARED_QUOTA_NAMESPACE: [u8; 16] = [
    0x8f, 0x59, 0xd3, 0xc2, 0x9c, 0x41, 0x5d, 0x6e, 0x9a, 0x2b, 0x3f, 0x0e, 0x5a, 0x7c, 0x1d, 0x84,
];

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SharedTokenQuota {
    pub model: String,
    pub group: String,
    pub tokens_per_minute: i64,
}

pub fn valid_shared_quota_group(group: &str) -> bool {
    if group.is_empty() || group.len() > 64 {
        return false;
    }
    let bytes = group.as_bytes();
    if bytes.first() == Some(&b'-') || bytes.last() == Some(&b'-') {
        return false;
    }
    bytes
        .iter()
        .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || *b == b'-')
}

impl SharedTokenQuota {
    pub fn validate(&self, field: &str) -> Result<(), RoutingError> {
        if self.model.is_empty() {
            return Err(RoutingError::validation(
                format!("{field}.model"),
                "Name the deployment model the shared quota covers.",
            ));
        }
        if !valid_shared_quota_group(&self.group) {
            return Err(RoutingError::validation(
                format!("{field}.group"),
                "Use 1 to 64 lowercase letters, digits or hyphens, starting and ending with a letter or digit.",
            ));
        }
        if self.tokens_per_minute < 1 || self.tokens_per_minute > MAX_SHARED_TOKENS_PER_MINUTE {
            return Err(RoutingError::validation(
                format!("{field}.tokens_per_minute"),
                "Use a positive tokens per minute limit.",
            ));
        }
        Ok(())
    }
}

pub fn shared_token_quota_group_id(project_id: &str, group: &str) -> String {
    let mut input = Vec::with_capacity(16 + project_id.len() + 1 + group.len());
    input.extend_from_slice(&SHARED_QUOTA_NAMESPACE);
    input.extend_from_slice(project_id.as_bytes());
    input.push(0);
    input.extend_from_slice(group.as_bytes());
    let hash = sha1_bytes(&input);
    let mut bytes = [0_u8; 16];
    bytes.copy_from_slice(&hash[..16]);
    bytes[6] = (bytes[6] & 0x0f) | 0x50;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    Uuid::from_bytes(bytes).to_string()
}

fn sha1_bytes(data: &[u8]) -> [u8; 20] {
    let mut state: [u32; 5] = [
        0x6745_2301,
        0xefcd_ab89,
        0x98ba_dcfe,
        0x1032_5476,
        0xc3d2_e1f0,
    ];
    let bit_len = (data.len() as u64).wrapping_mul(8);
    let mut padded = data.to_vec();
    padded.push(0x80);
    while (padded.len() % 64) != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());
    for chunk in padded.as_chunks::<64>().0 {
        let mut schedule = [0_u32; 80];
        for (idx, word) in chunk.as_chunks::<4>().0.iter().enumerate() {
            schedule[idx] = u32::from_be_bytes(*word);
        }
        for idx in 16..80 {
            schedule[idx] =
                (schedule[idx - 3] ^ schedule[idx - 8] ^ schedule[idx - 14] ^ schedule[idx - 16])
                    .rotate_left(1);
        }
        let [mut v0, mut v1, mut v2, mut v3, mut v4] = state;
        for (idx, &word) in schedule.iter().enumerate() {
            let (mix, round_k) = match idx {
                0..=19 => ((v1 & v2) | ((!v1) & v3), 0x5a82_7999_u32),
                20..=39 => (v1 ^ v2 ^ v3, 0x6ed9_eba1_u32),
                40..=59 => ((v1 & v2) | (v1 & v3) | (v2 & v3), 0x8f1b_bcdc_u32),
                _ => (v1 ^ v2 ^ v3, 0xca62_c1d6_u32),
            };
            let temp = v0
                .rotate_left(5)
                .wrapping_add(mix)
                .wrapping_add(v4)
                .wrapping_add(round_k)
                .wrapping_add(word);
            v4 = v3;
            v3 = v2;
            v2 = v1.rotate_left(30);
            v1 = v0;
            v0 = temp;
        }
        state[0] = state[0].wrapping_add(v0);
        state[1] = state[1].wrapping_add(v1);
        state[2] = state[2].wrapping_add(v2);
        state[3] = state[3].wrapping_add(v3);
        state[4] = state[4].wrapping_add(v4);
    }
    let mut out = [0_u8; 20];
    for (idx, word) in state.iter().enumerate() {
        out[idx * 4..idx * 4 + 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

pub(crate) fn validate_shared_token_quotas(
    providers: &BTreeMap<String, Provider>,
) -> Result<(), RoutingError> {
    let mut ceilings: BTreeMap<String, i64> = BTreeMap::new();
    for (id, provider) in providers {
        if provider.shared_token_quotas.is_empty() {
            continue;
        }
        let Some(project_id) = provider.project_id.as_deref().filter(|s| !s.is_empty()) else {
            return Err(shared_quota_error(
                id,
                "assigns a shared token quota without a project",
            ));
        };
        let mut seen = HashSet::new();
        for quota in &provider.shared_token_quotas {
            quota.validate("configuration.options.shared_token_quotas")?;
            if !seen.insert(quota.model.as_str()) {
                return Err(shared_quota_error(
                    id,
                    &format!(
                        "assigns model {} to more than one shared token quota",
                        quota.model
                    ),
                ));
            }
            let group_id = shared_token_quota_group_id(project_id, &quota.group);
            if let Some(&ceiling) = ceilings.get(&group_id)
                && ceiling != quota.tokens_per_minute
            {
                return Err(shared_quota_error(
                    id,
                    &format!(
                        "declares a different tokens per minute ceiling for shared token quota group {}",
                        quota.group
                    ),
                ));
            }
            ceilings.insert(group_id, quota.tokens_per_minute);
        }
    }
    Ok(())
}

fn shared_quota_error(provider_id: &str, problem: &str) -> RoutingError {
    RoutingError::validation(
        "configuration.options.shared_token_quotas",
        format!("Connection {provider_id} {problem}."),
    )
}
