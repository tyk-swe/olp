mod cost;
mod rate;
mod replies;

use std::error::Error as _;
use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, OnceLock};

use olp_platform::coordination::{Client, CommandError, LuaScript, PipelineReply, namespace};
use redis::Value;

pub use cost::{CostCaps, CostHold, Durable, SupplyAnswer, SupplyQuery, UsageAnswer};
pub use rate::{RateGrant, RateHold, RateReservation, Share, Usage};

const RESERVE_LIMITS_SRC: &str = include_str!("reserve_limits.lua");
const RECONCILE_LIMITS_SRC: &str = include_str!("reconcile_limits.lua");
const REFUND_LIMITS_SRC: &str = include_str!("refund_limits.lua");
const RELEASE_CONCURRENCY_SRC: &str = include_str!("release_concurrency.lua");
const RESERVE_COST_SRC: &str = include_str!("reserve_cost.lua");
const RECONCILE_COST_SRC: &str = include_str!("reconcile_cost.lua");
const SETTLE_COST_SRC: &str = include_str!("settle_cost.lua");
const PROVIDER_USAGE_SRC: &str = include_str!("provider_usage.lua");
const PROVIDER_COOLDOWN_SRC: &str = include_str!("provider_cooldown.lua");
const SYNC_MEMBERSHIP_SRC: &str = include_str!("sync_membership.lua");

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ScriptId {
    ReserveLimits,
    ReconcileLimits,
    RefundLimits,
    ReleaseConcurrency,
    ReserveCost,
    ReconcileCost,
    SettleCost,
    ProviderUsage,
    ProviderCooldown,
    SyncMembership,
}

pub struct ScriptEntry {
    pub id: ScriptId,
    pub source: &'static str,
    pub lua: LuaScript,
}

impl ScriptEntry {
    fn new(id: ScriptId, source: &'static str) -> Self {
        Self {
            id,
            source,
            lua: LuaScript::new(source),
        }
    }

    pub fn sha1(&self) -> &str {
        self.lua.sha1()
    }
}

pub struct ScriptCatalog {
    pub reserve_limits: ScriptEntry,
    pub reconcile_limits: ScriptEntry,
    pub refund_limits: ScriptEntry,
    pub release_concurrency: ScriptEntry,
    pub reserve_cost: ScriptEntry,
    pub reconcile_cost: ScriptEntry,
    pub settle_cost: ScriptEntry,
    pub provider_usage: ScriptEntry,
    pub provider_cooldown: ScriptEntry,
    pub sync_membership: ScriptEntry,
}

impl ScriptCatalog {
    pub fn global() -> &'static Self {
        static CATALOG: OnceLock<ScriptCatalog> = OnceLock::new();
        CATALOG.get_or_init(|| Self {
            reserve_limits: ScriptEntry::new(ScriptId::ReserveLimits, RESERVE_LIMITS_SRC),
            reconcile_limits: ScriptEntry::new(ScriptId::ReconcileLimits, RECONCILE_LIMITS_SRC),
            refund_limits: ScriptEntry::new(ScriptId::RefundLimits, REFUND_LIMITS_SRC),
            release_concurrency: ScriptEntry::new(
                ScriptId::ReleaseConcurrency,
                RELEASE_CONCURRENCY_SRC,
            ),
            reserve_cost: ScriptEntry::new(ScriptId::ReserveCost, RESERVE_COST_SRC),
            reconcile_cost: ScriptEntry::new(ScriptId::ReconcileCost, RECONCILE_COST_SRC),
            settle_cost: ScriptEntry::new(ScriptId::SettleCost, SETTLE_COST_SRC),
            provider_usage: ScriptEntry::new(ScriptId::ProviderUsage, PROVIDER_USAGE_SRC),
            provider_cooldown: ScriptEntry::new(ScriptId::ProviderCooldown, PROVIDER_COOLDOWN_SRC),
            sync_membership: ScriptEntry::new(ScriptId::SyncMembership, SYNC_MEMBERSHIP_SRC),
        })
    }

    pub fn get(&self, id: ScriptId) -> &ScriptEntry {
        match id {
            ScriptId::ReserveLimits => &self.reserve_limits,
            ScriptId::ReconcileLimits => &self.reconcile_limits,
            ScriptId::RefundLimits => &self.refund_limits,
            ScriptId::ReleaseConcurrency => &self.release_concurrency,
            ScriptId::ReserveCost => &self.reserve_cost,
            ScriptId::ReconcileCost => &self.reconcile_cost,
            ScriptId::SettleCost => &self.settle_cost,
            ScriptId::ProviderUsage => &self.provider_usage,
            ScriptId::ProviderCooldown => &self.provider_cooldown,
            ScriptId::SyncMembership => &self.sync_membership,
        }
    }

    pub fn all(&self) -> [&ScriptEntry; 10] {
        [
            &self.reserve_limits,
            &self.reconcile_limits,
            &self.refund_limits,
            &self.release_concurrency,
            &self.reserve_cost,
            &self.reconcile_cost,
            &self.settle_cost,
            &self.provider_usage,
            &self.provider_cooldown,
            &self.sync_membership,
        ]
    }
}

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub trait Commander: Send + Sync {
    fn do_args<'a>(&'a self, args: &'a [String]) -> BoxFuture<'a, Result<Value, CommandError>>;
    fn pipeline<'a>(
        &'a self,
        commands: &'a [Vec<String>],
    ) -> BoxFuture<'a, Result<Vec<PipelineReply>, CommandError>>;
}

#[derive(Clone)]
pub struct CoordinationCommander {
    client: Client,
}

impl CoordinationCommander {
    pub const fn new(client: Client) -> Self {
        Self { client }
    }

    pub const fn client(&self) -> &Client {
        &self.client
    }
}

impl Commander for CoordinationCommander {
    fn do_args<'a>(&'a self, args: &'a [String]) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            let borrowed: Vec<&str> = args.iter().map(String::as_str).collect();
            self.client.do_args(&borrowed).await
        })
    }

    fn pipeline<'a>(
        &'a self,
        commands: &'a [Vec<String>],
    ) -> BoxFuture<'a, Result<Vec<PipelineReply>, CommandError>> {
        Box::pin(async move { self.client.pipeline(commands).await })
    }
}

#[derive(Clone)]
pub struct Runner {
    client: Arc<dyn Commander>,
    namespace: String,
}

impl Runner {
    pub fn new(
        client: Arc<dyn Commander>,
        ns: impl Into<String>,
    ) -> Result<Self, crate::LimitsError> {
        let ns = ns.into();
        if ns.is_empty() || ns.len() > 128 {
            return Err(crate::LimitsError::invalid(
                "limits: namespace must be 1-128 characters",
            ));
        }
        if !ns
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b':' | b'_' | b'-'))
        {
            return Err(crate::LimitsError::invalid(
                "limits: namespace may only contain ASCII letters, digits, ':', '_' and '-'",
            ));
        }
        Ok(Self {
            client,
            namespace: ns,
        })
    }

    pub fn for_installation(
        client: Arc<dyn Commander>,
        installation_id: &str,
    ) -> Result<Self, crate::LimitsError> {
        Self::new(client, format!("{}limits", namespace(installation_id)))
    }

    pub fn from_client(client: Client, installation_id: &str) -> Result<Self, crate::LimitsError> {
        Self::for_installation(
            Arc::new(CoordinationCommander::new(client)),
            installation_id,
        )
    }

    pub fn namespace(&self) -> &str {
        &self.namespace
    }

    pub fn key(&self, name: &str) -> String {
        format!("{}:{name}", self.namespace)
    }

    pub async fn do_args(&self, args: &[String]) -> Result<Value, crate::LimitsError> {
        self.client
            .do_args(args)
            .await
            .map_err(crate::LimitsError::from)
    }

    pub async fn ping(&self) -> Result<(), crate::LimitsError> {
        let args = [String::from("PING")];
        let value = self.do_args(&args).await?;
        match replies::reply_string(&value) {
            Some("PONG") => Ok(()),
            _ => Err(crate::LimitsError::UnexpectedResponse),
        }
    }

    pub async fn preload_scripts(&self, client: &Client) -> Result<(), crate::LimitsError> {
        for entry in ScriptCatalog::global().all() {
            let _ = entry.lua.load(client).await?;
        }
        Ok(())
    }

    pub(crate) async fn run_script(&self, call: &ScriptCall) -> Result<Value, crate::LimitsError> {
        let cached = call.command(true);
        let result = self.client.do_args(&cached).await;
        let final_result = match result {
            Err(ref err) if is_missing_script_error(err) => {
                let uncached = call.command(false);
                self.client.do_args(&uncached).await
            }
            other => other,
        };
        final_result.map_err(crate::LimitsError::from)
    }

    pub(crate) async fn run_all(
        &self,
        calls: &[ScriptCall],
    ) -> Vec<Result<Value, crate::LimitsError>> {
        if calls.is_empty() {
            return Vec::new();
        }
        let mut replies = self.run_pipelined(calls, true).await;
        let missing: Vec<usize> = replies
            .iter()
            .enumerate()
            .filter_map(|(idx, res)| match res {
                Err(crate::LimitsError::Service(svc))
                    if !svc.is_ambiguous() && svc.message.contains("NOSCRIPT") =>
                {
                    Some(idx)
                }
                _ => None,
            })
            .collect();
        if missing.is_empty() {
            return replies;
        }
        let retried_calls: Vec<ScriptCall> = missing.iter().map(|&i| calls[i].clone()).collect();
        let retried = self.run_pipelined(&retried_calls, false).await;
        for (pos, answer) in retried.into_iter().enumerate() {
            replies[missing[pos]] = answer;
        }
        replies
    }

    async fn run_pipelined(
        &self,
        calls: &[ScriptCall],
        cached: bool,
    ) -> Vec<Result<Value, crate::LimitsError>> {
        let commands: Vec<Vec<String>> = calls.iter().map(|c| c.command(cached)).collect();
        match self.client.pipeline(&commands).await {
            Ok(values) if values.len() == calls.len() => values
                .into_iter()
                .map(|reply| match reply {
                    PipelineReply::Value(v) => Ok(v),
                    PipelineReply::Refused(msg) => Err(crate::LimitsError::Service(
                        crate::ServiceError::definite(msg),
                    )),
                })
                .collect(),
            Ok(_) => (0..calls.len())
                .map(|_| {
                    Err(crate::LimitsError::Service(
                        crate::ServiceError::ambiguous_failure("unexpected pipeline reply length"),
                    ))
                })
                .collect(),
            Err(err) => {
                let svc = crate::ServiceError::from_command(&err);
                (0..calls.len())
                    .map(|_| Err(crate::LimitsError::Service(svc.clone())))
                    .collect()
            }
        }
    }

    pub async fn run_calls(&self, calls: &[Call]) -> Vec<Result<CallOutput, crate::LimitsError>> {
        if calls.is_empty() {
            return Vec::new();
        }
        if calls.len() == 1 {
            let reply = self.run_script(&calls[0].raw).await;
            return vec![decode_call_reply(&calls[0].kind, reply)];
        }
        let raw: Vec<ScriptCall> = calls.iter().map(|c| c.raw.clone()).collect();
        self.run_all(&raw)
            .await
            .into_iter()
            .zip(calls.iter())
            .map(|(reply, call)| decode_call_reply(&call.kind, reply))
            .collect()
    }
}

#[derive(Debug, Clone)]
pub(crate) struct ScriptCall {
    pub script: ScriptId,
    pub keys: Vec<String>,
    pub args: Vec<String>,
}

impl ScriptCall {
    pub fn command(&self, cached: bool) -> Vec<String> {
        let entry = ScriptCatalog::global().get(self.script);
        let mut cmd = Vec::with_capacity(3 + self.keys.len() + self.args.len());
        if cached {
            cmd.push("EVALSHA".to_owned());
            cmd.push(entry.sha1().to_owned());
        } else {
            cmd.push("EVAL".to_owned());
            cmd.push(entry.source.to_owned());
        }
        cmd.push(self.keys.len().to_string());
        cmd.extend(self.keys.iter().cloned());
        cmd.extend(self.args.iter().cloned());
        cmd
    }
}

#[derive(Debug, Clone)]
pub enum CallOutput {
    Ack,
    Rate(RateGrant),
}

#[derive(Debug, Clone)]
pub(crate) enum CallKind {
    Ack,
    Rate(Box<RateReservation>),
    Cost(crate::Basis),
    SettleCost,
}

#[derive(Debug, Clone)]
pub struct Call {
    pub(crate) raw: ScriptCall,
    pub(crate) kind: CallKind,
}

fn decode_call_reply(
    kind: &CallKind,
    reply: Result<Value, crate::LimitsError>,
) -> Result<CallOutput, crate::LimitsError> {
    let value = reply?;
    match kind {
        CallKind::Ack => Ok(CallOutput::Ack),
        CallKind::Rate(reservation) => rate::decode_rate(&value, reservation).map(CallOutput::Rate),
        CallKind::Cost(basis) => cost::decode_cost(&value, *basis).map(|()| CallOutput::Ack),
        CallKind::SettleCost => cost::decode_settle_cost(&value).map(|()| CallOutput::Ack),
    }
}

fn is_missing_script_error(err: &CommandError) -> bool {
    if err.is_ambiguous() {
        return false;
    }
    err.source()
        .is_some_and(|cause| cause.to_string().contains("NOSCRIPT"))
}
