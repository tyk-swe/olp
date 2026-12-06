use std::collections::HashMap;
use std::io;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::{Duration as ChronoDuration, TimeZone, Utc};
use olp_limits::scripts::{BoxFuture, Commander, Share as ScriptShare};
use olp_limits::{
    Basis, CapProbe, CapState, CostBudget, CostCaps, Dimension, DurableSyncer, Limiter,
    LimitsError, MAX_COUNTER, Owner, OwnerKind, QuotaProbe, RateLimits, RateReservation, Request,
    Runner, ScriptCatalog, Snapshot, TokenUsage, Usage, Windows,
};
use olp_platform::coordination::{CommandError, PipelineReply};
use redis::{ErrorKind, RedisError, Value};

const OWNER: &str = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607";
const REQUEST_ID: &str = "0192CF87-D4AB-7F2E-A8B1-C2D3E4F50608";
const TEST_WINDOW: i64 = 29_823_060;

type AnswerFn = Box<dyn Fn(&[String]) -> Result<Value, CommandError> + Send + Sync>;

struct ScriptedCommander {
    asked: Mutex<Vec<Vec<String>>>,
    answer: AnswerFn,
}

impl ScriptedCommander {
    fn new<F>(f: F) -> Arc<Self>
    where
        F: Fn(&[String]) -> Result<Value, CommandError> + Send + Sync + 'static,
    {
        Arc::new(Self {
            asked: Mutex::new(Vec::new()),
            answer: Box::new(f),
        })
    }

    fn commands(&self) -> Vec<Vec<String>> {
        self.asked
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }
}

impl Commander for ScriptedCommander {
    fn do_args<'a>(&'a self, args: &'a [String]) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            self.asked
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .push(args.to_vec());
            (self.answer)(args)
        })
    }

    fn pipeline<'a>(
        &'a self,
        commands: &'a [Vec<String>],
    ) -> BoxFuture<'a, Result<Vec<PipelineReply>, CommandError>> {
        Box::pin(async move {
            let mut out = Vec::with_capacity(commands.len());
            for cmd in commands {
                match self.do_args(cmd).await {
                    Ok(v) => out.push(PipelineReply::Value(v)),
                    Err(err) => {
                        let msg = std::error::Error::source(&err)
                            .map_or_else(|| err.to_string(), ToString::to_string);
                        out.push(PipelineReply::Refused(msg));
                    }
                }
            }
            Ok(out)
        })
    }
}

fn head_reply(status: i64, detail: &str, retry: i64, window: i64, expiry: i64) -> Value {
    Value::Array(vec![
        Value::Int(2),
        Value::Int(status),
        Value::SimpleString(detail.to_owned()),
        Value::Int(retry),
        Value::Int(window),
        Value::Int(expiry),
    ])
}

fn rate_reply(
    status: i64,
    detail: &str,
    retry: i64,
    window: i64,
    expiry: i64,
    allowance: [i64; 5],
) -> Value {
    let mut items = vec![
        Value::Int(2),
        Value::Int(status),
        Value::SimpleString(detail.to_owned()),
        Value::Int(retry),
        Value::Int(window),
        Value::Int(expiry),
    ];
    for val in allowance {
        items.push(Value::Int(val));
    }
    Value::Array(items)
}

fn cost_ok() -> Value {
    Value::Array(vec![
        Value::Int(1),
        Value::Int(1),
        Value::SimpleString("ok".to_owned()),
        Value::Int(0),
        Value::Int(20_000),
        Value::Int(24_000),
    ])
}

fn cost_settled() -> Value {
    Value::Array(vec![
        Value::Int(1),
        Value::Int(1),
        Value::SimpleString("ok".to_owned()),
        Value::Int(1),
        Value::Int(0),
    ])
}

fn noscript_err() -> CommandError {
    CommandError::from_redis(RedisError::from((
        ErrorKind::Extension,
        "NOSCRIPT",
        "NOSCRIPT No matching script. Please use EVAL.".to_owned(),
    )))
}

fn runner_for(cmd: Arc<ScriptedCommander>) -> Runner {
    match Runner::for_installation(cmd, "inst-42") {
        Ok(r) => r,
        Err(err) => panic!("Runner::for_installation failed: {err}"),
    }
}

#[test]
fn script_catalog_embeds_all_ten_lua_scripts_with_sha1_digests() {
    let all = ScriptCatalog::global().all();
    assert_eq!(all.len(), 10);
    let mut digests = std::collections::HashSet::new();
    for entry in all {
        assert_ne!(entry.source, "");
        assert_eq!(entry.sha1().len(), 40);
        assert!(entry.sha1().bytes().all(|b| b.is_ascii_hexdigit()));
        assert!(digests.insert(entry.sha1()));
    }
}

#[test]
fn share_class_members_key_does_not_collide_with_membership_key() {
    let cmd = ScriptedCommander::new(|_| Ok(Value::Nil));
    let runner = runner_for(cmd);
    assert_eq!(runner.namespace(), "olp:inst-42:limits");

    let share_only = runner.reservation_keys(&RateReservation {
        lookup: "lookup_one_abc".to_owned(),
        share: Some(ScriptShare {
            class: "members".to_owned(),
            percent: 50,
            saturation_percent: 80,
        }),
        ..RateReservation::default()
    });
    assert_eq!(share_only.len(), 3);
    assert_eq!(share_only[0], "olp:inst-42:limits:{lookup_one_abc}:rate");
    assert_eq!(
        share_only[1],
        "olp:inst-42:limits:{lookup_one_abc}:concurrency"
    );
    assert_eq!(
        share_only[2],
        "olp:inst-42:limits:{lookup_one_abc}:concurrency:members"
    );

    let both = runner.reservation_keys(&RateReservation {
        lookup: "lookup_one_abc".to_owned(),
        member: "provider_1".to_owned(),
        share: Some(ScriptShare {
            class: "members".to_owned(),
            percent: 50,
            saturation_percent: 80,
        }),
        ..RateReservation::default()
    });
    assert_eq!(both.len(), 4);
    assert!(both[2].ends_with("}:members"));
    assert!(both[3].ends_with(":concurrency:members"));
}

#[tokio::test]
async fn reserve_rate_handles_stale_membership_split_dimensions_and_malformed_replies() {
    let stale_cmd =
        ScriptedCommander::new(|_| Ok(head_reply(-1, "stale_membership", 0, TEST_WINDOW, 0)));
    let stale_err = runner_for(stale_cmd)
        .reserve_rate(&RateReservation {
            lookup: "sg_lookup_abc".to_owned(),
            lease_id: "lease".to_owned(),
            tokens_per_minute: 1000,
            tokens: 5,
            ttl: Duration::from_secs(1),
            member: "member".to_owned(),
            generation: 3,
            ..RateReservation::default()
        })
        .await;
    assert!(matches!(stale_err, Err(LimitsError::StaleMembership)));

    for (detail, want_dim) in [
        ("itpm", Dimension::InputTokens),
        ("otpm", Dimension::OutputTokens),
    ] {
        let cmd =
            ScriptedCommander::new(move |_| Ok(head_reply(0, detail, 30_000, TEST_WINDOW, 0)));
        let res = runner_for(Arc::clone(&cmd))
            .reserve_rate(&RateReservation {
                lookup: "lookup_one_abc".to_owned(),
                lease_id: "lease".to_owned(),
                tokens: 50,
                input_tokens: 40,
                output_tokens: 10,
                input_tokens_per_minute: 2000,
                output_tokens_per_minute: 500,
                ttl: Duration::from_secs(1),
                ..RateReservation::default()
            })
            .await;
        let Err(LimitsError::Exceeded(exc)) = res else {
            panic!("expected Exceeded for {detail}, got {res:?}");
        };
        assert_eq!(exc.dimension, want_dim);
        assert_eq!(exc.retry_after, Duration::from_secs(30));
    }

    let ok_allowance = [10, 4, 1000, 900, 30_000];
    let good_cmd =
        ScriptedCommander::new(move |_| Ok(rate_reply(1, "ok", 0, TEST_WINDOW, 0, ok_allowance)));
    let stated_req = RateReservation {
        lookup: "lookup_one_abc".to_owned(),
        lease_id: "lease".to_owned(),
        requests_per_minute: 10,
        tokens_per_minute: 1000,
        tokens: 5,
        ttl: Duration::from_secs(1),
        stated: true,
        ..RateReservation::default()
    };
    let granted = match runner_for(good_cmd).reserve_rate(&stated_req).await {
        Ok(g) => g,
        Err(err) => panic!("expected grant: {err}"),
    };
    assert_eq!(granted.rate.request_remaining, 4);
    assert_eq!(granted.rate.token_remaining, 900);

    let malformed_values = [
        head_reply(1, "ok", 0, TEST_WINDOW, 0),
        rate_reply(1, "ok", 1, TEST_WINDOW, 0, ok_allowance),
        rate_reply(1, "ok", 0, 0, 0, ok_allowance),
        rate_reply(0, "rpm", 60_001, TEST_WINDOW, 0, [10, 0, 1000, 900, 60_001]),
        rate_reply(1, "ok", 0, TEST_WINDOW, 0, [10, 11, 1000, 900, 30_000]),
        rate_reply(1, "ok", 0, TEST_WINDOW, 0, [10, 10, 1000, 900, 30_000]),
        rate_reply(1, "ok", 0, MAX_COUNTER / 60_000, 0, ok_allowance),
        Value::Int(1),
    ];
    for value in malformed_values {
        let cmd = ScriptedCommander::new(move |_| Ok(value.clone()));
        let res = runner_for(cmd).reserve_rate(&stated_req).await;
        assert!(
            matches!(res, Err(LimitsError::UnexpectedResponse)),
            "expected UnexpectedResponse, got {res:?}"
        );
    }
}

#[tokio::test]
async fn evalsha_falls_back_to_eval_only_on_non_ambiguous_noscript() {
    let fallback_cmd = ScriptedCommander::new(|args| {
        if args[0] == "EVALSHA" {
            return Err(noscript_err());
        }
        Ok(Value::Array(vec![
            Value::Int(3),
            Value::Int(90),
            Value::Int(2),
            Value::Int(70),
            Value::Int(20),
        ]))
    });
    let usage = match runner_for(Arc::clone(&fallback_cmd))
        .usage("lookup_one_abc")
        .await
    {
        Ok(u) => u,
        Err(err) => panic!("usage failed: {err}"),
    };
    assert_eq!(
        usage,
        Usage {
            requests_this_minute: 3,
            tokens_this_minute: 90,
            concurrent_requests: 2,
            input_tokens_this_minute: 70,
            output_tokens_this_minute: 20,
        }
    );
    let sent = fallback_cmd.commands();
    assert_eq!(sent.len(), 2);
    assert_eq!(sent[0][0], "EVALSHA");
    assert_eq!(sent[1][0], "EVAL");

    let ambiguous_cmd = ScriptedCommander::new(|_| {
        Err(CommandError::from_redis(RedisError::from(io::Error::new(
            io::ErrorKind::TimedOut,
            "NOSCRIPT fake timeout",
        ))))
    });
    let err = runner_for(Arc::clone(&ambiguous_cmd))
        .usage("lookup_one_abc")
        .await;
    assert!(matches!(err, Err(LimitsError::Service(svc)) if svc.is_ambiguous()));
    assert_eq!(ambiguous_cmd.commands().len(), 1);
}

#[tokio::test]
async fn verify_cost_and_install_snapshot_preserve_basis_and_durable_states() {
    let caps = CostCaps {
        owner: Owner::new(OWNER, OwnerKind::Key, Basis::Charge),
        daily: "1".to_owned(),
        weekly: String::new(),
        monthly: String::new(),
        increases: String::new(),
    };

    let missing_cmd = ScriptedCommander::new(|_| {
        Ok(Value::Array(vec![
            Value::Int(1),
            Value::Int(-1),
            Value::SimpleString("uninitialized_durable_cost_state".to_owned()),
            Value::Int(0),
            Value::Int(1),
            Value::Int(2),
        ]))
    });
    let missing_err = runner_for(missing_cmd).verify_cost(&caps).await;
    assert!(matches!(missing_err, Err(LimitsError::DurableMissing)));
    assert!(
        missing_err
            .as_ref()
            .is_err_and(LimitsError::is_uninitialized_cost)
    );

    let unsettled_cmd = ScriptedCommander::new(|_| {
        Ok(Value::Array(vec![
            Value::Int(1),
            Value::Int(-1),
            Value::SimpleString("unsettled_durable_cost_state".to_owned()),
            Value::Int(0),
            Value::Int(1),
            Value::Int(2),
        ]))
    });
    let unsettled_err = runner_for(unsettled_cmd).verify_cost(&caps).await;
    assert!(matches!(unsettled_err, Err(LimitsError::UninitializedCost)));

    let exceeded_cmd = ScriptedCommander::new(|_| {
        Ok(Value::Array(vec![
            Value::Int(1),
            Value::Int(0),
            Value::SimpleString("daily_cost".to_owned()),
            Value::Int(250),
            Value::Int(1),
            Value::Int(2),
        ]))
    });
    let exceeded = runner_for(Arc::clone(&exceeded_cmd))
        .verify_cost(&caps)
        .await;
    let Err(LimitsError::Exceeded(exc)) = exceeded else {
        panic!("expected Exceeded, got {exceeded:?}");
    };
    assert_eq!(exc.basis, Basis::Charge);
    assert_eq!(exc.dimension, Dimension::DailyCost);
    assert_eq!(exc.retry_after, Duration::from_millis(250));
    assert!(
        exceeded_cmd.commands()[0]
            .iter()
            .any(|arg| arg.ends_with(":charge:durable"))
    );

    let snap_cmd = ScriptedCommander::new(|_| Ok(cost_settled()));
    let day = Utc
        .with_ymd_and_hms(2026, 3, 1, 0, 0, 0)
        .single()
        .unwrap_or(Utc::now());
    let snap = Snapshot {
        owner_id: OWNER.to_owned(),
        basis: Basis::Charge,
        windows: Windows {
            daily_id: 1,
            daily_start: day,
            daily_end: day + ChronoDuration::days(1),
            weekly_id: 1,
            weekly_start: day,
            weekly_end: day + ChronoDuration::days(7),
            monthly_id: 2,
            monthly_start: day,
            monthly_end: day + ChronoDuration::days(31),
        },
        daily_accrued: "0.5".to_owned(),
        weekly_accrued: "0.5".to_owned(),
        monthly_accrued: "0.6".to_owned(),
        unpriced_attempts: 0,
        request_id: REQUEST_ID.to_owned(),
    };
    let installed = match runner_for(Arc::clone(&snap_cmd))
        .install_snapshot(&snap, None)
        .await
    {
        Ok(i) => i,
        Err(err) => panic!("install_snapshot failed: {err}"),
    };
    assert!(installed.daily);
    assert!(!installed.monthly);
    let joined = snap_cmd.commands()[0].join(" ");
    assert!(joined.contains(":charge:day"));
    assert!(!joined.contains(":cost:day"));
}

struct CountingSyncer {
    syncs: AtomicUsize,
}

impl DurableSyncer for CountingSyncer {
    fn sync_owner<'a>(&'a self, _owner_id: &'a str) -> BoxFuture<'a, Result<(), LimitsError>> {
        Box::pin(async move {
            self.syncs.fetch_add(1, Ordering::SeqCst);
            Ok(())
        })
    }
}

fn touched(args: &[String]) -> &'static str {
    if args.len() < 4 {
        return "";
    }
    let key = &args[3];
    if key.ends_with(":pending") {
        "settle_cost"
    } else if key.ends_with(":day") {
        "reserve_cost"
    } else if key.ends_with(":concurrency") {
        "release_concurrency"
    } else if key.ends_with(":rate") && args.len() >= 12 {
        "reserve_rate"
    } else if key.ends_with(":rate") && args[2] == "1" {
        "reconcile_rate"
    } else if key.ends_with(":rate") {
        "refund_rate"
    } else {
        ""
    }
}

fn cost_request(basis: Basis, with_rate: bool) -> Request {
    let budget = CostBudget::new(
        Owner::new(OWNER, OwnerKind::Key, basis),
        Some("10".to_owned()),
        None,
        None,
        String::new(),
    );
    let held = budget.map(|b| b.holding("0.25", REQUEST_ID));
    let mut rate = RateLimits::default();
    if with_rate {
        rate.requests_per_minute = Some(10);
    }
    Request {
        lookup: "lookup_one_abc".to_owned(),
        lease_ttl: Duration::from_secs(5),
        rate,
        cost: held,
        membership: None,
    }
}

#[tokio::test]
async fn limiter_handles_ambiguous_reserve_cost_repair_and_conservative_settlement() {
    let ambiguous_cmd = ScriptedCommander::new(|args| match touched(args) {
        "reserve_cost" => Err(CommandError::timeout()),
        "settle_cost" => Ok(cost_settled()),
        _ => Ok(cost_ok()),
    });
    let limiter = Limiter::new(runner_for(Arc::clone(&ambiguous_cmd)));
    let res = limiter.reserve(&cost_request(Basis::Cost, false)).await;
    assert!(matches!(res, Err(LimitsError::Service(svc)) if svc.is_ambiguous()));
    let settles: Vec<_> = ambiguous_cmd
        .commands()
        .into_iter()
        .filter(|c| touched(c) == "settle_cost")
        .collect();
    assert_eq!(settles.len(), 1);
    assert!(settles[0].iter().any(|arg| arg == "0"));

    let calls = Arc::new(AtomicUsize::new(0));
    let calls_ref = Arc::clone(&calls);
    let repair_cmd = ScriptedCommander::new(move |args| {
        if touched(args) == "reserve_cost" && calls_ref.fetch_add(1, Ordering::SeqCst) == 0 {
            return Ok(Value::Array(vec![
                Value::Int(1),
                Value::Int(-1),
                Value::SimpleString("uninitialized_durable_cost_state".to_owned()),
                Value::Int(0),
                Value::Int(1),
                Value::Int(2),
            ]));
        }
        if touched(args) == "settle_cost" {
            return Ok(cost_settled());
        }
        Ok(cost_ok())
    });
    let syncer = Arc::new(CountingSyncer {
        syncs: AtomicUsize::new(0),
    });
    let durable_limiter = Limiter::new_durable(
        runner_for(Arc::clone(&repair_cmd)),
        Some(Arc::clone(&syncer) as Arc<dyn DurableSyncer>),
    );
    let mut lease = match durable_limiter
        .reserve(&cost_request(Basis::Charge, false))
        .await
    {
        Ok(l) => l,
        Err(err) => panic!("repaired reserve failed: {err}"),
    };
    assert_eq!(syncer.syncs.load(Ordering::SeqCst), 1);

    if let Err(err) = lease
        .grow_cost("0.30", "0.70", REQUEST_ID, Duration::from_secs(5))
        .await
    {
        panic!("grow_cost failed: {err}");
    }
    lease.set_conservative_cost("0.20", "0.40", true);
    if let Err(err) = lease.settle(None).await {
        panic!("settle failed: {err}");
    }
    let settle_cmds: Vec<_> = repair_cmd
        .commands()
        .into_iter()
        .filter(|c| touched(c) == "settle_cost")
        .collect();
    assert_eq!(settle_cmds.len(), 1);
    let joined = settle_cmds[0].join(" ");
    assert!(joined.contains(":charge:pending"));
    assert!(
        joined.contains(" 0.70 "),
        "conservative ambiguous settlement must keep max(estimate=0.70, actual=0.40), got: {joined}"
    );
}

#[tokio::test]
async fn limiter_reserve_all_rolls_back_on_partial_failure() {
    let mut answers = HashMap::new();
    answers.insert("reserve_cost", cost_ok());
    answers.insert("settle_cost", cost_settled());
    answers.insert("refund_rate", Value::Int(1));
    let rate_hits = Arc::new(AtomicUsize::new(0));
    let rate_hits_ref = Arc::clone(&rate_hits);
    let batch_cmd = ScriptedCommander::new(move |args| {
        if touched(args) == "reserve_rate" {
            if rate_hits_ref.fetch_add(1, Ordering::SeqCst) == 0 {
                return Ok(head_reply(1, "ok", 0, TEST_WINDOW, 0));
            }
            return Ok(head_reply(0, "rpm", 5_000, TEST_WINDOW, 0));
        }
        Ok(answers.get(touched(args)).cloned().unwrap_or(Value::Int(1)))
    });
    let limiter = Limiter::new(runner_for(Arc::clone(&batch_cmd)));
    let reqs = vec![
        cost_request(Basis::Cost, true),
        cost_request(Basis::Cost, true),
    ];
    let err = limiter.reserve_all(&reqs).await;
    assert!(matches!(err, Err((1, LimitsError::Exceeded(_)))));
    let refunded_rates = batch_cmd
        .commands()
        .into_iter()
        .filter(|c| touched(c) == "refund_rate")
        .count();
    let refunded_costs = batch_cmd
        .commands()
        .into_iter()
        .filter(|c| touched(c) == "settle_cost")
        .count();
    assert_eq!(refunded_rates, 1);
    assert_eq!(refunded_costs, 2);
}

#[tokio::test]
async fn limiter_supply_computes_headroom_and_settle_reconciles_tokens() {
    let supply_cmd = ScriptedCommander::new(|args| {
        if args.len() > 3 && args[3].ends_with(":day") {
            return Ok(Value::Array(vec![
                Value::Int(1),
                Value::Int(0),
                Value::SimpleString("daily_cost".to_owned()),
                Value::Int(500),
                Value::Int(1),
                Value::Int(2),
            ]));
        }
        Ok(Value::Array(vec![
            Value::Int(2),
            Value::Int(500),
            Value::Int(1),
            Value::Int(0),
            Value::Int(0),
        ]))
    });
    let supply_limiter = Limiter::new(runner_for(supply_cmd));
    let (headroom, caps) = supply_limiter
        .supply(
            &[QuotaProbe {
                lookup: "lookup_one_abc".to_owned(),
                requests_per_minute: Some(10),
                tokens_per_minute: Some(1000),
                input_tokens_per_minute: None,
                output_tokens_per_minute: None,
                max_concurrency: Some(4),
            }],
            &[CapProbe {
                owner_id: OWNER.to_owned(),
                daily: Some("10".to_owned()),
                monthly: None,
            }],
        )
        .await;
    assert_eq!(headroom.len(), 1);
    assert!(headroom[0].known);
    assert!((headroom[0].fraction - 0.5).abs() < 1e-9);
    assert_eq!(caps, vec![CapState::Exhausted]);

    let token_cmd = ScriptedCommander::new(|args| match touched(args) {
        "reserve_rate" => Ok(head_reply(1, "ok", 0, TEST_WINDOW, 100)),
        _ => Ok(Value::Int(1)),
    });
    let token_limiter = Limiter::new(runner_for(Arc::clone(&token_cmd)));
    let req = Request {
        lookup: "lookup_one_abc".to_owned(),
        lease_ttl: Duration::from_secs(5),
        rate: RateLimits {
            tokens_per_minute: Some(1000),
            max_concurrency: Some(5),
            tokens: 100,
            ..RateLimits::default()
        },
        cost: None,
        membership: None,
    };
    let lease = match token_limiter.reserve(&req).await {
        Ok(l) => l,
        Err(err) => panic!("reserve failed: {err}"),
    };
    if let Err(err) = lease
        .settle_usage(Some(TokenUsage {
            total: 150,
            ..TokenUsage::default()
        }))
        .await
    {
        panic!("settle_usage failed: {err}");
    }
    let cmds = token_cmd.commands();
    assert!(cmds.iter().any(|c| touched(c) == "reconcile_rate"));
    assert!(cmds.iter().any(|c| touched(c) == "release_concurrency"));
}
