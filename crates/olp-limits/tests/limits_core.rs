use std::sync::Arc;

use chrono::{Duration as ChronoDuration, TimeZone, Utc};
use olp_limits::debits::{
    Affinity, Intent, Kind, intent_digest, normalized_owners, resolution_digest,
};
use olp_limits::ledger::reconcile::{
    COST_RECONCILIATION_LOCK_ID, SnapshotInstaller, lock_id, reconcile_snapshots,
};
use olp_limits::scripts::BoxFuture;
use olp_limits::{
    Basis, CostBudget, Installed, LimitsError, Owner, OwnerKind, Snapshot, Windows, WorkflowBounds,
    aggregate_budget_id, aggregate_budget_lookup, amount_equal, attribution_budget_id,
    budget_group_lookup, connection_lookup, end_user_key_id, end_user_lookup, end_user_project_id,
    hyphenated_uuid, key_route_budget_id, max_decimal_amount, min_workflow_cost,
    min_workflow_integer, parse_workflow_bounds, resolve_workflow_bounds, route_lookup,
    shared_quota_lookup, shared_quota_member, simple_uuid, slot_lookup, valid_budget_boundary,
    valid_cost_limit, valid_decimal, valid_lookup, within_bound,
};

#[test]
fn owner_uuids_and_lookups_match_go_reference_vectors() {
    assert_eq!(
        aggregate_budget_id("project", "p1"),
        "0a08cfe0-bae4-568e-b3b3-142524326c63"
    );
    assert_eq!(
        key_route_budget_id("k1", "r1"),
        "9b5bc0ea-04d5-5182-aec8-92915e622d14"
    );
    assert_eq!(
        attribution_budget_id("p1", "env", "prod"),
        "28717393-7f5e-540c-b382-8e2cab970e7c"
    );
    assert_eq!(
        end_user_key_id("k1", "deadbeef"),
        "9503d87c-e5a5-509c-ab1c-a6f2ed194036"
    );
    assert_eq!(
        end_user_project_id("p1", "deadbeef"),
        "ac4aa986-34f4-5328-b398-ad87ea669ade"
    );
    assert_eq!(
        shared_quota_member("prov1", "gpt-4"),
        "d00f9ada93df54e9a2312ca996f35b13"
    );

    let upper = "0192CF87-D4AB-7F2E-A8B1-C2D3E4F50607";
    let simple = "0192cf87d4ab7f2ea8b1c2d3e4f50607";
    assert_eq!(simple_uuid(upper), simple);
    assert_eq!(
        hyphenated_uuid(upper),
        "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
    );
    assert_eq!(connection_lookup(upper), format!("pc_{simple}"));
    assert_eq!(slot_lookup(upper), format!("ps_{simple}"));
    assert_eq!(budget_group_lookup(upper), format!("bg_{simple}"));
    assert_eq!(route_lookup(upper), format!("rt_{simple}"));
    assert_eq!(aggregate_budget_lookup(upper), format!("ab_{simple}"));
    assert_eq!(end_user_lookup(upper), format!("eu_{simple}"));
    assert_eq!(shared_quota_lookup(upper), format!("sg_{simple}"));
}

#[test]
fn workflow_bounds_validate_and_resolve_most_restrictive() {
    assert!(WorkflowBounds::default().is_valid());
    let valid_min = WorkflowBounds {
        max_iterations: Some(1),
        max_tool_calls: Some(0),
        max_duration_seconds: Some(1),
        max_concurrent_runs: Some(1),
        max_run_cost: Some("0.00".to_owned()),
    };
    assert!(valid_min.is_valid());

    let valid_max = WorkflowBounds {
        max_iterations: Some(32),
        max_tool_calls: Some(128),
        max_duration_seconds: Some(600),
        max_concurrent_runs: Some(i64::from(i32::MAX)),
        max_run_cost: Some("12.50".to_owned()),
    };
    assert!(valid_max.is_valid());

    let invalid_cases = [
        WorkflowBounds {
            max_iterations: Some(0),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_iterations: Some(33),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_tool_calls: Some(-1),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_tool_calls: Some(129),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_duration_seconds: Some(0),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_duration_seconds: Some(601),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_concurrent_runs: Some(0),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_concurrent_runs: Some(i64::from(i32::MAX) + 1),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_run_cost: Some("-1".to_owned()),
            ..WorkflowBounds::default()
        },
        WorkflowBounds {
            max_run_cost: Some("0.0000000000000".to_owned()),
            ..WorkflowBounds::default()
        },
    ];
    for case in &invalid_cases {
        assert!(
            !case.is_valid(),
            "expected invalid workflow bounds: {case:?}"
        );
    }
}

#[test]
fn workflow_bounds_parse_strictly_and_resolve_most_restrictive() {
    assert!(parse_workflow_bounds(b"").is_some());
    assert!(parse_workflow_bounds(b"null").is_none());
    assert!(parse_workflow_bounds(br#"{"max_iterations":4} {"max_iterations":8}"#).is_none());
    assert!(parse_workflow_bounds(br#"{"unknown":1}"#).is_none());
    let parsed = parse_workflow_bounds(br#"{"max_iterations":4,"max_run_cost":"1.25"}"#);
    assert_eq!(
        parsed,
        Some(WorkflowBounds {
            max_iterations: Some(4),
            max_run_cost: Some("1.25".to_owned()),
            ..WorkflowBounds::default()
        })
    );

    assert_eq!(min_workflow_integer(8, &[None, None]), 8);
    assert_eq!(
        min_workflow_integer(8, &[None, Some(12), Some(3), Some(5)]),
        3
    );
    assert_eq!(min_workflow_cost(&[None, None]), None);
    assert_eq!(
        min_workflow_cost(&[None, Some("10.00"), Some("9.9"), Some("0.25")]),
        Some("0.25".to_owned())
    );
    assert_eq!(
        min_workflow_cost(&[Some("0"), Some("0.01")]),
        Some("0".to_owned())
    );

    let resolved = resolve_workflow_bounds(
        Some(&WorkflowBounds {
            max_iterations: Some(10),
            max_run_cost: Some("5.00".to_owned()),
            ..WorkflowBounds::default()
        }),
        Some(&WorkflowBounds {
            max_tool_calls: Some(12),
            max_concurrent_runs: Some(4),
            ..WorkflowBounds::default()
        }),
        Some(&WorkflowBounds {
            max_iterations: Some(6),
            max_run_cost: Some("2.50".to_owned()),
            ..WorkflowBounds::default()
        }),
        None,
    );
    assert_eq!(resolved.max_iterations, Some(6));
    assert_eq!(resolved.max_tool_calls, Some(12));
    assert_eq!(resolved.max_duration_seconds, Some(120));
    assert_eq!(resolved.max_concurrent_runs, Some(4));
    assert_eq!(resolved.max_run_cost.as_deref(), Some("2.50"));
}

#[test]
fn decimal_amount_and_cost_validation_rules() {
    for (raw, wf_ok, budget_ok) in [
        ("0", true, false),
        ("000.000", true, false),
        ("0.000000000001", true, true),
        ("123456789012.123456789012", true, true),
        ("1234567890123", false, false),
        ("0.0000000000001", false, false),
        ("", false, false),
        ("1.", false, false),
        (".1", false, false),
        ("-1", false, false),
        (" 1", false, false),
        ("1e1", false, false),
    ] {
        let wf = WorkflowBounds {
            max_run_cost: Some(raw.to_owned()),
            ..WorkflowBounds::default()
        };
        assert_eq!(wf.is_valid(), wf_ok, "workflow amount {raw:?}");
        assert_eq!(valid_cost_limit(raw), budget_ok, "budget amount {raw:?}");
    }

    assert!(valid_decimal("0"));
    assert!(valid_decimal("1234567890123456.123456789012"));
    assert!(!valid_decimal("1.1234567890123"));
    assert!(within_bound("10.00", "4.25", "5.75"));
    assert!(!within_bound("10.00", "4.25", "5.76"));
    assert!(amount_equal("1.500", "1.5"));
    assert!(!amount_equal("1.50", "1.51"));
    assert_eq!(max_decimal_amount("0.50", "0.25"), "0.50");
    assert_eq!(max_decimal_amount("0.25", "0.75"), "0.75");
    assert!(valid_lookup("lookup_one_abc"));
    assert!(!valid_lookup("short"));
    assert!(!valid_lookup("bad-dash-123"));
    assert!(valid_budget_boundary("api_key"));
    assert!(valid_budget_boundary("attribution"));
    assert!(!valid_budget_boundary("unknown"));

    let owner = Owner::new(
        "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607",
        OwnerKind::Key,
        Basis::Charge,
    );
    assert!(CostBudget::new(owner.clone(), None, None, None, String::new()).is_none());
    let budget = CostBudget::new(owner, Some("10.00".to_owned()), None, None, String::new());
    assert!(budget.as_ref().is_some_and(|b| b.validate().is_ok()));
}

#[test]
fn debit_intent_and_owner_normalization_invariants() {
    let key_id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607";
    let group_id = "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50609";
    let owners = [
        Owner::new(group_id, OwnerKind::Group, Basis::Cost),
        Owner::new(key_id, OwnerKind::Key, Basis::Charge),
    ];
    let normalized = match normalized_owners(&owners) {
        Ok(list) => list,
        Err(err) => panic!("normalized_owners failed: {err}"),
    };
    assert_eq!(normalized.len(), 4);
    assert_eq!(normalized[0].id, key_id);
    assert_eq!(normalized[0].basis, Basis::Charge);
    assert_eq!(normalized[1].id, key_id);
    assert_eq!(normalized[1].basis, Basis::Cost);
    assert_eq!(normalized[2].id, group_id);
    assert_eq!(normalized[2].basis, Basis::Charge);
    assert_eq!(normalized[3].id, group_id);
    assert_eq!(normalized[3].basis, Basis::Cost);

    let conflicting = [
        Owner::new(key_id, OwnerKind::Key, Basis::Cost),
        Owner::new(key_id, OwnerKind::Group, Basis::Charge),
    ];
    assert!(matches!(
        normalized_owners(&conflicting),
        Err(LimitsError::Conflict)
    ));

    let dup_pair = [
        Owner::new(key_id, OwnerKind::Key, Basis::Cost),
        Owner::new(key_id, OwnerKind::Key, Basis::Cost),
    ];
    assert!(matches!(
        normalized_owners(&dup_pair),
        Err(LimitsError::Conflict)
    ));

    let intent = Intent {
        id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601".to_owned(),
        api_key_id: key_id.to_owned(),
        project_id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602".to_owned(),
        run_id: String::new(),
        step_id: String::new(),
        kind: Kind::Tool,
        claim_id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603".to_owned(),
        affinity: Affinity {
            release_id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50604".to_owned(),
            revision_id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50605".to_owned(),
            ..Affinity::default()
        },
        currency: "USD".to_owned(),
        cost_bound: "1.50".to_owned(),
        charge_bound: "2.00".to_owned(),
        prepared_until: Utc::now() + ChronoDuration::seconds(30),
    };
    assert!(intent.validate().is_ok());
    let d1 = intent_digest(&intent, &normalized);
    let d2 = intent_digest(&intent, &normalized);
    assert_eq!(d1.ok(), d2.ok());

    let mut invalid_priced = intent;
    invalid_priced.project_id.clear();
    assert!(matches!(
        invalid_priced.validate(),
        Err(LimitsError::Conflict)
    ));

    let a = vec![0xaa; 32];
    let b = vec![0xbb; 32];
    let r1 = resolution_digest(&[a.clone(), b.clone()]);
    let r2 = resolution_digest(&[b, a.clone()]);
    assert_eq!(r1.ok(), r2.ok());
    assert!(matches!(
        resolution_digest(&[a.clone(), a]),
        Err(LimitsError::Conflict)
    ));
}

struct StubInstaller {
    answers: Vec<Result<Installed, LimitsError>>,
}

impl SnapshotInstaller for StubInstaller {
    fn install_snapshot_batch<'a>(
        &'a self,
        _snapshots: &'a [Snapshot],
    ) -> BoxFuture<'a, Vec<Result<Installed, LimitsError>>> {
        Box::pin(async move {
            self.answers
                .iter()
                .map(|r| match r {
                    Ok(v) => Ok(*v),
                    Err(_) => Err(LimitsError::UnexpectedResponse),
                })
                .collect()
        })
    }
}

#[tokio::test]
async fn ledger_lock_ids_and_reconcile_report_counting() {
    assert_eq!(lock_id(""), COST_RECONCILIATION_LOCK_ID);
    assert_ne!(lock_id("us-east-1"), COST_RECONCILIATION_LOCK_ID);
    assert_ne!(lock_id("us-east-1"), lock_id("eu-west-1"));
    assert_eq!(lock_id("us-east-1"), lock_id("us-east-1"));

    let day = Utc
        .with_ymd_and_hms(2026, 3, 1, 0, 0, 0)
        .single()
        .unwrap_or(Utc::now());
    let windows = Windows {
        daily_id: 1,
        daily_start: day,
        daily_end: day + ChronoDuration::days(1),
        weekly_id: 1,
        weekly_start: day,
        weekly_end: day + ChronoDuration::days(7),
        monthly_id: 2,
        monthly_start: day,
        monthly_end: day + ChronoDuration::days(31),
    };
    let make_snap = |basis| Snapshot {
        owner_id: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607".to_owned(),
        basis,
        windows: windows.clone(),
        daily_accrued: "0.5".to_owned(),
        weekly_accrued: "0.5".to_owned(),
        monthly_accrued: "1.0".to_owned(),
        unpriced_attempts: 0,
        request_id: String::new(),
    };
    let snaps = vec![make_snap(Basis::Cost), make_snap(Basis::Charge)];
    let installer = Arc::new(StubInstaller {
        answers: vec![
            Ok(Installed {
                daily: true,
                monthly: false,
            }),
            Ok(Installed {
                daily: true,
                monthly: true,
            }),
        ],
    });
    let report = match reconcile_snapshots(installer.as_ref(), &snaps).await {
        Ok(r) => r,
        Err(err) => panic!("reconcile_snapshots failed: {err}"),
    };
    assert!(report.lock_acquired);
    assert_eq!(report.keys_reconciled, 1);
    assert_eq!(report.daily_windows_reconciled, 1);
    assert_eq!(report.monthly_windows_reconciled, 0);
}
