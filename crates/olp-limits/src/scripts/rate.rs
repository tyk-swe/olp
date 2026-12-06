use std::time::Duration;

use chrono::DateTime;
use redis::Value;

use crate::owners::SharedMembership;
use crate::scripts::replies::{
    ALLOWANCE_FIELDS, DAY_MS, FIXED_WINDOW_MS, HEAD_FIELDS, Head, LIMITS_RESPONSE_VERSION,
    MAX_WINDOW_ID, decode_head, lua_safe, reply_int, switch_arg,
};
use crate::scripts::{Call, CallKind, Runner, ScriptCall, ScriptId};
use crate::types::{Basis, Dimension, ExceededError, LimitsError, RateState};

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Share {
    pub class: String,
    pub percent: i64,
    pub saturation_percent: i64,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RateReservation {
    pub lookup: String,
    pub lease_id: String,
    pub requests_per_minute: i64,
    pub tokens_per_minute: i64,
    pub input_tokens_per_minute: i64,
    pub output_tokens_per_minute: i64,
    pub max_concurrency: i64,
    pub track_concurrency: bool,
    pub tokens: i64,
    pub input_tokens: i64,
    pub output_tokens: i64,
    pub ttl: Duration,
    pub stated: bool,
    pub share: Option<Share>,
    pub member: String,
    pub generation: i64,
}

impl RateReservation {
    fn args(&self) -> Vec<String> {
        let mut args = vec![
            self.requests_per_minute.to_string(),
            self.tokens_per_minute.to_string(),
            self.tokens.to_string(),
            self.max_concurrency.to_string(),
            self.lease_id.clone(),
            duration_millis_i64(self.ttl).to_string(),
            switch_arg(self.stated).to_owned(),
            self.input_tokens_per_minute.to_string(),
            self.output_tokens_per_minute.to_string(),
            self.input_tokens.to_string(),
            self.output_tokens.to_string(),
        ];
        if let Some(share) = &self.share {
            args.push(share.class.clone());
            args.push(share.percent.to_string());
            args.push(share.saturation_percent.to_string());
        }
        if self.track_concurrency {
            args.push("1".to_owned());
        }
        if !self.member.is_empty() {
            args.push(self.member.clone());
            args.push(self.generation.to_string());
        }
        args
    }
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct RateGrant {
    pub window_id: i64,
    pub holds_concurrency: bool,
    pub rate: RateState,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RateHold {
    pub lookup: String,
    pub lease_id: String,
    pub window_id: i64,
    pub class: String,
}

impl RateHold {
    fn classed(&self, mut args: Vec<String>) -> Vec<String> {
        if !self.class.is_empty() {
            args.push(self.class.clone());
        }
        args
    }
}

#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Usage {
    pub requests_this_minute: i64,
    pub tokens_this_minute: i64,
    pub input_tokens_this_minute: i64,
    pub output_tokens_this_minute: i64,
    pub concurrent_requests: i64,
}

impl Runner {
    pub(crate) fn rate_keys(&self, lookup: &str) -> [String; 2] {
        [
            self.key(&format!("{{{lookup}}}:rate")),
            self.key(&format!("{{{lookup}}}:concurrency")),
        ]
    }

    pub(crate) fn class_concurrency_key(&self, lookup: &str, class: &str) -> String {
        self.key(&format!("{{{lookup}}}:concurrency:{class}"))
    }

    pub fn reservation_keys(&self, q: &RateReservation) -> Vec<String> {
        let [rate_key, conc_key] = self.rate_keys(&q.lookup);
        let mut keys = Vec::with_capacity(4);
        keys.push(rate_key);
        keys.push(conc_key);
        if !q.member.is_empty() {
            keys.push(self.key(&format!("{{{}}}:members", q.lookup)));
        }
        if let Some(share) = &q.share {
            keys.push(self.class_concurrency_key(&q.lookup, &share.class));
        }
        keys
    }

    pub async fn sync_memberships(
        &self,
        generation: i64,
        updates: &[SharedMembership],
    ) -> Result<(), LimitsError> {
        let ordinal = generation.to_string();
        let calls: Vec<ScriptCall> = updates
            .iter()
            .map(|update| {
                let mut args = Vec::with_capacity(2 + update.members.len());
                args.push(ordinal.clone());
                args.push(update.ceiling.to_string());
                args.extend(update.members.iter().cloned());
                ScriptCall {
                    script: ScriptId::SyncMembership,
                    keys: vec![self.key(&format!("{{{}}}:members", update.lookup))],
                    args,
                }
            })
            .collect();
        for reply in self.run_all(&calls).await {
            let _ = reply?;
        }
        Ok(())
    }

    pub async fn reserve_rate(&self, q: &RateReservation) -> Result<RateGrant, LimitsError> {
        let call = ScriptCall {
            script: ScriptId::ReserveLimits,
            keys: self.reservation_keys(q),
            args: q.args(),
        };
        let value = self.run_script(&call).await?;
        decode_rate(&value, q)
    }

    pub fn reserve_rate_call(&self, q: RateReservation) -> Call {
        let raw = ScriptCall {
            script: ScriptId::ReserveLimits,
            keys: self.reservation_keys(&q),
            args: q.args(),
        };
        Call {
            raw,
            kind: CallKind::Rate(Box::new(q)),
        }
    }

    pub fn refund_rate_call(
        &self,
        h: &RateHold,
        request: bool,
        tokens: i64,
        input: i64,
        output: i64,
    ) -> Call {
        let [rate_key, conc_key] = self.rate_keys(&h.lookup);
        let mut keys = Vec::with_capacity(3);
        keys.push(rate_key);
        keys.push(conc_key);
        if !h.class.is_empty() {
            keys.push(self.class_concurrency_key(&h.lookup, &h.class));
        }
        let args = h.classed(vec![
            h.window_id.to_string(),
            switch_arg(request).to_owned(),
            tokens.to_string(),
            input.to_string(),
            output.to_string(),
            h.lease_id.clone(),
        ]);
        Call {
            raw: ScriptCall {
                script: ScriptId::RefundLimits,
                keys,
                args,
            },
            kind: CallKind::Ack,
        }
    }

    pub async fn refund_rate(
        &self,
        h: &RateHold,
        request: bool,
        tokens: i64,
        input: i64,
        output: i64,
    ) -> Result<(), LimitsError> {
        let call = self.refund_rate_call(h, request, tokens, input, output);
        let _ = self.run_script(&call.raw).await?;
        Ok(())
    }

    pub fn adjust_tokens_call(&self, h: &RateHold, combined: i64, input: i64, output: i64) -> Call {
        let [rate_key, _] = self.rate_keys(&h.lookup);
        let args = h.classed(vec![
            h.window_id.to_string(),
            combined.to_string(),
            input.to_string(),
            output.to_string(),
            h.lease_id.clone(),
        ]);
        Call {
            raw: ScriptCall {
                script: ScriptId::ReconcileLimits,
                keys: vec![rate_key],
                args,
            },
            kind: CallKind::Ack,
        }
    }

    pub async fn adjust_tokens(
        &self,
        h: &RateHold,
        combined: i64,
        input: i64,
        output: i64,
    ) -> Result<(), LimitsError> {
        let call = self.adjust_tokens_call(h, combined, input, output);
        let _ = self.run_script(&call.raw).await?;
        Ok(())
    }

    pub fn release_concurrency_call(&self, h: &RateHold) -> Call {
        let [_, conc_key] = self.rate_keys(&h.lookup);
        let mut keys = Vec::with_capacity(2);
        keys.push(conc_key);
        if !h.class.is_empty() {
            keys.push(self.class_concurrency_key(&h.lookup, &h.class));
        }
        Call {
            raw: ScriptCall {
                script: ScriptId::ReleaseConcurrency,
                keys,
                args: vec![h.lease_id.clone()],
            },
            kind: CallKind::Ack,
        }
    }

    pub async fn release_concurrency(&self, h: &RateHold) -> Result<(), LimitsError> {
        let call = self.release_concurrency_call(h);
        let _ = self.run_script(&call.raw).await?;
        Ok(())
    }

    pub(crate) fn usage_call(&self, lookup: &str) -> ScriptCall {
        let [rate_key, conc_key] = self.rate_keys(lookup);
        ScriptCall {
            script: ScriptId::ProviderUsage,
            keys: vec![rate_key, conc_key],
            args: Vec::new(),
        }
    }

    pub async fn usage(&self, lookup: &str) -> Result<Usage, LimitsError> {
        let value = self.run_script(&self.usage_call(lookup)).await?;
        decode_usage(&value)
    }

    pub async fn cooldown(&self, key: &str, duration: Duration) -> Result<(), LimitsError> {
        let ms = duration_millis_i64(duration).clamp(1, DAY_MS);
        let call = ScriptCall {
            script: ScriptId::ProviderCooldown,
            keys: vec![key.to_owned()],
            args: vec![ms.to_string()],
        };
        let _ = self.run_script(&call).await?;
        Ok(())
    }
}

pub(crate) fn decode_rate(value: &Value, q: &RateReservation) -> Result<RateGrant, LimitsError> {
    let Value::Array(items) = value else {
        return Err(LimitsError::UnexpectedResponse);
    };
    let head =
        decode_head(items, LIMITS_RESPONSE_VERSION).ok_or(LimitsError::UnexpectedResponse)?;
    let (window, expiry) = (head.first, head.second);
    let failed = head.status == -1 && head.retry == 0 && expiry == 0;
    if failed
        && window > 0
        && matches!(
            head.detail,
            "malformed_rate_state" | "malformed_concurrency_state"
        )
    {
        return Err(exactly(items, HEAD_FIELDS, LimitsError::MalformedState));
    }
    if failed && window == 0 && matches!(head.detail, "invalid_arguments" | "invalid_server_time") {
        return Err(LimitsError::UnexpectedResponse);
    }
    if failed && window > 0 && head.detail == "stale_membership" {
        return Err(exactly(items, HEAD_FIELDS, LimitsError::StaleMembership));
    }
    let decision = rate_decision(&head).ok_or(LimitsError::UnexpectedResponse)?;
    let rejected_dim = match decision {
        RateDecision::Granted => None,
        RateDecision::Rejected(dim) => Some(dim),
    };
    let rate = decode_allowance(&items[HEAD_FIELDS..], q, &head, rejected_dim)
        .ok_or(LimitsError::UnexpectedResponse)?;
    if let Some(dim) = rejected_dim {
        let retry_ms = u64::try_from(head.retry).map_err(|_| LimitsError::UnexpectedResponse)?;
        return Err(LimitsError::exceeded(ExceededError {
            dimension: dim,
            basis: Basis::Cost,
            retry_after: Duration::from_millis(retry_ms),
            estimate: false,
            rate,
        }));
    }
    if (q.max_concurrency > 0 || q.track_concurrency) != (expiry > 0) {
        return Err(LimitsError::UnexpectedResponse);
    }
    Ok(RateGrant {
        window_id: window,
        holds_concurrency: expiry > 0,
        rate,
    })
}

fn exactly(items: &[Value], size: usize, err: LimitsError) -> LimitsError {
    if items.len() == size {
        err
    } else {
        LimitsError::UnexpectedResponse
    }
}

enum RateDecision {
    Granted,
    Rejected(Dimension),
}

fn rate_decision(head: &Head<'_>) -> Option<RateDecision> {
    let (window, expiry) = (head.first, head.second);
    let rejected = head.status == 0 && head.retry >= 1 && window > 0 && expiry == 0;
    if head.status == 1 && head.detail == "ok" && head.retry == 0 && window > 0 {
        return Some(RateDecision::Granted);
    }
    if !rejected {
        return None;
    }
    match head.detail {
        "rpm" if head.retry <= FIXED_WINDOW_MS => Some(RateDecision::Rejected(Dimension::Requests)),
        "tpm" if head.retry <= FIXED_WINDOW_MS => Some(RateDecision::Rejected(Dimension::Tokens)),
        "itpm" if head.retry <= FIXED_WINDOW_MS => {
            Some(RateDecision::Rejected(Dimension::InputTokens))
        }
        "otpm" if head.retry <= FIXED_WINDOW_MS => {
            Some(RateDecision::Rejected(Dimension::OutputTokens))
        }
        "concurrency" => Some(RateDecision::Rejected(Dimension::Concurrency)),
        _ => None,
    }
}

fn decode_allowance(
    items: &[Value],
    q: &RateReservation,
    head: &Head<'_>,
    rejected: Option<Dimension>,
) -> Option<RateState> {
    if !q.stated {
        return items.is_empty().then(RateState::default);
    }
    if items.len() != ALLOWANCE_FIELDS {
        return None;
    }
    let mut fields = [0_i64; ALLOWANCE_FIELDS];
    for (dst, item) in fields.iter_mut().zip(items.iter()) {
        let counter = reply_int(item)?;
        if !lua_safe(counter) {
            return None;
        }
        *dst = counter;
    }
    let [
        request_limit,
        request_remaining,
        token_limit,
        token_remaining,
        reset,
    ] = fields;
    let window = head.first;
    let limited = request_limit > 0 || token_limit > 0;
    let in_window = (1..=FIXED_WINDOW_MS).contains(&reset);
    if request_remaining > request_limit
        || token_remaining > token_limit
        || (limited && (!in_window || window >= MAX_WINDOW_ID))
        || (!limited && reset != 0)
        || request_limit != q.requests_per_minute
        || (q.member.is_empty() && token_limit != q.tokens_per_minute)
        || (!q.member.is_empty() && token_limit == 0)
    {
        return None;
    }
    match rejected {
        None => {
            if (request_limit > 0 && request_remaining >= request_limit)
                || (token_limit > 0 && token_remaining >= token_limit)
            {
                return None;
            }
        }
        Some(Dimension::Requests) => {
            if request_limit == 0 || request_remaining != 0 || head.retry != reset {
                return None;
            }
        }
        Some(Dimension::Tokens) => {
            if token_limit == 0 || head.retry != reset {
                return None;
            }
        }
        Some(_) => {}
    }
    if !limited {
        return Some(RateState::default());
    }
    let reset_ms = u64::try_from(reset).ok()?;
    let reset_at = DateTime::from_timestamp_millis((window + 1) * FIXED_WINDOW_MS)?;
    Some(RateState {
        request_limit,
        token_limit,
        request_remaining,
        token_remaining,
        reset_after: Duration::from_millis(reset_ms),
        reset_at: Some(reset_at),
    })
}

pub(crate) fn decode_usage(value: &Value) -> Result<Usage, LimitsError> {
    let Value::Array(items) = value else {
        return Err(LimitsError::UnexpectedResponse);
    };
    if items.len() != 5 {
        return Err(LimitsError::UnexpectedResponse);
    }
    let mut counters = [0_i64; 5];
    for (dst, item) in counters.iter_mut().zip(items.iter()) {
        let counter = reply_int(item).ok_or(LimitsError::UnexpectedResponse)?;
        if !lua_safe(counter) {
            return Err(LimitsError::UnexpectedResponse);
        }
        *dst = counter;
    }
    Ok(Usage {
        requests_this_minute: counters[0],
        tokens_this_minute: counters[1],
        concurrent_requests: counters[2],
        input_tokens_this_minute: counters[3],
        output_tokens_this_minute: counters[4],
    })
}

pub(crate) fn duration_millis_i64(d: Duration) -> i64 {
    i64::try_from(d.as_millis()).unwrap_or(i64::MAX)
}
