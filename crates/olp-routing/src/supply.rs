use std::cmp::Ordering;
use std::collections::HashMap;

use olp_domain::pricing;
use olp_domain::priority::Priority;
use serde::{Deserialize, Serialize};

use crate::error::RoutingError;
use crate::types::{Provider, Route, Slot};

pub const PRIORITY_NORMAL: &str = "normal";
pub const PRIORITY_LOW: &str = "low";

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CostLimits {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub daily_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub monthly_cost_limit: Option<String>,
}

impl CostLimits {
    pub fn validate(&self, field: &str) -> Result<(), RoutingError> {
        for limit in [&self.daily_cost_limit, &self.monthly_cost_limit]
            .into_iter()
            .flatten()
        {
            if !pricing::valid_amount(limit)
                || limit.trim_matches(|c| c == '0' || c == '.').is_empty()
            {
                return Err(RoutingError::validation(
                    field,
                    "Cost limits are positive decimals with at most 12 fractional digits",
                ));
            }
        }
        if self.daily_cost_limit.is_none() && self.monthly_cost_limit.is_none() {
            return Err(RoutingError::validation(
                field,
                "A budget sets a daily or monthly cost limit",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Shares {
    pub critical: i64,
    pub high: i64,
    pub normal: i64,
    pub low: i64,
}

impl Shares {
    pub fn of(&self, class: &str) -> i64 {
        match Priority::from_name(class) {
            Some(Priority::Critical) => self.critical,
            Some(Priority::High) => self.high,
            Some(Priority::Low) => self.low,
            Some(Priority::Normal) | None => self.normal,
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Supply {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub daily_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub monthly_cost_limit: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub priority_shares: Option<Shares>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub saturation_percent: Option<i64>,
}

impl Supply {
    pub fn costs(&self) -> Option<CostLimits> {
        if self.daily_cost_limit.is_none() && self.monthly_cost_limit.is_none() {
            return None;
        }
        Some(CostLimits {
            daily_cost_limit: self.daily_cost_limit.clone(),
            monthly_cost_limit: self.monthly_cost_limit.clone(),
        })
    }

    pub const fn shared(&self) -> bool {
        self.priority_shares.is_some()
    }

    pub fn validate(&self, field: &str) -> Result<(), RoutingError> {
        if let Some(costs) = self.costs() {
            costs.validate(field)?;
        }
        if self.priority_shares.is_some() != self.saturation_percent.is_some() {
            return Err(RoutingError::validation(
                format!("{field}.priority_shares"),
                "Declare priority_shares and saturation_percent together.",
            ));
        }
        let Some(shares) = &self.priority_shares else {
            return Ok(());
        };
        let mut total = 0_i64;
        for share in [shares.critical, shares.high, shares.normal, shares.low] {
            if !(0..=100).contains(&share) {
                return Err(RoutingError::validation(
                    format!("{field}.priority_shares"),
                    "Use shares from 0 to 100 percent.",
                ));
            }
            total += share;
        }
        if total != 100 {
            return Err(RoutingError::validation(
                format!("{field}.priority_shares"),
                "Use shares that sum to 100 percent.",
            ));
        }
        let sat = self.saturation_percent.unwrap_or(0);
        if !(1..=100).contains(&sat) {
            return Err(RoutingError::validation(
                format!("{field}.saturation_percent"),
                "Use a saturation threshold from 1 to 100 percent.",
            ));
        }
        Ok(())
    }
}

#[derive(Debug, Clone)]
pub struct SupplySlot {
    pub provider: Provider,
    pub slot: Slot,
    pub model: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SpendCap {
    pub owner_id: String,
    pub limits: CostLimits,
}

#[derive(Debug, Clone, Default)]
pub struct SupplyQuery {
    pub slots: Vec<SupplySlot>,
    pub caps: Vec<SpendCap>,
}

impl SupplyQuery {
    pub fn is_empty(&self) -> bool {
        self.slots.is_empty() && self.caps.is_empty()
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct SlotModel {
    pub slot: String,
    pub model: String,
}

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub enum Spend {
    #[default]
    Unknown,
    Available,
    Exhausted,
}

#[derive(Debug, Clone, Default)]
pub struct SupplyState {
    pub headroom: HashMap<SlotModel, f64>,
    pub spend: HashMap<String, Spend>,
}

impl SupplyState {
    pub fn headroom_for(&self, slot_id: &str, model: &str) -> Option<f64> {
        self.headroom
            .get(&SlotModel {
                slot: slot_id.to_owned(),
                model: model.to_owned(),
            })
            .copied()
    }

    pub fn spend_reason(&self, owner_id: &str, kind: &str) -> Option<String> {
        match self.spend.get(owner_id).copied().unwrap_or(Spend::Unknown) {
            Spend::Available => None,
            Spend::Exhausted => Some(format!("{kind}_budget_exhausted")),
            Spend::Unknown => Some(format!("{kind}_budget_unavailable")),
        }
    }
}

pub trait SupplyReader: Send + Sync {
    fn read_supply(&self, query: &SupplyQuery) -> Option<SupplyState>;
}

pub fn budget_reason(reason: &str) -> bool {
    matches!(
        reason,
        "connection_budget_exhausted"
            | "slot_budget_exhausted"
            | "route_budget_exhausted"
            | "connection_budget_unavailable"
            | "slot_budget_unavailable"
            | "route_budget_unavailable"
    )
}

pub(crate) fn compare_known(a: Option<f64>, b: Option<f64>) -> Ordering {
    match (a, b) {
        (Some(_), None) => Ordering::Less,
        (None, Some(_)) => Ordering::Greater,
        (None, None) => Ordering::Equal,
        (Some(av), Some(bv)) => bv.total_cmp(&av),
    }
}

pub fn order_slots(slots: &mut [Slot], model: &str, state: Option<&SupplyState>) {
    slots.sort_by(|a, b| {
        a.priority.cmp(&b.priority).then_with(|| {
            let ah = state.and_then(|s| s.headroom_for(&a.id, model));
            let bh = state.and_then(|s| s.headroom_for(&b.id, model));
            compare_known(ah, bh)
        })
    });
}

pub fn arrange_slots(slots: &[Slot], order: &[String]) -> Vec<Slot> {
    let mut arranged = Vec::with_capacity(order.len());
    for id in order {
        if let Some(slot) = slots.iter().find(|s| s.id == *id) {
            arranged.push(slot.clone());
        }
    }
    arranged
}

pub fn unbounded_work_budgeted(
    provider: Option<&Provider>,
    slot: Option<&Slot>,
    route: Option<&Route>,
    cost_exempt: bool,
) -> bool {
    if provider.is_some_and(|p| {
        p.limits
            .as_ref()
            .is_some_and(crate::types::Limits::token_limited)
    }) || slot.is_some_and(Slot::token_limited)
    {
        return true;
    }
    !cost_exempt
        && (route.is_some_and(|r| {
            r.behavior
                .budget
                .as_ref()
                .is_some_and(|b| b.daily_cost_limit.is_some() || b.monthly_cost_limit.is_some())
        }) || provider
            .and_then(|p| p.limits.as_ref())
            .is_some_and(|l| l.supply.costs().is_some())
            || slot.is_some_and(|s| s.limits.supply.costs().is_some()))
}
