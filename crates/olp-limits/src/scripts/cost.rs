use std::time::Duration;

use redis::Value;

use crate::owners::{Owner, OwnerKind, hyphenated_uuid, simple_uuid};
use crate::scripts::rate::{Usage, decode_usage, duration_millis_i64};
use crate::scripts::replies::{
    COST_RESPONSE_VERSION, DAY_MS, HEAD_FIELDS, Head, MAX_MONTH_MS, decode_flags, decode_head,
    switch_arg,
};
use crate::scripts::{Call, CallKind, Runner, ScriptCall, ScriptId};
use crate::types::{
    Basis, CostBudget, Dimension, ExceededError, Installed, LimitsError, MAX_COUNTER, RateState,
    Snapshot, valid_decimal,
};

const INSTALL_SNAPSHOT_BATCH_SIZE: usize = 256;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostCaps {
    pub owner: Owner,
    pub daily: String,
    pub weekly: String,
    pub monthly: String,
    pub increases: String,
}

impl CostCaps {
    pub fn from_budget(budget: &CostBudget) -> Self {
        Self {
            owner: budget.owner.clone(),
            daily: budget.daily.clone().unwrap_or_default(),
            weekly: budget.weekly.clone().unwrap_or_default(),
            monthly: budget.monthly.clone().unwrap_or_default(),
            increases: budget.increases.clone(),
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CostHold {
    pub owner: Owner,
    pub lease_id: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Durable {
    pub version: i64,
    pub open: String,
    pub blocked: bool,
}

#[derive(Debug, Default, Clone)]
pub struct SupplyQuery {
    pub lookups: Vec<String>,
    pub caps: Vec<CostCaps>,
}

#[derive(Debug)]
pub struct UsageAnswer {
    pub usage: Result<Usage, LimitsError>,
}

#[derive(Debug)]
pub struct SupplyAnswer {
    pub usage: Vec<UsageAnswer>,
    pub caps: Vec<Result<(), LimitsError>>,
}

struct CostKeys {
    day: String,
    month: String,
    pending: String,
    expiry: String,
    week: String,
    durable: String,
}

impl CostKeys {
    fn windows(self, include_durable: bool) -> Vec<String> {
        let mut keys = Vec::with_capacity(if include_durable { 6 } else { 5 });
        keys.push(self.day);
        keys.push(self.month);
        keys.push(self.pending);
        keys.push(self.expiry);
        keys.push(self.week);
        if include_durable {
            keys.push(self.durable);
        }
        keys
    }
}

impl Runner {
    fn cost_keys(&self, owner: &Owner) -> CostKeys {
        let prefix = self.key(&format!(
            "{{{}}}:{}",
            simple_uuid(&owner.id),
            owner.basis.normalized().as_str()
        ));
        CostKeys {
            day: format!("{prefix}:day"),
            month: format!("{prefix}:month"),
            pending: format!("{prefix}:pending"),
            expiry: format!("{prefix}:expiry"),
            week: format!("{prefix}:week"),
            durable: format!("{prefix}:durable"),
        }
    }

    fn cost_call(
        &self,
        caps: &CostCaps,
        amount: &str,
        lease_id: &str,
        ttl: Duration,
    ) -> ScriptCall {
        ScriptCall {
            script: ScriptId::ReserveCost,
            keys: self.cost_keys(&caps.owner).windows(true),
            args: vec![
                caps.daily.clone(),
                caps.monthly.clone(),
                amount.to_owned(),
                lease_id.to_owned(),
                duration_millis_i64(ttl).to_string(),
                caps.weekly.clone(),
                caps.increases.clone(),
            ],
        }
    }

    pub async fn reserve_cost(
        &self,
        caps: &CostCaps,
        amount: &str,
        lease_id: &str,
        ttl: Duration,
    ) -> Result<(), LimitsError> {
        let call = self.cost_call(caps, amount, lease_id, ttl);
        let value = self.run_script(&call).await?;
        decode_cost(&value, caps.owner.basis)
    }

    pub fn reserve_cost_call(
        &self,
        caps: &CostCaps,
        amount: &str,
        lease_id: &str,
        ttl: Duration,
    ) -> Call {
        Call {
            raw: self.cost_call(caps, amount, lease_id, ttl),
            kind: CallKind::Cost(caps.owner.basis),
        }
    }

    pub async fn verify_cost(&self, caps: &CostCaps) -> Result<(), LimitsError> {
        self.reserve_cost(caps, "verify", "", Duration::ZERO).await
    }

    pub async fn check_cost(&self, caps: &CostCaps) -> Result<(), LimitsError> {
        self.reserve_cost(caps, "check", "", Duration::ZERO).await
    }

    pub fn settle_cost_call(&self, hold: &CostHold, amount: &str, grace: Duration) -> Call {
        let keys = self.cost_keys(&hold.owner);
        Call {
            raw: ScriptCall {
                script: ScriptId::SettleCost,
                keys: vec![keys.pending, keys.expiry],
                args: vec![
                    hold.lease_id.clone(),
                    amount.to_owned(),
                    duration_millis_i64(grace).to_string(),
                ],
            },
            kind: CallKind::SettleCost,
        }
    }

    pub async fn settle_cost(
        &self,
        hold: &CostHold,
        amount: &str,
        grace: Duration,
    ) -> Result<(), LimitsError> {
        let call = self.settle_cost_call(hold, amount, grace);
        let value = self.run_script(&call.raw).await?;
        decode_settle_cost(&value)
    }

    fn snapshot_call(&self, snapshot: &Snapshot, durable: Option<&Durable>) -> ScriptCall {
        let owner = Owner::new(&snapshot.owner_id, OwnerKind::Key, snapshot.basis);
        ScriptCall {
            script: ScriptId::ReconcileCost,
            keys: self.cost_keys(&owner).windows(durable.is_some()),
            args: snapshot_args(snapshot, durable),
        }
    }

    pub async fn install_snapshot(
        &self,
        snapshot: &Snapshot,
        durable: Option<&Durable>,
    ) -> Result<Installed, LimitsError> {
        snapshot.validate()?;
        if let Some(d) = durable
            && (!(0..=MAX_COUNTER).contains(&d.version) || !valid_decimal(&d.open))
        {
            return Err(LimitsError::invalid(
                "a durable projection needs a version and an open amount",
            ));
        }
        let value = self
            .run_script(&self.snapshot_call(snapshot, durable))
            .await?;
        decode_installed(&value)
    }

    pub async fn install_snapshots(
        &self,
        snapshots: &[Snapshot],
    ) -> Vec<Result<Installed, LimitsError>> {
        if snapshots.is_empty() {
            return Vec::new();
        }
        if snapshots.len() == 1 {
            return vec![self.install_snapshot(&snapshots[0], None).await];
        }
        let mut results: Vec<Option<Result<Installed, LimitsError>>> =
            (0..snapshots.len()).map(|_| None).collect();
        let mut valid_indices = Vec::with_capacity(snapshots.len());
        let mut valid_calls = Vec::with_capacity(snapshots.len());
        for (idx, snapshot) in snapshots.iter().enumerate() {
            if let Err(err) = snapshot.validate() {
                results[idx] = Some(Err(err));
            } else {
                valid_indices.push(idx);
                valid_calls.push(self.snapshot_call(snapshot, None));
            }
        }
        for chunk_start in (0..valid_calls.len()).step_by(INSTALL_SNAPSHOT_BATCH_SIZE) {
            let chunk_end = (chunk_start + INSTALL_SNAPSHOT_BATCH_SIZE).min(valid_calls.len());
            let replies = self.run_all(&valid_calls[chunk_start..chunk_end]).await;
            for (offset, reply) in replies.into_iter().enumerate() {
                let idx = valid_indices[chunk_start + offset];
                results[idx] = Some(reply.and_then(|val| decode_installed(&val)));
            }
        }
        results
            .into_iter()
            .map(|entry| entry.unwrap_or(Err(LimitsError::UnexpectedResponse)))
            .collect()
    }

    pub async fn supply(&self, query: &SupplyQuery) -> SupplyAnswer {
        let mut calls = Vec::with_capacity(query.lookups.len() + query.caps.len());
        for lookup in &query.lookups {
            calls.push(self.usage_call(lookup));
        }
        for caps in &query.caps {
            calls.push(self.cost_call(caps, "check", "", Duration::ZERO));
        }
        let mut replies = self.run_all(&calls).await.into_iter();
        let usage = query
            .lookups
            .iter()
            .map(|_| {
                let res = replies
                    .next()
                    .unwrap_or(Err(LimitsError::UnexpectedResponse))
                    .and_then(|val| decode_usage(&val));
                UsageAnswer { usage: res }
            })
            .collect();
        let caps = query
            .caps
            .iter()
            .map(|cap| {
                replies
                    .next()
                    .unwrap_or(Err(LimitsError::UnexpectedResponse))
                    .and_then(|val| decode_cost(&val, cap.owner.basis))
            })
            .collect();
        SupplyAnswer { usage, caps }
    }
}

pub(crate) fn decode_cost(value: &Value, basis: Basis) -> Result<(), LimitsError> {
    let Value::Array(items) = value else {
        return Err(LimitsError::UnexpectedResponse);
    };
    let head = decode_head(items, COST_RESPONSE_VERSION).ok_or(LimitsError::UnexpectedResponse)?;
    if items.len() != HEAD_FIELDS {
        return Err(LimitsError::UnexpectedResponse);
    }
    let failed = head.status == -1 && head.retry == 0;
    if head.status == 1 && head.detail == "ok" && head.retry == 0 {
        return Ok(());
    }
    if head.status == 0 && head.retry >= 1 {
        return Err(cost_exceeded(&head, basis));
    }
    if failed && head.detail == "uninitialized_durable_cost_state" {
        return Err(LimitsError::DurableMissing);
    }
    if failed
        && matches!(
            head.detail,
            "unsettled_durable_cost_state"
                | "uninitialized_daily_cost_state"
                | "uninitialized_monthly_cost_state"
                | "uninitialized_weekly_cost_state"
        )
    {
        return Err(LimitsError::UninitializedCost);
    }
    if failed && is_malformed_cost(head.detail) {
        return Err(LimitsError::MalformedState);
    }
    Err(LimitsError::UnexpectedResponse)
}

fn is_malformed_cost(detail: &str) -> bool {
    matches!(
        detail,
        "malformed_durable_cost_state"
            | "malformed_daily_cost_state"
            | "malformed_monthly_cost_state"
            | "malformed_weekly_cost_state"
    )
}

fn cost_exceeded(head: &Head<'_>, basis: Basis) -> LimitsError {
    let windows = [
        (Dimension::DailyCost, 3 * DAY_MS),
        (Dimension::WeeklyCost, 9 * DAY_MS),
        (Dimension::MonthlyCost, MAX_MONTH_MS),
    ];
    for (dimension, longest) in windows {
        let name = dimension.as_str();
        let estimate_name = format!("{name}_estimate");
        if (head.detail == name || head.detail == estimate_name) && head.retry <= longest {
            let Ok(retry_ms) = u64::try_from(head.retry) else {
                return LimitsError::UnexpectedResponse;
            };
            return LimitsError::exceeded(ExceededError {
                dimension,
                basis,
                retry_after: Duration::from_millis(retry_ms),
                estimate: head.detail != name,
                rate: RateState::default(),
            });
        }
    }
    LimitsError::UnexpectedResponse
}

pub(crate) fn decode_settle_cost(value: &Value) -> Result<(), LimitsError> {
    let flags = decode_flags(value).ok_or(LimitsError::UnexpectedResponse)?;
    if flags.second != 0
        || flags.status != 1
        || flags.detail != "ok"
        || (flags.first != 0 && flags.first != 1)
    {
        return Err(LimitsError::UnexpectedResponse);
    }
    Ok(())
}

fn decode_installed(value: &Value) -> Result<Installed, LimitsError> {
    let flags = decode_flags(value).ok_or(LimitsError::UnexpectedResponse)?;
    if flags.status == 1
        && flags.detail == "ok"
        && (flags.first == 0 || flags.first == 1)
        && (flags.second == 0 || flags.second == 1)
    {
        return Ok(Installed {
            daily: flags.first == 1,
            monthly: flags.second == 1,
        });
    }
    if flags.status == -1
        && flags.first == 0
        && flags.second == 0
        && is_malformed_cost(flags.detail)
    {
        return Err(LimitsError::MalformedState);
    }
    Err(LimitsError::UnexpectedResponse)
}

fn snapshot_args(snapshot: &Snapshot, durable: Option<&Durable>) -> Vec<String> {
    let request_id = if snapshot.request_id.is_empty() {
        String::new()
    } else {
        hyphenated_uuid(&snapshot.request_id)
    };
    let w = &snapshot.windows;
    let mut args = vec![
        w.daily_id.to_string(),
        snapshot.daily_accrued.clone(),
        w.monthly_id.to_string(),
        snapshot.monthly_accrued.clone(),
        snapshot.unpriced_attempts.to_string(),
        request_id,
        w.weekly_id.to_string(),
        snapshot.weekly_accrued.clone(),
        w.daily_start.timestamp_millis().to_string(),
        w.daily_end.timestamp_millis().to_string(),
        w.monthly_start.timestamp_millis().to_string(),
        w.monthly_end.timestamp_millis().to_string(),
        w.weekly_start.timestamp_millis().to_string(),
        w.weekly_end.timestamp_millis().to_string(),
    ];
    if let Some(d) = durable {
        args.push(d.version.to_string());
        args.push(d.open.clone());
        args.push(switch_arg(d.blocked).to_owned());
    }
    args
}
