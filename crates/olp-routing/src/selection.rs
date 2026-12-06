use std::time::Duration;

use olp_connectors::AuthMode;
use sha2::{Digest, Sha256};
use uuid::Uuid;

use crate::signals::{Performance, RoutingDiscount, RoutingPrice};
use crate::types::{Provider, Route, Slot};

#[derive(Debug, Clone)]
pub struct Attempt {
    pub target_id: String,
    pub provider_id: String,
    pub provider_revision_id: String,
    pub provider_kind: String,
    pub upstream_model: String,
    pub timeout: Duration,
    pub priority: i32,
    pub score: f64,
    pub strategy: String,
    pub policy_digest: String,
    pub vendor_id: String,
    pub price: Option<RoutingPrice>,
    pub discount: Option<RoutingDiscount>,
    pub performance: Option<Performance>,
    pub slots: Vec<String>,
}

#[allow(
    clippy::cast_precision_loss,
    reason = "53-bit uniform mantissa and weight division match Go weighted rendezvous score formula"
)]
pub fn score(
    route_id: Uuid,
    target_id: Uuid,
    weight: i64,
    operation: &str,
    surface: &str,
    mode: &str,
    affinity: &[u8],
) -> f64 {
    let mut h = Sha256::new();
    h.update(b"olp-weighted-rendezvous\0");
    h.update(route_id.as_bytes());
    h.update(target_id.as_bytes());
    for input in [
        operation.as_bytes(),
        surface.as_bytes(),
        mode.as_bytes(),
        affinity,
    ] {
        let len = u64::try_from(input.len()).unwrap_or(u64::MAX);
        h.update(len.to_be_bytes());
        h.update(input);
    }
    let digest = h.finalize();
    let mut first_eight = [0_u8; 8];
    first_eight.copy_from_slice(&digest[..8]);
    let raw = u64::from_be_bytes(first_eight);
    let sample = (((raw >> 11) as f64) + 1.0) / (((1_u64 << 53) as f64) + 1.0);
    let effective = weight.max(1);
    (effective as f64) / -sample.ln()
}

#[allow(
    clippy::too_many_arguments,
    reason = "mirrors Go SelectSlots signature shared by previews and execution"
)]
pub fn select_slots(
    provider: &Provider,
    model: &str,
    route: &Route,
    key_id: &str,
    operation: &str,
    surface: &str,
    mode: &str,
    affinity: &[u8],
) -> Vec<Slot> {
    let Ok(route_id) = route.resolve_uuid() else {
        return Vec::new();
    };
    let secret_required = provider
        .identity
        .auth_mode
        .parse::<AuthMode>()
        .unwrap_or(AuthMode::ApiKey)
        .secret_required();

    if provider.slots.len() == 1 {
        let slot = &provider.slots[0];
        if !slot.allows(model, &route.slug, key_id)
            || (secret_required && slot.credential_id.is_none())
            || slot.resolve_uuid().is_err()
        {
            return Vec::new();
        }
        return vec![slot.clone()];
    }

    let mut rows: Vec<(Slot, Uuid, f64)> = Vec::with_capacity(provider.slots.len());
    for slot in &provider.slots {
        if !slot.allows(model, &route.slug, key_id)
            || (secret_required && slot.credential_id.is_none())
        {
            continue;
        }
        let Ok(id) = slot.resolve_uuid() else {
            continue;
        };
        rows.push((slot.clone(), id, 0.0));
    }
    if rows.len() <= 1 {
        return rows.into_iter().map(|(s, _, _)| s).collect();
    }
    for (slot, id, slot_score) in &mut rows {
        *slot_score = score(
            route_id,
            *id,
            slot.weight,
            operation,
            surface,
            mode,
            affinity,
        );
    }
    rows.sort_by(|a, b| {
        a.0.priority
            .cmp(&b.0.priority)
            .then_with(|| b.2.total_cmp(&a.2))
    });
    rows.into_iter().map(|(s, _, _)| s).collect()
}
