use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::{DateTime, Duration as ChronoDuration, TimeZone, Utc};
use olp_limits::scripts::{BoxFuture, Commander};
use olp_limits::{
    AttemptClass, AttemptRecord, CIRCUIT_OPEN_FOR, CircuitTracker, FleetMirror, FleetState,
    ProbeResult, ProbeStatus, Runner, cooldown_duration, credential_scope, slot_scope,
};
use olp_platform::coordination::{CommandError, PipelineReply};
use redis::Value;

type ReplyFn = Box<dyn Fn(&[String]) -> Result<Value, CommandError> + Send + Sync>;

struct FakeCommander {
    commands: Mutex<Vec<Vec<String>>>,
    reply: ReplyFn,
}

impl FakeCommander {
    fn new<F>(f: F) -> Arc<Self>
    where
        F: Fn(&[String]) -> Result<Value, CommandError> + Send + Sync + 'static,
    {
        Arc::new(Self {
            commands: Mutex::new(Vec::new()),
            reply: Box::new(f),
        })
    }

    fn commands(&self) -> Vec<Vec<String>> {
        self.commands
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .clone()
    }
}

impl Commander for FakeCommander {
    fn do_args<'a>(&'a self, args: &'a [String]) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            self.commands
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner)
                .push(args.to_vec());
            (self.reply)(args)
        })
    }

    fn pipeline<'a>(
        &'a self,
        _commands: &'a [Vec<String>],
    ) -> BoxFuture<'a, Result<Vec<PipelineReply>, CommandError>> {
        Box::pin(async move { Ok(Vec::new()) })
    }
}

fn state_for(cmd: Arc<FakeCommander>) -> FleetState {
    match Runner::new(cmd, "test") {
        Ok(runner) => FleetState::new(runner),
        Err(err) => panic!("Runner::new failed: {err}"),
    }
}

#[tokio::test]
async fn fleet_cooldowns_parse_resp3_nested_and_resp2_flat_and_publish_gt() {
    let now = Utc
        .with_ymd_and_hms(2026, 4, 1, 12, 0, 0)
        .single()
        .unwrap_or(Utc::now());
    let future = now + ChronoDuration::seconds(30);
    let future2 = now + ChronoDuration::seconds(45);

    #[allow(clippy::cast_precision_loss)]
    let future_f64 = future.timestamp_millis() as f64;
    let resp3_cmd = FakeCommander::new(move |args| {
        if args[0] == "ZRANGEBYSCORE" {
            return Ok(Value::Array(vec![Value::Array(vec![
                Value::SimpleString("slot:a".to_owned()),
                Value::Double(future_f64),
            ])]));
        }
        Ok(Value::Int(0))
    });
    let got3 = match state_for(resp3_cmd).cooldowns(now).await {
        Ok(m) => m,
        Err(err) => panic!("resp3 cooldowns failed: {err}"),
    };
    assert_eq!(got3.len(), 1);
    assert_eq!(got3.get("slot:a"), Some(&future));

    let resp2_cmd = FakeCommander::new(move |args| {
        if args[0] == "ZRANGEBYSCORE" {
            return Ok(Value::Array(vec![
                Value::BulkString(b"slot:a".to_vec()),
                Value::BulkString(future.timestamp_millis().to_string().into_bytes()),
                Value::BulkString(b"slot:b".to_vec()),
                Value::BulkString(future2.timestamp_millis().to_string().into_bytes()),
            ]));
        }
        Ok(Value::Int(0))
    });
    let got2 = match state_for(resp2_cmd).cooldowns(now).await {
        Ok(m) => m,
        Err(err) => panic!("resp2 cooldowns failed: {err}"),
    };
    assert_eq!(got2.len(), 2);
    assert_eq!(got2.get("slot:a"), Some(&future));
    assert_eq!(got2.get("slot:b"), Some(&future2));

    let pub_cmd = FakeCommander::new(|_| Ok(Value::Int(1)));
    let state = state_for(Arc::clone(&pub_cmd));
    if let Err(err) = state.publish_cooldown("slot:a", Some(future)).await {
        panic!("publish_cooldown set failed: {err}");
    }
    if let Err(err) = state.publish_cooldown("slot:a", None).await {
        panic!("publish_cooldown clear failed: {err}");
    }
    let cmds = pub_cmd.commands();
    assert_eq!(cmds.len(), 3);
    assert_eq!(cmds[0][0], "ZADD");
    assert_eq!(cmds[0][2], "GT");
    assert_eq!(cmds[1][0], "PEXPIRE");
    assert_eq!(cmds[2][0], "ZREM");

    assert_eq!(
        credential_scope("0192CF87-D4AB-7F2E-A8B1-C2D3E4F50607", None, 0),
        "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607:00000000-0000-0000-0000-000000000000"
    );
    assert_eq!(
        slot_scope("0192CF87-D4AB-7F2E-A8B1-C2D3E4F50607"),
        "slot:0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
    );
}

#[tokio::test]
async fn fleet_circuits_and_probes_round_trip() {
    let now = Utc
        .with_ymd_and_hms(2026, 4, 1, 12, 0, 0)
        .single()
        .unwrap_or(Utc::now());
    let until = now + ChronoDuration::seconds(30);
    let probe = ProbeResult {
        status: ProbeStatus::Healthy,
        class: String::new(),
        model: "gpt-4o".to_owned(),
        observed_at: now,
        latency_ms: 42,
    };
    let probe_json = match serde_json::to_string(&probe) {
        Ok(s) => s,
        Err(err) => panic!("serialize probe: {err}"),
    };
    let cmd = FakeCommander::new(move |args| match args[0].as_str() {
        "HGETALL" if args[1].ends_with(":circuits") => Ok(Value::Array(vec![
            Value::SimpleString("prov-1".to_owned()),
            Value::SimpleString(until.timestamp_millis().to_string()),
        ])),
        "HGETALL" if args[1].ends_with(":probes") => Ok(Value::Map(vec![(
            Value::SimpleString("prov-1".to_owned()),
            Value::SimpleString(probe_json.clone()),
        )])),
        "SET" => Ok(Value::SimpleString("OK".to_owned())),
        _ => Ok(Value::Int(1)),
    });
    let state = state_for(cmd);
    let circuits = match state.circuits(now).await {
        Ok(c) => c,
        Err(err) => panic!("circuits failed: {err}"),
    };
    assert_eq!(circuits.get("prov-1"), Some(&until));

    let probes = match state.probes().await {
        Ok(p) => p,
        Err(err) => panic!("probes failed: {err}"),
    };
    assert_eq!(probes.get("prov-1"), Some(&probe));

    assert_eq!(
        state
            .claim_probe("prov-1", Duration::from_secs(15))
            .await
            .ok(),
        Some(true)
    );
    assert_eq!(state.cooling(&["slot:a"]).await.ok(), Some(true));
}

#[test]
fn circuit_tracker_enforces_half_open_probe_and_scoped_cooldowns() {
    let now = Arc::new(Mutex::new(
        Utc.with_ymd_and_hms(2026, 3, 10, 12, 0, 0)
            .single()
            .unwrap_or(Utc::now()),
    ));
    let clock_ref = Arc::clone(&now);
    let clock: Arc<dyn Fn() -> DateTime<Utc> + Send + Sync> = Arc::new(move || {
        *clock_ref
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    });

    assert_eq!(cooldown_duration(Duration::ZERO), Duration::from_secs(10));
    assert_eq!(
        cooldown_duration(Duration::from_hours(1)),
        Duration::from_secs(60)
    );

    let tracker = CircuitTracker::new(Arc::clone(&clock));
    tracker.cooldown("primary", "default", Duration::from_secs(30));
    assert!(tracker.cooling_down("primary", "default"));
    assert!(!tracker.cooling_down("primary", "backup"));
    assert!(!tracker.cooling_down("secondary", "default"));
    tracker.end_cooldown("primary", "default");
    assert!(!tracker.cooling_down("primary", "default"));

    let fail_fact = AttemptRecord {
        class: AttemptClass::UpstreamServer,
        local_refusal: false,
        has_interaction: false,
    };
    for _ in 0..5 {
        tracker.record("provider", fail_fact, false);
    }
    assert!(tracker.is_open("provider"));
    assert_eq!(tracker.open_circuits(), 1);
    assert_eq!(tracker.claim("provider"), (false, false));

    {
        let mut ts = now
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        *ts += ChronoDuration::from_std(CIRCUIT_OPEN_FOR)
            .unwrap_or_else(|_| ChronoDuration::seconds(30));
    }
    assert_eq!(tracker.claim("provider"), (true, true));
    tracker.record("provider", fail_fact, false);
    assert_eq!(tracker.claim("provider"), (false, false));

    tracker.record(
        "provider",
        AttemptRecord {
            class: AttemptClass::Success,
            local_refusal: false,
            has_interaction: false,
        },
        true,
    );
    assert!(!tracker.is_open("provider"));
    assert_eq!(tracker.open_circuits(), 0);
}

#[tokio::test]
async fn fleet_mirror_updates_immediately_and_clears_on_unreadable_poll() {
    let now = Utc
        .with_ymd_and_hms(2026, 4, 1, 12, 0, 0)
        .single()
        .unwrap_or(Utc::now());
    let clock: Arc<dyn Fn() -> DateTime<Utc> + Send + Sync> = Arc::new(move || now);
    let mirror = FleetMirror::new(clock);
    mirror.set_synced_for_test(true);

    mirror.publish_cooldown("cred:1", Some(now + ChronoDuration::minutes(1)));
    assert!(mirror.cooling(&["cred:1"]));
    mirror.publish_cooldown("cred:1", None);
    assert!(!mirror.cooling(&["cred:1"]));

    let failing_cmd = FakeCommander::new(|_| Err(CommandError::timeout()));
    mirror
        .poll(&state_for(failing_cmd), Duration::from_millis(50))
        .await;
    assert!(!mirror.mirroring_cooldowns());
    assert!(!mirror.marked());
}
