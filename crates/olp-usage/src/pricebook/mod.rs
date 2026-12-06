pub mod lines;
pub mod normalize;
mod quote;
pub mod select;
pub mod store;
mod store_discounts;

use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

use crate::rates::Price;

pub const PRICING_LOCK_ID: i64 = 0x4f4c_505f_5052;
pub const MAX_REVISION_PRICES: usize = 10_000;

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AttemptPricing {
    pub pricing_revision_id: Option<String>,
    pub currency: Option<String>,
    pub complete: bool,
    pub estimated_cost: Option<String>,
    pub components: Vec<String>,
    pub commitment_weight: Option<String>,
    pub commitment_amount: Option<String>,
    pub commitment_period: Option<String>,
    pub commitment_schedule_id: Option<String>,
    pub commitment_bucket: Option<DateTime<Utc>>,
    pub list_cost: Option<String>,
    pub contracted_cost: Option<String>,
    pub cost_lines: Option<Vec<u8>>,
    pub charge_lines: Option<Vec<u8>>,
    pub discount_id: Option<String>,
    pub charge: Option<String>,
    pub rate_card_revision_id: Option<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct QuoteInput {
    pub provider_id: String,
    pub model: String,
    pub operation: String,
    pub usage: Box<RawValue>,
    pub started_at: Option<DateTime<Utc>>,
    pub successful: Option<bool>,
    pub project_id: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Revision {
    pub id: String,
    pub revision: i32,
    pub effective_at: DateTime<Utc>,
    pub created_by: String,
    pub created_at: DateTime<Utc>,
    pub source_snapshot_id: Option<String>,
    pub source_name: Option<String>,
    pub prices: Vec<Price>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RateCardOwner {
    pub kind: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub organization_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub organization: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub project: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RateCard {
    pub id: String,
    pub owner: RateCardOwner,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub revisions: Vec<CardRevision>,
    pub created_at: DateTime<Utc>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CardRevision {
    pub id: String,
    pub rate_card_id: String,
    pub revision: i32,
    pub markup: String,
    pub effective_at: DateTime<Utc>,
    pub prices: Vec<Price>,
    pub created_at: DateTime<Utc>,
    pub created_by: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CardInForce {
    pub id: String,
    pub organization: Option<String>,
    pub project: Option<String>,
    pub revision_id: Option<String>,
    pub markup: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Discount {
    pub id: String,
    pub provider_kind: String,
    pub vendor_id: Option<String>,
    pub provider_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub provider_name: Option<String>,
    pub multiplier: String,
    pub effective_at: DateTime<Utc>,
    pub created_at: DateTime<Utc>,
    pub created_by: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct DiscountInput {
    pub provider_kind: String,
    pub vendor_id: Option<String>,
    pub provider_id: Option<String>,
    pub multiplier: Option<String>,
    pub effective_at: Option<DateTime<Utc>>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DiscountInForce {
    pub provider_kind: String,
    pub vendor_id: Option<String>,
    pub provider_id: Option<String>,
    pub multiplier: String,
}

pub use lines::{charge_lines_kept, cost_lines_kept, sum_price_lines};
pub use normalize::{
    Normalizer, dimension_key, is_removal, normalize_price, normalize_price_amount, validate_prices,
};
pub use select::{
    PinnedPricingCache, PricingInputs, attempt_routing, evaluate_decoded_pricing_inputs,
    evaluate_pricing_inputs, price_attempt, price_baseline, quote_usage, select_pricing_inputs_sql,
};
