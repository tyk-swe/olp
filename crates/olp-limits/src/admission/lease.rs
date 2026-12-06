use std::sync::Arc;
use std::time::{Duration, Instant};

use crate::admission::batch::{TaggedCall, cleanup_batch, settle_batch};
use crate::admission::{COST_GRACE, Limiter, ceil_millis, empty_rate_state};
use crate::scripts::{CostHold, RateHold};
use crate::types::{CostBudget, Estimate, LimitsError, MAX_COUNTER, RateState, max_decimal_amount};

pub(crate) const CLEANUP_ATTEMPTS: usize = 3;
pub(crate) const CLEANUP_TIMEOUT: Duration = Duration::from_millis(250);
pub(crate) const CLEANUP_BACKOFF: Duration = Duration::from_millis(25);
pub(crate) const SETTLE_TIMEOUT: Duration = Duration::from_millis(100);

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct TokenUsage {
    pub input: i64,
    pub output: i64,
    pub total: i64,
    pub credit: bool,
}

#[derive(Debug, Clone)]
pub(crate) struct RateAnswer {
    pub state: RateState,
    pub at: Instant,
}

#[derive(Debug, Clone)]
#[allow(clippy::struct_excessive_bools)] // independent dimension flags for active rate lease accounting
pub(crate) struct RateHoldState {
    pub hold: RateHold,
    pub tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub counts_tokens: bool,
    pub counts_input: bool,
    pub counts_output: bool,
    pub counts_request: bool,
    pub holds_concurrency: bool,
    pub credit_combined: bool,
    pub reported: Option<RateAnswer>,
}

impl RateHoldState {
    const fn counts_any_tokens(&self) -> bool {
        self.counts_tokens || self.counts_input || self.counts_output
    }

    const fn refund_amounts(&self) -> (i64, i64, i64) {
        let tokens = if self.counts_tokens { self.tokens } else { 0 };
        let input = if self.counts_input {
            self.input_tokens
        } else {
            0
        };
        let output = if self.counts_output {
            self.output_tokens
        } else {
            0
        };
        (tokens, input, output)
    }

    fn adjustments(&self, usage: TokenUsage) -> (i64, i64, i64) {
        (
            token_adjustment(
                self.counts_tokens,
                usage.credit && self.credit_combined,
                usage.total,
                self.tokens,
            ),
            token_adjustment(
                self.counts_input,
                usage.credit,
                usage.input,
                self.input_tokens,
            ),
            token_adjustment(
                self.counts_output,
                usage.credit,
                usage.output,
                self.output_tokens,
            ),
        )
    }
}

#[derive(Debug, Clone)]
pub(crate) struct CostReservation {
    pub hold: CostHold,
    pub estimated_amount: String,
}

#[derive(Debug, Clone)]
pub(crate) struct CostHoldState {
    pub budget: CostBudget,
    pub reservation: Option<CostReservation>,
    pub actual: String,
}

pub struct Lease {
    limiter: Arc<Limiter>,
    rate: Option<RateHoldState>,
    cost: Option<CostHoldState>,
    joined: Vec<Lease>,
}

impl Lease {
    pub(crate) fn from_parts(
        limiter: Arc<Limiter>,
        rate: Option<RateHoldState>,
        cost: Option<CostHoldState>,
    ) -> Self {
        Self {
            limiter,
            rate,
            cost,
            joined: Vec::new(),
        }
    }

    pub(crate) fn with_rate(mut self, rate: RateHoldState) -> Self {
        self.rate = Some(rate);
        self
    }

    pub fn join(&mut self, other: Self) {
        self.joined.push(other);
    }

    pub fn cost_owner_ids(&self) -> Vec<String> {
        let mut ids = Vec::new();
        self.collect_cost_owner_ids(&mut ids);
        ids
    }

    fn collect_cost_owner_ids(&self, out: &mut Vec<String>) {
        if let Some(cost) = &self.cost {
            out.push(cost.budget.owner.id.clone());
        }
        for child in &self.joined {
            child.collect_cost_owner_ids(out);
        }
    }

    pub async fn grow_cost(
        &mut self,
        cost: &str,
        charge: &str,
        request_id: &str,
        ttl: Duration,
    ) -> Result<(), LimitsError> {
        for child in &mut self.joined {
            Box::pin(child.grow_cost(cost, charge, request_id, ttl)).await?;
        }
        let Some(cost_state) = &mut self.cost else {
            return Ok(());
        };
        let mut grown = cost_state.budget.clone();
        grown.estimate = Some(Estimate {
            amount: grown.owner.basis.pick(cost, charge).to_owned(),
            request_id: request_id.to_owned(),
        });
        grown.validate()?;
        let retain = cost_state.reservation.is_some();
        let reservation = self.limiter.reserve_cost(&grown, ttl, retain).await?;
        cost_state.reservation = reservation;
        Ok(())
    }

    pub fn rate_state(&self) -> RateState {
        self.rate
            .as_ref()
            .and_then(|r| r.reported.as_ref())
            .map_or_else(empty_rate_state, |ans| ans.state.clone())
    }

    pub fn rate_reset(&self) -> Duration {
        let Some(reported) = self.rate.as_ref().and_then(|r| r.reported.as_ref()) else {
            return Duration::ZERO;
        };
        if !reported.state.is_limited() {
            return Duration::ZERO;
        }
        let Some(left) = reported
            .state
            .reset_after
            .checked_sub(reported.at.elapsed())
        else {
            return Duration::ZERO;
        };
        ceil_millis(left)
    }

    pub fn has_cost_reservation(&self) -> bool {
        self.cost.as_ref().is_some_and(|c| c.reservation.is_some())
            || self.joined.iter().any(Self::has_cost_reservation)
    }

    pub fn set_actual_cost(&mut self, cost: &str, charge: &str) {
        if let Some(cost_state) = &mut self.cost {
            cost_state
                .budget
                .owner
                .basis
                .pick(cost, charge)
                .clone_into(&mut cost_state.actual);
        }
        for child in &mut self.joined {
            child.set_actual_cost(cost, charge);
        }
    }

    pub fn set_conservative_cost(
        &mut self,
        actual_cost: &str,
        actual_charge: &str,
        ambiguous_or_committed: bool,
    ) {
        if let Some(cost_state) = &mut self.cost {
            let picked = cost_state
                .budget
                .owner
                .basis
                .pick(actual_cost, actual_charge);
            let final_amount = if ambiguous_or_committed {
                match &cost_state.reservation {
                    Some(res) => max_decimal_amount(&res.estimated_amount, picked),
                    None => picked,
                }
            } else {
                picked
            };
            cost_state.actual = final_amount.to_owned();
        }
        for child in &mut self.joined {
            child.set_conservative_cost(actual_cost, actual_charge, ambiguous_or_committed);
        }
    }

    fn held(&self) -> Option<&CostReservation> {
        self.cost.as_ref().and_then(|c| c.reservation.as_ref())
    }

    pub(crate) async fn abandon_cost(&self, outage: bool) {
        let Some(held) = self.held() else {
            return;
        };
        if outage {
            self.limiter.release_once(&held.hold).await;
        } else {
            let _ = self.limiter.release(&held.hold).await;
        }
    }

    pub async fn reconcile(&self, actual_tokens: i64) -> Result<(), LimitsError> {
        self.reconcile_usage(TokenUsage {
            total: actual_tokens,
            ..TokenUsage::default()
        })
        .await
    }

    pub async fn reconcile_usage(&self, usage: TokenUsage) -> Result<(), LimitsError> {
        let mut all = Vec::new();
        self.flatten(&mut all);
        if all.is_empty() {
            return Ok(());
        }
        let mut ops = Vec::new();
        for lease in all {
            let Some(rate) = &lease.rate else {
                continue;
            };
            if !rate.counts_any_tokens() {
                continue;
            }
            validate_token_usage(usage)?;
            let (combined, input, output) = rate.adjustments(usage);
            if combined == 0 && input == 0 && output == 0 {
                continue;
            }
            ops.push(TaggedCall {
                limiter: Arc::clone(&lease.limiter),
                call: lease
                    .limiter
                    .scripts
                    .adjust_tokens_call(&rate.hold, combined, input, output),
                once: false,
            });
        }
        cleanup_batch(ops).await
    }

    pub async fn refund(&self) -> Result<(), LimitsError> {
        refund_all(std::slice::from_ref(self)).await
    }

    pub async fn settle(&self, actual_tokens: Option<i64>) -> Result<(), LimitsError> {
        let usage = actual_tokens.map(|total| TokenUsage {
            total,
            ..TokenUsage::default()
        });
        self.settle_usage(usage).await
    }

    pub async fn settle_usage(&self, usage: Option<TokenUsage>) -> Result<(), LimitsError> {
        settle_usage_all(usage, std::slice::from_ref(self)).await
    }

    fn flatten<'a>(&'a self, out: &mut Vec<&'a Self>) {
        out.push(self);
        for child in &self.joined {
            child.flatten(out);
        }
    }
}

pub async fn refund_all(leases: &[Lease]) -> Result<(), LimitsError> {
    let mut all = Vec::new();
    for lease in leases {
        lease.flatten(&mut all);
    }
    if all.is_empty() {
        return Ok(());
    }
    let mut ops = Vec::with_capacity(all.len() * 2);
    for lease in all {
        if let Some(held) = lease.held() {
            ops.push(TaggedCall {
                limiter: Arc::clone(&lease.limiter),
                call: lease
                    .limiter
                    .scripts
                    .settle_cost_call(&held.hold, "0", Duration::ZERO),
                once: false,
            });
        }
        if let Some(rate) = &lease.rate {
            let (tokens, input, output) = rate.refund_amounts();
            ops.push(TaggedCall {
                limiter: Arc::clone(&lease.limiter),
                call: lease.limiter.scripts.refund_rate_call(
                    &rate.hold,
                    rate.counts_request,
                    tokens,
                    input,
                    output,
                ),
                once: false,
            });
        }
    }
    cleanup_batch(ops).await
}

pub async fn settle_usage_all(
    usage: Option<TokenUsage>,
    leases: &[Lease],
) -> Result<(), LimitsError> {
    let mut all = Vec::new();
    for lease in leases {
        lease.flatten(&mut all);
    }
    if all.is_empty() {
        return Ok(());
    }
    let mut validation_err: Option<LimitsError> = None;
    let mut retryable = Vec::with_capacity(all.len() * 2);
    let mut final_costs = Vec::with_capacity(all.len());
    for lease in all {
        if let (Some(u), Some(rate)) = (usage, &lease.rate)
            && rate.counts_any_tokens()
            && validation_err.is_none()
        {
            if let Err(err) = validate_token_usage(u) {
                validation_err = Some(err);
            } else {
                let (combined, input, output) = rate.adjustments(u);
                if combined != 0 || input != 0 || output != 0 {
                    retryable.push(TaggedCall {
                        limiter: Arc::clone(&lease.limiter),
                        call: lease
                            .limiter
                            .scripts
                            .adjust_tokens_call(&rate.hold, combined, input, output),
                        once: false,
                    });
                }
            }
        }
        if let Some(rate) = &lease.rate
            && rate.holds_concurrency
        {
            retryable.push(TaggedCall {
                limiter: Arc::clone(&lease.limiter),
                call: lease.limiter.scripts.release_concurrency_call(&rate.hold),
                once: false,
            });
        }
        if let (Some(held), Some(cost_state)) = (lease.held(), &lease.cost)
            && !cost_state.actual.is_empty()
        {
            if is_zero_amount(&cost_state.actual) {
                retryable.push(TaggedCall {
                    limiter: Arc::clone(&lease.limiter),
                    call: lease
                        .limiter
                        .scripts
                        .settle_cost_call(&held.hold, "0", Duration::ZERO),
                    once: false,
                });
            } else {
                final_costs.push(TaggedCall {
                    limiter: Arc::clone(&lease.limiter),
                    call: lease.limiter.scripts.settle_cost_call(
                        &held.hold,
                        &cost_state.actual,
                        COST_GRACE,
                    ),
                    once: true,
                });
            }
        }
    }
    let batch_res = settle_batch(retryable, final_costs).await;
    if let Some(err) = validation_err {
        return Err(err);
    }
    batch_res
}

impl Limiter {
    pub(crate) async fn release(&self, hold: &CostHold) -> Result<(), LimitsError> {
        let mut last_err = None;
        for attempt in 0..CLEANUP_ATTEMPTS {
            if attempt > 0 {
                tokio::time::sleep(CLEANUP_BACKOFF * (1_u32 << (attempt - 1))).await;
            }
            match tokio::time::timeout(
                CLEANUP_TIMEOUT,
                self.scripts.settle_cost(hold, "0", Duration::ZERO),
            )
            .await
            {
                Ok(Ok(())) => return Ok(()),
                Ok(Err(err)) => last_err = Some(err),
                Err(_) => {
                    last_err = Some(LimitsError::Service(
                        crate::ServiceError::ambiguous_failure("release timed out"),
                    ));
                }
            }
        }
        Err(last_err.unwrap_or(LimitsError::UnexpectedResponse))
    }

    pub(crate) async fn release_once(&self, hold: &CostHold) {
        let _ = tokio::time::timeout(
            CLEANUP_TIMEOUT,
            self.scripts.settle_cost(hold, "0", Duration::ZERO),
        )
        .await;
    }
}

fn token_adjustment(counts: bool, credit: bool, actual: i64, reserved: i64) -> i64 {
    if !counts {
        return 0;
    }
    let delta = actual - reserved;
    if credit { delta } else { delta.max(0) }
}

fn validate_token_usage(usage: TokenUsage) -> Result<(), LimitsError> {
    for actual in [usage.input, usage.output, usage.total] {
        if !(0..=MAX_COUNTER).contains(&actual) {
            return Err(LimitsError::invalid(
                "actual tokens must be a non-negative Lua-safe integer",
            ));
        }
    }
    Ok(())
}

fn is_zero_amount(amount: &str) -> bool {
    let digits = amount.replacen('.', "", 1);
    !digits.is_empty() && digits.bytes().all(|b| b == b'0')
}
