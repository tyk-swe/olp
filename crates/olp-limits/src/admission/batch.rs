use std::collections::HashMap;
use std::sync::Arc;
use std::time::Duration;

use crate::admission::lease::{
    CLEANUP_ATTEMPTS, CLEANUP_BACKOFF, CLEANUP_TIMEOUT, CostHoldState, CostReservation,
    RateHoldState, SETTLE_TIMEOUT,
};
use crate::admission::{
    COST_GRACE, Lease, Limiter, Request, build_rate_hold, build_rate_reservation, refund_all,
};
use crate::owners::hyphenated_uuid;
use crate::scripts::{Call, CallOutput, CostCaps, CostHold, RateReservation};
use crate::types::{CostBudget, LimitsError};

struct CostBatchEntry {
    req_idx: usize,
    budget: CostBudget,
    held: Option<CostReservation>,
    call: Call,
}

impl Limiter {
    pub(crate) async fn reserve_cost_batch(
        self: &Arc<Self>,
        requests: &[Request],
    ) -> Result<Vec<Option<CostHoldState>>, (usize, LimitsError)> {
        let mut entries = Vec::with_capacity(requests.len());
        for (idx, req) in requests.iter().enumerate() {
            let Some(budget) = &req.cost else {
                continue;
            };
            let caps = CostCaps::from_budget(budget);
            let (held, call) = match &budget.estimate {
                None => (
                    None,
                    self.scripts
                        .reserve_cost_call(&caps, "0", "", Duration::ZERO),
                ),
                Some(est) => {
                    let hold = CostHold {
                        owner: budget.owner.clone(),
                        lease_id: hyphenated_uuid(&est.request_id),
                    };
                    let call = self.scripts.reserve_cost_call(
                        &caps,
                        &est.amount,
                        &hold.lease_id,
                        req.lease_ttl.saturating_add(COST_GRACE),
                    );
                    (
                        Some(CostReservation {
                            hold,
                            estimated_amount: est.amount.clone(),
                        }),
                        call,
                    )
                }
            };
            entries.push(CostBatchEntry {
                req_idx: idx,
                budget: budget.clone(),
                held,
                call,
            });
        }
        let mut holds: Vec<Option<CostHoldState>> = (0..requests.len()).map(|_| None).collect();
        if entries.is_empty() {
            return Ok(holds);
        }
        let calls: Vec<Call> = entries.iter().map(|e| e.call.clone()).collect();
        let results = self.scripts.run_calls(&calls).await;
        let repaired = self.repair_cost_batch(&entries, results).await;

        let mut first_fail: Option<(usize, LimitsError)> = None;
        let mut refund_indices = Vec::new();
        for (idx, res) in repaired.into_iter().enumerate() {
            match res {
                Ok(_) => refund_indices.push(idx),
                Err(err) => {
                    if err.is_ambiguous() {
                        refund_indices.push(idx);
                    }
                    if first_fail.is_none() {
                        first_fail = Some((entries[idx].req_idx, err));
                    }
                }
            }
        }
        if let Some((fail_idx, err)) = first_fail {
            let to_refund: Vec<Lease> = refund_indices
                .into_iter()
                .filter_map(|i| {
                    let e = &entries[i];
                    e.held.as_ref().map(|held| {
                        Lease::from_parts(
                            Arc::clone(self),
                            None,
                            Some(CostHoldState {
                                budget: e.budget.clone(),
                                reservation: Some(held.clone()),
                                actual: String::new(),
                            }),
                        )
                    })
                })
                .collect();
            if !to_refund.is_empty() {
                let _ = refund_all(&to_refund).await;
            }
            return Err((fail_idx, err));
        }
        for entry in entries {
            holds[entry.req_idx] = Some(CostHoldState {
                budget: entry.budget,
                reservation: entry.held,
                actual: String::new(),
            });
        }
        Ok(holds)
    }

    async fn repair_cost_batch(
        &self,
        entries: &[CostBatchEntry],
        mut results: Vec<Result<CallOutput, LimitsError>>,
    ) -> Vec<Result<CallOutput, LimitsError>> {
        let missing: Vec<usize> = results
            .iter()
            .enumerate()
            .filter_map(|(i, res)| matches!(res, Err(LimitsError::DurableMissing)).then_some(i))
            .collect();
        if missing.is_empty() {
            return results;
        }
        let Some(durable) = &self.durable else {
            return results;
        };
        let mut retry_indices = Vec::new();
        let mut retry_calls = Vec::new();
        for idx in missing {
            match durable.sync_owner(&entries[idx].budget.owner.id).await {
                Ok(()) => {
                    retry_indices.push(idx);
                    retry_calls.push(entries[idx].call.clone());
                }
                Err(err) => results[idx] = Err(err),
            }
        }
        if retry_calls.is_empty() {
            return results;
        }
        let retry_results = self.scripts.run_calls(&retry_calls).await;
        for (pos, res) in retry_results.into_iter().enumerate() {
            results[retry_indices[pos]] = res;
        }
        results
    }

    pub(crate) async fn reserve_rate_batch(
        &self,
        requests: &[Request],
    ) -> Result<Vec<Option<RateHoldState>>, (Vec<Option<RateHoldState>>, usize, LimitsError)> {
        struct RateEntry {
            req_idx: usize,
            reservation: RateReservation,
        }
        let mut entries = Vec::with_capacity(requests.len());
        for (idx, req) in requests.iter().enumerate() {
            if !req.rate.applies() {
                continue;
            }
            entries.push(RateEntry {
                req_idx: idx,
                reservation: build_rate_reservation(req),
            });
        }
        let mut holds: Vec<Option<RateHoldState>> = (0..requests.len()).map(|_| None).collect();
        if entries.is_empty() {
            return Ok(holds);
        }
        let calls: Vec<Call> = entries
            .iter()
            .map(|e| self.scripts.reserve_rate_call(e.reservation.clone()))
            .collect();
        let results = self.scripts.run_calls(&calls).await;
        let mut first_fail: Option<(usize, LimitsError)> = None;
        for (entry, res) in entries.into_iter().zip(results) {
            match res {
                Ok(CallOutput::Rate(grant)) => {
                    holds[entry.req_idx] = Some(build_rate_hold(
                        &requests[entry.req_idx],
                        &entry.reservation,
                        grant,
                    ));
                }
                Ok(CallOutput::Ack) => {
                    if first_fail.is_none() {
                        first_fail = Some((entry.req_idx, LimitsError::UnexpectedResponse));
                    }
                }
                Err(err) => {
                    if first_fail.is_none() {
                        first_fail = Some((entry.req_idx, err));
                    }
                }
            }
        }
        if let Some((fail_idx, err)) = first_fail {
            return Err((holds, fail_idx, err));
        }
        Ok(holds)
    }
}

pub(crate) struct TaggedCall {
    pub limiter: Arc<Limiter>,
    pub call: Call,
    pub once: bool,
}

fn group_by_limiter(ops: Vec<TaggedCall>) -> Vec<Vec<TaggedCall>> {
    let mut groups: Vec<Vec<TaggedCall>> = Vec::new();
    let mut by_ptr: HashMap<usize, usize> = HashMap::new();
    for op in ops {
        let key = Arc::as_ptr(&op.limiter) as usize;
        if let Some(&idx) = by_ptr.get(&key) {
            groups[idx].push(op);
        } else {
            let idx = groups.len();
            by_ptr.insert(key, idx);
            groups.push(vec![op]);
        }
    }
    groups
}

pub(crate) async fn settle_batch(
    retryable: Vec<TaggedCall>,
    final_costs: Vec<TaggedCall>,
) -> Result<(), LimitsError> {
    if retryable.is_empty() {
        return run_once_batch(SETTLE_TIMEOUT, final_costs).await;
    }
    if final_costs.is_empty() {
        return cleanup_batch(retryable).await;
    }
    let mut combined = Vec::with_capacity(retryable.len() + final_costs.len());
    combined.extend(retryable);
    for mut op in final_costs {
        op.once = true;
        combined.push(op);
    }
    execute_cleanup_batch(combined).await
}

pub(crate) async fn cleanup_batch(ops: Vec<TaggedCall>) -> Result<(), LimitsError> {
    if ops.is_empty() {
        return Ok(());
    }
    execute_cleanup_batch(ops).await
}

async fn execute_cleanup_batch(ops: Vec<TaggedCall>) -> Result<(), LimitsError> {
    let mut first_err: Option<LimitsError> = None;
    for group in group_by_limiter(ops) {
        let mut pending = group;
        let mut last_errs: Vec<Option<LimitsError>> = (0..pending.len()).map(|_| None).collect();
        for attempt in 0..CLEANUP_ATTEMPTS {
            if attempt > 0 {
                tokio::time::sleep(CLEANUP_BACKOFF * (1_u32 << (attempt - 1))).await;
            }
            let calls: Vec<Call> = pending.iter().map(|op| op.call.clone()).collect();
            let limiter = Arc::clone(&pending[0].limiter);
            let run_results = match tokio::time::timeout(
                CLEANUP_TIMEOUT,
                limiter.scripts.run_calls(&calls),
            )
            .await
            {
                Ok(results) => results,
                Err(_) => (0..calls.len())
                    .map(|_| {
                        Err(LimitsError::Service(
                            crate::ServiceError::ambiguous_failure("cleanup timed out"),
                        ))
                    })
                    .collect(),
            };
            let mut next_pending = Vec::new();
            let mut next_errs = Vec::new();
            for (op, res) in pending.into_iter().zip(run_results) {
                let Err(err) = res else {
                    continue;
                };
                if op.once {
                    if first_err.is_none() {
                        first_err = Some(err);
                    }
                    continue;
                }
                next_pending.push(op);
                next_errs.push(Some(err));
            }
            pending = next_pending;
            last_errs = next_errs;
            if pending.is_empty() {
                break;
            }
        }
        for err in last_errs.into_iter().flatten() {
            if first_err.is_none() {
                first_err = Some(err);
            }
        }
    }
    first_err.map_or(Ok(()), Err)
}

async fn run_once_batch(timeout: Duration, ops: Vec<TaggedCall>) -> Result<(), LimitsError> {
    if ops.is_empty() {
        return Ok(());
    }
    let mut first_err: Option<LimitsError> = None;
    for group in group_by_limiter(ops) {
        let calls: Vec<Call> = group.iter().map(|op| op.call.clone()).collect();
        let limiter = Arc::clone(&group[0].limiter);
        let Ok(results) = tokio::time::timeout(timeout, limiter.scripts.run_calls(&calls)).await
        else {
            if first_err.is_none() {
                first_err = Some(LimitsError::Service(
                    crate::ServiceError::ambiguous_failure("settle timed out"),
                ));
            }
            continue;
        };
        for res in results {
            if let Err(err) = res
                && first_err.is_none()
            {
                first_err = Some(err);
            }
        }
    }
    first_err.map_or(Ok(()), Err)
}
