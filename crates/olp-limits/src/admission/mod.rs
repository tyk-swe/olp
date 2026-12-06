mod batch;
mod lease;
mod request;

use std::sync::Arc;
use std::time::{Duration, Instant};

use olp_domain::ids::new_uuid_v7;

use crate::owners::{Owner, OwnerKind, SharedMembership, hyphenated_uuid};
use crate::scripts::{
    BoxFuture, CostCaps, CostHold, RateGrant, RateHold, RateReservation, Runner,
    Share as ScriptShare,
};
use crate::types::{Basis, CostBudget, Installed, LimitsError, RateState, Snapshot};

pub use lease::{Lease, TokenUsage, refund_all, settle_usage_all};
pub use request::{
    CapProbe, CapState, Headroom, Membership, OutagePolicy, QuotaProbe, RateLimits, Request, Share,
    load_outage_policy,
};

pub(crate) const COST_GRACE: Duration = Duration::from_mins(5);

pub trait DurableSyncer: Send + Sync {
    fn sync_owner<'a>(&'a self, owner_id: &'a str) -> BoxFuture<'a, Result<(), LimitsError>>;
}

pub struct Limiter {
    pub(crate) scripts: Runner,
    pub(crate) durable: Option<Arc<dyn DurableSyncer>>,
}

impl Limiter {
    pub fn new(runner: Runner) -> Arc<Self> {
        Arc::new(Self {
            scripts: runner,
            durable: None,
        })
    }

    pub fn new_durable(runner: Runner, durable: Option<Arc<dyn DurableSyncer>>) -> Arc<Self> {
        Arc::new(Self {
            scripts: runner,
            durable,
        })
    }

    pub fn runner(&self) -> &Runner {
        &self.scripts
    }

    pub async fn ping(&self) -> Result<(), LimitsError> {
        self.scripts.ping().await
    }

    pub async fn reserve(self: &Arc<Self>, request: &Request) -> Result<Lease, LimitsError> {
        request.validate()?;
        let cost = self
            .hold_cost(request.cost.as_ref(), request.lease_ttl)
            .await?;
        let lease = Lease::from_parts(Arc::clone(self), None, cost);
        if !request.rate.applies() {
            return Ok(lease);
        }
        match self.reserve_rate(request).await {
            Ok(rate) => Ok(lease.with_rate(rate)),
            Err(err) => {
                lease.abandon_cost(err.is_service_error()).await;
                Err(err)
            }
        }
    }

    pub async fn reserve_all(
        self: &Arc<Self>,
        requests: &[Request],
    ) -> Result<Vec<Lease>, (usize, LimitsError)> {
        if requests.is_empty() {
            return Ok(Vec::new());
        }
        if requests.len() == 1 {
            return self
                .reserve(&requests[0])
                .await
                .map(|lease| vec![lease])
                .map_err(|err| (0, err));
        }
        for (idx, req) in requests.iter().enumerate() {
            if let Err(err) = req.validate() {
                return Err((idx, err));
            }
        }
        let costs = self.reserve_cost_batch(requests).await?;
        let rates = match self.reserve_rate_batch(requests).await {
            Ok(rates) => rates,
            Err((partial_rates, fail_idx, err)) => {
                let mut to_refund = Vec::with_capacity(requests.len());
                for (cost, rate) in costs.into_iter().zip(partial_rates) {
                    if cost.is_some() || rate.is_some() {
                        to_refund.push(Lease::from_parts(Arc::clone(self), rate, cost));
                    }
                }
                let _ = refund_all(&to_refund).await;
                return Err((fail_idx, err));
            }
        };
        Ok(costs
            .into_iter()
            .zip(rates)
            .map(|(cost, rate)| Lease::from_parts(Arc::clone(self), rate, cost))
            .collect())
    }

    async fn hold_cost(
        &self,
        budget: Option<&CostBudget>,
        ttl: Duration,
    ) -> Result<Option<lease::CostHoldState>, LimitsError> {
        let Some(budget) = budget else {
            return Ok(None);
        };
        let reservation = self.reserve_cost(budget, ttl, false).await?;
        Ok(Some(lease::CostHoldState {
            budget: budget.clone(),
            reservation,
            actual: String::new(),
        }))
    }

    async fn reserve_rate(&self, request: &Request) -> Result<lease::RateHoldState, LimitsError> {
        let reservation = build_rate_reservation(request);
        let granted = self.scripts.reserve_rate(&reservation).await?;
        Ok(build_rate_hold(request, &reservation, granted))
    }

    pub(crate) async fn reserve_cost(
        &self,
        budget: &CostBudget,
        ttl: Duration,
        retain: bool,
    ) -> Result<Option<lease::CostReservation>, LimitsError> {
        let caps = CostCaps::from_budget(budget);
        let Some(estimate) = &budget.estimate else {
            let first = self
                .scripts
                .reserve_cost(&caps, "0", "", Duration::ZERO)
                .await;
            self.repaired(&budget.owner.id, first, || {
                self.scripts.reserve_cost(&caps, "0", "", Duration::ZERO)
            })
            .await?;
            return Ok(None);
        };
        let hold = CostHold {
            owner: budget.owner.clone(),
            lease_id: hyphenated_uuid(&estimate.request_id),
        };
        let hold_ttl = ttl.saturating_add(COST_GRACE);
        let first = self
            .scripts
            .reserve_cost(&caps, &estimate.amount, &hold.lease_id, hold_ttl)
            .await;
        let decision = self
            .repaired(&budget.owner.id, first, || {
                self.scripts
                    .reserve_cost(&caps, &estimate.amount, &hold.lease_id, hold_ttl)
            })
            .await;
        match decision {
            Ok(()) => Ok(Some(lease::CostReservation {
                hold,
                estimated_amount: estimate.amount.clone(),
            })),
            Err(err) => {
                if !retain && err.is_ambiguous() {
                    self.release_once(&hold).await;
                }
                Err(err)
            }
        }
    }

    pub(crate) async fn repaired<F, Fut>(
        &self,
        owner_id: &str,
        decision: Result<(), LimitsError>,
        again: F,
    ) -> Result<(), LimitsError>
    where
        F: FnOnce() -> Fut,
        Fut: std::future::Future<Output = Result<(), LimitsError>>,
    {
        if !matches!(decision, Err(LimitsError::DurableMissing)) {
            return decision;
        }
        let Some(durable) = &self.durable else {
            return decision;
        };
        durable.sync_owner(owner_id).await?;
        again().await
    }

    pub async fn sync_shared_memberships(
        &self,
        generation: i64,
        updates: &[SharedMembership],
    ) -> Result<(), LimitsError> {
        self.scripts.sync_memberships(generation, updates).await
    }

    pub async fn install_snapshot(&self, snapshot: &Snapshot) -> Result<Installed, LimitsError> {
        self.scripts.install_snapshot(snapshot, None).await
    }

    pub async fn install_snapshot_batch(
        &self,
        snapshots: &[Snapshot],
    ) -> Vec<Result<Installed, LimitsError>> {
        self.scripts.install_snapshots(snapshots).await
    }

    pub async fn install_snapshots(&self, snapshots: &[Snapshot]) -> Result<(), LimitsError> {
        for res in self.scripts.install_snapshots(snapshots).await {
            let _ = res?;
        }
        Ok(())
    }

    pub async fn supply(
        &self,
        quotas: &[QuotaProbe],
        caps: &[CapProbe],
    ) -> (Vec<Headroom>, Vec<CapState>) {
        let query = crate::scripts::SupplyQuery {
            lookups: quotas.iter().map(|q| q.lookup.clone()).collect(),
            caps: caps
                .iter()
                .map(|c| {
                    CostCaps::from_budget(&CostBudget {
                        owner: Owner::new(&c.owner_id, OwnerKind::Supply, Basis::Cost),
                        daily: c.daily.clone(),
                        weekly: None,
                        monthly: c.monthly.clone(),
                        increases: String::new(),
                        estimate: None,
                    })
                })
                .collect(),
        };
        let answer = self.scripts.supply(&query).await;
        let headroom = quotas
            .iter()
            .zip(answer.usage)
            .map(|(quota, usage_ans)| match usage_ans.usage {
                Ok(usage) => Headroom {
                    fraction: quota.headroom(usage),
                    known: true,
                },
                Err(_) => Headroom::default(),
            })
            .collect();
        let mut states = Vec::with_capacity(caps.len());
        for ((probe, cap_query), cap_res) in caps.iter().zip(&query.caps).zip(answer.caps) {
            let resolved = self
                .repaired(&probe.owner_id, cap_res, || {
                    self.scripts.check_cost(cap_query)
                })
                .await;
            states.push(cap_state(&resolved));
        }
        (headroom, states)
    }
}

fn cap_state(result: &Result<(), LimitsError>) -> CapState {
    match result {
        Ok(()) => CapState::Available,
        Err(LimitsError::Exceeded(_)) => CapState::Exhausted,
        Err(_) => CapState::Unknown,
    }
}

pub(crate) fn build_rate_reservation(request: &Request) -> RateReservation {
    let id = new_uuid_v7();
    let (lease_id, share) = if request.rate.share.divides() {
        (
            format!("{}.{id}", request.rate.share.class),
            Some(ScriptShare {
                class: request.rate.share.class.clone(),
                percent: request.rate.share.percent,
                saturation_percent: request.rate.share.saturation_percent,
            }),
        )
    } else {
        (id, None)
    };
    let (member, generation) = match &request.membership {
        Some(m) => (m.member.clone(), m.generation),
        None => (String::new(), 0),
    };
    RateReservation {
        lookup: request.lookup.clone(),
        lease_id,
        requests_per_minute: request.rate.requests_per_minute.unwrap_or(0),
        tokens_per_minute: request.rate.tokens_per_minute.unwrap_or(0),
        input_tokens_per_minute: request.rate.input_tokens_per_minute.unwrap_or(0),
        output_tokens_per_minute: request.rate.output_tokens_per_minute.unwrap_or(0),
        max_concurrency: request.rate.max_concurrency.unwrap_or(0),
        track_concurrency: request.rate.track_concurrency,
        tokens: request.rate.tokens,
        input_tokens: request.rate.input_tokens,
        output_tokens: request.rate.output_tokens,
        ttl: request.lease_ttl,
        stated: request.rate.reports(),
        share,
        member,
        generation,
    }
}

pub(crate) fn build_rate_hold(
    request: &Request,
    reservation: &RateReservation,
    granted: RateGrant,
) -> lease::RateHoldState {
    let reported = reservation.stated.then(|| lease::RateAnswer {
        state: granted.rate,
        at: Instant::now(),
    });
    lease::RateHoldState {
        hold: RateHold {
            lookup: request.lookup.clone(),
            lease_id: reservation.lease_id.clone(),
            window_id: granted.window_id,
            class: request.rate.share.class.clone(),
        },
        tokens: request.rate.tokens,
        input_tokens: request.rate.input_tokens,
        output_tokens: request.rate.output_tokens,
        counts_tokens: request.rate.tokens_per_minute.is_some(),
        counts_input: request.rate.input_tokens_per_minute.is_some(),
        counts_output: request.rate.output_tokens_per_minute.is_some(),
        counts_request: request.rate.requests_per_minute.is_some(),
        holds_concurrency: granted.holds_concurrency,
        credit_combined: request.rate.credit_combined,
        reported,
    }
}

pub(crate) fn ceil_millis(duration: Duration) -> Duration {
    let nanos = duration.as_nanos();
    if nanos == 0 {
        return Duration::ZERO;
    }
    let ms = nanos.div_ceil(1_000_000);
    Duration::from_millis(u64::try_from(ms).unwrap_or(u64::MAX))
}

pub(crate) fn empty_rate_state() -> RateState {
    RateState::default()
}
