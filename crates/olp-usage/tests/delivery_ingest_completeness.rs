use std::collections::BTreeMap;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::{DateTime, Duration as ChronoDuration, Utc};
use olp_usage::completeness::instance::{process_name, sanitize_host};
use olp_usage::completeness::store::{
    classify_consumer_status, classify_epoch_state, loss_window_start, validate_checkpoint,
};
use olp_usage::completeness::{
    ConsumerState, EpochState, LossCounters, LossReport, Snapshot, SnapshotSource,
};
use olp_usage::delivery::{Delivery, DeliveryError, StreamWriter, WriteBatchFuture, WriteFuture};
use olp_usage::event::{
    Attempt, AttemptUsage, Event, Origin, UsageEvidence, UsageQuantities, WIRE_VERSION,
};
use olp_usage::ingest::persist::{FactCharge, UnpricedCause, classify_unpriced, sum_fact_charges};
use olp_usage::ingest::protocol::{
    parse_auto_claim_reply, parse_group_progress, parse_pending_summary, parse_read_reply,
    parse_stream_id,
};
use olp_usage::ingest::workflow_event_id;
use olp_usage::pricebook::AttemptPricing;
use redis::Value;

type TestResult = Result<(), Box<dyn std::error::Error>>;

fn ts(secs: i64) -> DateTime<Utc> {
    DateTime::from_timestamp(1_760_000_000 + secs, 0).unwrap_or_else(Utc::now)
}

fn valid_event(idx: u8) -> Event {
    let started = ts(0);
    let completed = ts(1);
    let id = |n: u8| format!("0198a8c0-0000-7000-8000-00000000{idx:02x}{n:02x}");
    Event {
        training_tokens: None,
        storage_byte_seconds: None,
        cache_token_seconds: None,
        container_sessions: BTreeMap::new(),
        trace_id: String::new(),
        cache_lookup_reason: None,
        cache_result: String::new(),
        evaluator_guardrail_id: None,
        budget_boundary: String::new(),
        version: WIRE_VERSION,
        event_id: id(1),
        request_id: id(2),
        runtime_generation_id: id(3),
        end_user_digest: String::new(),
        api_key_id: id(4),
        agent_principal_id: String::new(),
        member_principal_id: String::new(),
        delegation_pair_digest: String::new(),
        attribution: BTreeMap::new(),
        origin: Origin::Caller,
        parent_request_id: None,
        guardrail_decisions: Vec::new(),
        budget_group_id: None,
        provider_id: Some(id(5)),
        route_slug: "chat".to_owned(),
        upstream_model: Some("gpt-4o".to_owned()),
        operation: "generation".to_owned(),
        surface: "openai".to_owned(),
        request_started_at: started,
        request_completed_at: completed,
        http_outcome_pending: false,
        observed_at: completed,
        status_code: Some(200),
        error_class: None,
        committed: true,
        latency_ms: 1_000,
        first_byte_ms: Some(100),
        input_tokens: Some(10),
        output_tokens: Some(5),
        cached_input_tokens: None,
        cache_write_input_tokens: None,
        cache_write_5m_input_tokens: None,
        cache_write_1h_input_tokens: None,
        audio_input_tokens: None,
        cached_audio_input_tokens: None,
        audio_output_tokens: None,
        image_input_tokens: None,
        cached_image_input_tokens: None,
        image_output_tokens: None,
        media_units: None,
        tool_calls: BTreeMap::new(),
        batch: false,
        usage_complete: true,
        unpriced: false,
        payload_captured: false,
        attempts: vec![Attempt {
            execution: None,
            guardrail_decisions: Vec::new(),
            routing: None,
            id: id(6),
            ordinal: 1,
            provider_id: id(5),
            provider_request_id: String::new(),
            upstream_model: "gpt-4o".to_owned(),
            started_at: started,
            completed_at: completed,
            status_code: Some(200),
            error_class: None,
            committed: true,
            latency_ms: 900,
            first_byte_ms: Some(90),
            usage: Some(AttemptUsage {
                quantities: UsageQuantities {
                    input_tokens: Some(10),
                    output_tokens: Some(5),
                    ..UsageQuantities::default()
                },
                evidence: UsageEvidence::ObservedComplete,
                deferred: false,
            }),
            input_estimate: None,
            model_family: String::new(),
        }],
    }
}

struct MockWriter {
    fail_first: AtomicUsize,
    written: Mutex<Vec<Vec<u8>>>,
}

impl MockWriter {
    fn new(fail_first: usize) -> Self {
        Self {
            fail_first: AtomicUsize::new(fail_first),
            written: Mutex::new(Vec::new()),
        }
    }

    fn count(&self) -> usize {
        self.written.lock().map_or(0, |guard| guard.len())
    }
}

impl StreamWriter for MockWriter {
    fn xadd<'a>(&'a self, _stream: &'a str, payload: &'a [u8]) -> WriteFuture<'a> {
        let data = payload.to_vec();
        Box::pin(async move {
            if self.fail_first.load(Ordering::SeqCst) > 0 {
                self.fail_first.fetch_sub(1, Ordering::SeqCst);
                return Err("transient stream failure".to_owned());
            }
            if let Ok(mut guard) = self.written.lock() {
                guard.push(data);
            }
            Ok(())
        })
    }

    fn xadd_batch<'a>(&'a self, _stream: &'a str, payloads: &'a [Vec<u8>]) -> WriteBatchFuture<'a> {
        let items = payloads.to_vec();
        Box::pin(async move {
            if self.fail_first.load(Ordering::SeqCst) > 0 {
                self.fail_first.fetch_sub(1, Ordering::SeqCst);
                return Err("transient batch failure".to_owned());
            }
            if let Ok(mut guard) = self.written.lock() {
                guard.extend(items.iter().cloned());
            }
            Ok(vec![Ok(()); items.len()])
        })
    }
}

#[tokio::test]
async fn delivery_batches_retries_counts_drops_and_drains_cleanly() -> TestResult {
    let counters = Arc::new(LossCounters::new());
    let delivery = Delivery::new(None, "gw-test", "us-east", 2, Some(Arc::clone(&counters)));
    // Closed delivery rejects emit with Closed and counts drop
    delivery.close_intake();
    assert!(matches!(
        delivery.emit(valid_event(1)),
        Err(DeliveryError::Closed)
    ));
    assert_eq!(delivery.snapshot().dropped, 1);

    // Bounded capacity overflow returns Full and counts drop
    let full_delivery = Delivery::new(None, "gw-full", "us-east", 1, None);
    full_delivery.emit(valid_event(10))?;
    assert!(matches!(
        full_delivery.emit(valid_event(11)),
        Err(DeliveryError::Full)
    ));
    assert_eq!(full_delivery.snapshot().dropped, 1);

    let writer = Arc::new(MockWriter::new(1));
    let delivery = Delivery::new(None, "gw-test", "us-east", 2, Some(Arc::clone(&counters)));
    let run = delivery
        .start(Arc::clone(&writer), "olp:request-metadata")
        .await?;
    delivery.emit(valid_event(2))?;
    delivery.emit(valid_event(3))?;
    run.drain(Duration::from_secs(2)).await?;

    let snap = delivery.snapshot();
    assert_eq!(snap.accepted, 2);
    assert_eq!(snap.persisted, 2);
    assert_eq!(snap.dropped, 0);
    assert_eq!(snap.abandoned, 0);
    assert!(snap.gracefully_drained());
    assert!(!snap.complete());
    assert_eq!(writer.count(), 2);
    Ok(())
}

#[test]
fn resp_protocol_parsers_handle_resp2_resp3_and_reject_anomalies() -> TestResult {
    assert_eq!(parse_stream_id("1760000000123-4")?, (1_760_000_000_123, 4));
    assert!(parse_stream_id("bad").is_err());
    assert!(parse_stream_id("123-").is_err());

    let read_reply = Value::Array(vec![Value::Array(vec![
        Value::BulkString(b"olp:request-metadata".to_vec()),
        Value::Array(vec![
            Value::Array(vec![
                Value::BulkString(b"1760000000000-0".to_vec()),
                Value::Array(vec![
                    Value::BulkString(b"event".to_vec()),
                    Value::BulkString(b"{\"version\":1}".to_vec()),
                ]),
            ]),
            Value::Array(vec![
                Value::BulkString(b"1760000000000-1".to_vec()),
                Value::Array(vec![
                    Value::BulkString(b"deleted_pending_id".to_vec()),
                    Value::BulkString(b"1759999999999-0".to_vec()),
                ]),
            ]),
        ]),
    ])]);
    let entries = parse_read_reply(&read_reply, "olp:request-metadata", 10)?;
    assert_eq!(entries.len(), 2);
    assert_eq!(
        entries[0].payload.as_deref(),
        Some(b"{\"version\":1}".as_slice())
    );
    assert_eq!(
        entries[1].deleted_pending_id.as_deref(),
        Some("1759999999999-0")
    );

    // Duplicate IDs rejected
    let dup_reply = Value::Array(vec![Value::Array(vec![
        Value::BulkString(b"s".to_vec()),
        Value::Array(vec![
            Value::Array(vec![
                Value::BulkString(b"100-0".to_vec()),
                Value::Array(vec![
                    Value::BulkString(b"event".to_vec()),
                    Value::BulkString(b"a".to_vec()),
                ]),
            ]),
            Value::Array(vec![
                Value::BulkString(b"100-0".to_vec()),
                Value::Array(vec![
                    Value::BulkString(b"event".to_vec()),
                    Value::BulkString(b"b".to_vec()),
                ]),
            ]),
        ]),
    ])]);
    assert!(parse_read_reply(&dup_reply, "s", 10).is_err());

    // AutoClaim reply
    let claim_reply = Value::Array(vec![
        Value::BulkString(b"0-0".to_vec()),
        Value::Array(vec![Value::Array(vec![
            Value::BulkString(b"1760000000000-2".to_vec()),
            Value::Array(vec![
                Value::BulkString(b"event".to_vec()),
                Value::BulkString(b"payload".to_vec()),
            ]),
        ])]),
        Value::Array(vec![Value::BulkString(b"1759000000000-0".to_vec())]),
    ]);
    let page = parse_auto_claim_reply(&claim_reply, 10)?;
    assert_eq!(page.next_start, "0-0");
    assert_eq!(page.entries.len(), 1);
    assert_eq!(page.deleted_ids, vec!["1759000000000-0"]);

    // Pending summary
    let pending_reply = Value::Array(vec![
        Value::Int(3),
        Value::BulkString(b"1760000000000-0".to_vec()),
        Value::BulkString(b"1760000005000-0".to_vec()),
        Value::Array(vec![]),
    ]);
    let summary = parse_pending_summary(&pending_reply)?;
    assert_eq!(summary.count, 3);
    assert_eq!(summary.oldest, Some(ts(0)));

    // Group progress (RESP3 Map)
    let group_reply = Value::Array(vec![Value::Map(vec![
        (
            Value::BulkString(b"name".to_vec()),
            Value::BulkString(b"olp:persistence".to_vec()),
        ),
        (
            Value::BulkString(b"last-delivered-id".to_vec()),
            Value::BulkString(b"1760000000000-5".to_vec()),
        ),
        (Value::BulkString(b"lag".to_vec()), Value::Int(7)),
    ])]);
    let prog =
        parse_group_progress(&group_reply, "olp:persistence")?.ok_or("missing group progress")?;
    assert_eq!(prog.lag(3), 7);
    Ok(())
}

#[test]
fn completeness_checkpoint_epochs_health_and_instance_naming() -> TestResult {
    let mut snap = Snapshot {
        process_epoch: "0198a8c0-0000-7000-8000-000000000001".to_owned(),
        region: "us-east".to_owned(),
        started_at: ts(0),
        accepted: 10,
        persisted: 8,
        dropped: 2,
        abandoned: 0,
        retrying: false,
        closed: false,
        unclean: false,
        first_loss_at: Some(ts(5)),
        last_loss_at: Some(ts(5)),
    };
    validate_checkpoint("gw-1", &snap, false)?;
    assert!(validate_checkpoint("gw-1", &snap, true).is_err());

    snap.persisted = 10;
    snap.closed = true;
    validate_checkpoint("gw-1", &snap, true)?;
    assert_eq!(loss_window_start(&snap, true, ts(1)), ts(5));
    assert_eq!(loss_window_start(&snap, false, ts(1)), ts(5));
    assert_eq!(loss_window_start(&snap, false, ts(10)), ts(10));
    snap.first_loss_at = None;
    assert_eq!(loss_window_start(&snap, true, ts(1)), ts(0));

    assert_eq!(classify_epoch_state(None, None, None), EpochState::Open);
    assert_eq!(
        classify_epoch_state(Some(ts(1)), None, None),
        EpochState::GracefullyClosed
    );
    assert_eq!(
        classify_epoch_state(None, Some(ts(1)), None),
        EpochState::Unresolved
    );
    assert_eq!(
        classify_epoch_state(None, Some(ts(1)), Some(ts(2))),
        EpochState::Acknowledged
    );

    let now = ts(100);
    assert_eq!(
        classify_consumer_status(0, 0, None, None, now)?.state,
        ConsumerState::Unknown
    );
    assert_eq!(
        classify_consumer_status(0, 0, None, Some(now - ChronoDuration::seconds(5)), now)?.state,
        ConsumerState::Healthy
    );
    assert_eq!(
        classify_consumer_status(
            2,
            0,
            Some(now - ChronoDuration::seconds(4)),
            Some(now - ChronoDuration::seconds(5)),
            now,
        )?
        .state,
        ConsumerState::Backlogged
    );
    assert_eq!(
        classify_consumer_status(0, 0, None, Some(now - ChronoDuration::seconds(30)), now)?.state,
        ConsumerState::Stale
    );

    let counters = LossCounters::new();
    counters.record(LossReport {
        reported_events: 5,
        reported_dropped: 3,
        reported_abandoned: 2,
        process_epoch_changed: true,
    });
    assert_eq!(counters.totals(), (5, 3, 2));

    assert_eq!(sanitize_host("API.Node-01!"), "api-node-01-");
    assert_eq!(sanitize_host(""), "");
    let epoch_id = uuid::Uuid::now_v7();
    assert!(process_name("Node-1", 42, epoch_id).starts_with("node-1-42-"));
    assert!(process_name("", 42, epoch_id).starts_with("olp-42-"));
    Ok(())
}

#[test]
fn ingest_unpriced_classification_fact_charge_sums_and_workflow_event_id() -> TestResult {
    let complete_pricing = AttemptPricing {
        complete: true,
        pricing_revision_id: Some("rev-1".to_owned()),
        ..AttemptPricing::default()
    };
    let no_price = AttemptPricing::default();
    let missing_comp = AttemptPricing {
        complete: false,
        pricing_revision_id: Some("rev-1".to_owned()),
        ..AttemptPricing::default()
    };

    assert_eq!(
        classify_unpriced("not_billable", UsageEvidence::UnobservedComplete, &no_price),
        UnpricedCause::CostKnown
    );
    assert_eq!(
        classify_unpriced(
            "billable",
            UsageEvidence::ObservedIncomplete,
            &complete_pricing
        ),
        UnpricedCause::IncompleteUsage
    );
    assert_eq!(
        classify_unpriced(
            "billable",
            UsageEvidence::ObservedComplete,
            &complete_pricing
        ),
        UnpricedCause::CostKnown
    );
    assert_eq!(
        classify_unpriced("billable", UsageEvidence::ObservedComplete, &no_price),
        UnpricedCause::NoApplicablePrice
    );
    assert_eq!(
        classify_unpriced("billable", UsageEvidence::ObservedComplete, &missing_comp),
        UnpricedCause::MissingPriceComponent
    );

    let delta = sum_fact_charges(
        ts(10),
        &[
            FactCharge {
                billable: true,
                cost: Some("0.10".to_owned()),
                charge: Some("0.15".to_owned()),
                cache_budget_cost: "0.02".to_owned(),
                cache_budget_charge: "0.03".to_owned(),
                unpriced: false,
                uncharged: false,
                budget_exempt: false,
            },
            FactCharge {
                billable: true,
                cost: Some("9.99".to_owned()),
                charge: Some("9.99".to_owned()),
                cache_budget_cost: "0".to_owned(),
                cache_budget_charge: "0".to_owned(),
                unpriced: true,
                uncharged: true,
                budget_exempt: true,
            },
            FactCharge {
                billable: true,
                cost: None,
                charge: None,
                cache_budget_cost: "0".to_owned(),
                cache_budget_charge: "0".to_owned(),
                unpriced: true,
                uncharged: true,
                budget_exempt: false,
            },
        ],
    )?;
    assert_eq!(delta.cost, "0.12");
    assert_eq!(delta.charge, "0.18");
    assert_eq!(delta.unpriced, 1);
    assert_eq!(delta.uncharged, 1);

    let id1 = workflow_event_id(
        "0198a8c0-0000-7000-8000-000000000099",
        "0198a8c0-0000-7000-8000-000000000100",
    )?;
    let id2 = workflow_event_id(
        "0198a8c0-0000-7000-8000-000000000099",
        "0198a8c0-0000-7000-8000-000000000100",
    )?;
    assert_eq!(id1, id2);
    assert_eq!(id1.to_string().len(), 36);
    Ok(())
}
