use std::collections::HashMap;
use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_limits::SupplyBudget;
use olp_platform::secrets::store::Reference as SecretReference;
use olp_routing::{
    CostLimits, Performance, RoutingDiscount, RoutingPrice, SignalInputs, Snapshot, View,
};
use olp_usage::signals::Inputs as UsageInputs;

use crate::error::RuntimeError;

#[derive(Debug, Clone)]
pub struct RuntimeSnapshot {
    pub id: String,
    pub sequence: i64,
    pub digest: String,
    pub installed_at: DateTime<Utc>,
    pub routing: View,
    pub pricebook: Arc<UsageInputs>,
    pub routing_signals: Arc<SignalInputs>,
    pub supply_budgets: Vec<SupplyBudget>,
    pub(crate) credentials: HashMap<String, Vec<u8>>,
    pub(crate) references: HashMap<String, SecretReference>,
}

pub type Release = RuntimeSnapshot;

impl RuntimeSnapshot {
    pub fn empty() -> Self {
        let view = Snapshot::default().read_only();
        Self {
            id: String::new(),
            sequence: 0,
            digest: String::new(),
            installed_at: Utc::now(),
            routing: view,
            pricebook: Arc::new(UsageInputs::default()),
            routing_signals: Arc::new(SignalInputs::default()),
            supply_budgets: Vec::new(),
            credentials: HashMap::new(),
            references: HashMap::new(),
        }
    }

    pub fn new(
        id: impl Into<String>,
        sequence: i64,
        snapshot: &Snapshot,
        credentials: HashMap<String, Vec<u8>>,
    ) -> Result<Self, RuntimeError> {
        let view = snapshot.compiled_view()?;
        let digest = view.digest()?;
        let budgets = supply_budgets(view.snapshot());
        Ok(Self {
            id: id.into(),
            sequence,
            digest,
            installed_at: Utc::now(),
            routing: view,
            pricebook: Arc::new(UsageInputs::default()),
            routing_signals: Arc::new(SignalInputs::default()),
            supply_budgets: budgets,
            credentials,
            references: HashMap::new(),
        })
    }

    pub fn with_pricebook(&self, pricebook: Arc<UsageInputs>) -> Self {
        let routing_signals = Arc::new(convert_usage_signals(&pricebook));
        Self {
            pricebook,
            routing_signals,
            ..self.clone()
        }
    }

    pub fn snapshot(&self) -> View {
        self.routing.clone()
    }

    pub fn routing(&self) -> &View {
        &self.routing
    }

    pub fn pricebook(&self) -> &Arc<UsageInputs> {
        &self.pricebook
    }

    pub fn routing_signals(&self) -> &Arc<SignalInputs> {
        &self.routing_signals
    }

    pub fn supply_budgets(&self) -> &[SupplyBudget] {
        &self.supply_budgets
    }

    pub fn credential(&self, id: &str) -> Option<&[u8]> {
        self.credentials.get(id).map(Vec::as_slice)
    }

    pub fn reference(&self, id: &str) -> Option<&SecretReference> {
        self.references.get(id)
    }
}

pub fn supply_budgets(snapshot: &Snapshot) -> Vec<SupplyBudget> {
    let mut budgets = Vec::new();
    let mut add = |owner_id: &str, kind: &str, costs: Option<CostLimits>| {
        if let Some(c) = costs {
            budgets.push(SupplyBudget {
                owner_id: owner_id.to_owned(),
                kind: kind.to_owned(),
                daily: c.daily_cost_limit,
                monthly: c.monthly_cost_limit,
            });
        }
    };
    for provider in snapshot.providers.values() {
        if let Some(limits) = &provider.limits {
            add(&provider.id, "connection", limits.supply.costs());
        }
        for slot in &provider.slots {
            add(&slot.id, "slot", slot.limits.supply.costs());
        }
    }
    for route in snapshot.routes.values() {
        add(&route.id, "route", route.behavior.budget.clone());
    }
    budgets
}

pub fn convert_usage_signals(inputs: &UsageInputs) -> SignalInputs {
    let prices = inputs
        .prices
        .iter()
        .map(|rp| RoutingPrice {
            provider_id: rp.price.provider_id.clone(),
            provider_kind: rp.price.provider_kind.clone(),
            vendor_id: rp.price.vendor_id.clone(),
            model: rp.price.model.clone(),
            operation: rp.price.operation.clone(),
            input_per_million: rp.price.input_per_million.clone(),
            output_per_million: rp.price.output_per_million.clone(),
            unit_price: rp.price.unit_price.clone(),
            currency: rp.price.currency.clone(),
            revision_id: rp.revision_id.clone(),
            revision: rp.revision,
            effective_at: Some(rp.effective_at),
            scope_priority: rp.scope_priority,
        })
        .collect();
    let discounts = inputs
        .discounts
        .iter()
        .map(|rd| RoutingDiscount {
            id: rd.id.clone(),
            provider_id: rd.provider_id.clone(),
            provider_kind: rd.provider_kind.clone(),
            vendor_id: rd.vendor_id.clone(),
            multiplier: rd.multiplier.clone(),
            effective_at: Some(rd.effective_at),
            ends_at: None,
            scope_priority: if rd.provider_id.is_some() {
                3
            } else if rd.vendor_id.is_some() {
                2
            } else {
                1
            },
        })
        .collect();
    let performance = inputs
        .performance
        .iter()
        .map(|(k, p)| {
            (
                k.clone(),
                Performance {
                    sample_count: p.sample_count,
                    latency_ms: p.latency_ms,
                    throughput: p.throughput,
                    observed_at: p.observed_at,
                },
            )
        })
        .collect();
    SignalInputs {
        prices,
        performance,
        discounts,
        refreshed_at: Some(inputs.refreshed_at),
    }
}
