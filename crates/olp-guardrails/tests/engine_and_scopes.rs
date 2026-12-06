use std::collections::BTreeMap;
use std::sync::Arc;

use olp_guardrails::{
    Action, Attachment, Boundary, Compatibility, CompatibilityNote, Entry, Evaluation,
    ExternalSpec, FnEvaluator, GuardrailError, Masking, OnError, Outcome, Phase, PolicyRevision,
    Redaction, Registry, Revision, Role, Scope, Segment, Verdict, action_severity, applied,
    compile, input_provenance, parse_revision,
};
use serde_json::json;

fn kw_rev(id: &str, project_id: &str, words: &[&str], on_error: OnError) -> Revision {
    Revision {
        revision: 1,
        id: id.to_owned(),
        guardrail_id: id.to_owned(),
        project_id: project_id.to_owned(),
        name: id.to_owned(),
        kind: "builtin.keywords".to_owned(),
        configuration: json!({ "words": words }),
        timeout_ms: 1000,
        on_error,
    }
}

#[test]
fn additive_scope_order_and_project_isolation() {
    let mut reg = Registry::default();
    reg.project_organizations
        .insert("p".to_owned(), "o".to_owned());

    let scopes = [
        (Scope::ApiKey, "api-key", "k"),
        (Scope::Route, "route", "r"),
        (Scope::Project, "project", "p"),
        (Scope::Organization, "organization", "o"),
        (Scope::Installation, "installation", "installation"),
    ];
    for (scope, name, scope_id) in scopes {
        let rev = kw_rev(name, "p", &["private"], OnError::FailClosed);
        reg.definitions.insert(rev.id.clone(), rev);
        reg.policies.insert(
            name.to_owned(),
            PolicyRevision {
                id: name.to_owned(),
                policy_id: name.to_owned(),
                project_id: "p".to_owned(),
                name: name.to_owned(),
                revision: 1,
                entries: vec![Entry {
                    guardrail_id: name.to_owned(),
                    revision_id: name.to_owned(),
                    phase: Phase::Input,
                    action: Action::Block,
                    monitor: false,
                    mandatory: true,
                }],
            },
        );
        reg.attachments.push(Attachment {
            id: name.to_owned(),
            scope,
            scope_id: scope_id.to_owned(),
            policy_revision_id: name.to_owned(),
            order: 0,
        });
    }
    assert!(reg.validate().is_ok());

    let entries = reg
        .entries(&Boundary {
            project_id: "p".to_owned(),
            route_id: "r".to_owned(),
            toolset_id: String::new(),
            key_id: "k".to_owned(),
        })
        .expect("resolve entries");
    let ids: Vec<&str> = entries.iter().map(|e| e.guardrail_id.as_str()).collect();
    assert_eq!(
        ids,
        vec![
            "installation",
            "organization",
            "project",
            "route",
            "api-key"
        ]
    );
    assert!(entries.iter().all(|e| e.mandatory));

    let other = reg
        .entries(&Boundary {
            project_id: "other".to_owned(),
            ..Boundary::default()
        })
        .expect("other project");
    assert_eq!(other.len(), 1);
    assert_eq!(other[0].guardrail_id, "installation");

    let engines = reg
        .engines(&Boundary {
            project_id: "p".to_owned(),
            route_id: "r".to_owned(),
            ..Boundary::default()
        })
        .expect("compile engines");
    assert!(engines.contains_key(""));
    assert!(engines.contains_key("k"));
}

#[test]
fn toolset_boundary_runs_toolset_scope_and_skips_routes() {
    let mut reg = Registry::default();
    reg.project_organizations
        .insert("p".to_owned(), "o".to_owned());

    let mut attach = |name: &str, scope: Scope, scope_id: &str| {
        reg.definitions.insert(
            name.to_owned(),
            kw_rev(name, "p", &["private"], OnError::FailClosed),
        );
        reg.policies.insert(
            name.to_owned(),
            PolicyRevision {
                id: name.to_owned(),
                policy_id: name.to_owned(),
                project_id: "p".to_owned(),
                entries: vec![Entry {
                    guardrail_id: name.to_owned(),
                    revision_id: name.to_owned(),
                    phase: Phase::Input,
                    action: Action::Block,
                    monitor: false,
                    mandatory: true,
                }],
                ..PolicyRevision::default()
            },
        );
        reg.attachments.push(Attachment {
            id: name.to_owned(),
            scope,
            scope_id: scope_id.to_owned(),
            policy_revision_id: name.to_owned(),
            order: 0,
        });
    };
    attach("on-route", Scope::Route, "r");
    attach("on-project", Scope::Project, "p");
    attach("on-toolset", Scope::Toolset, "ts-1");
    attach("on-key", Scope::ApiKey, "k");
    assert!(reg.validate().is_ok());

    let tools = reg
        .entries(&Boundary {
            project_id: "p".to_owned(),
            toolset_id: "ts-1".to_owned(),
            key_id: "k".to_owned(),
            ..Boundary::default()
        })
        .expect("toolset entries");
    let got: Vec<&str> = tools.iter().map(|e| e.guardrail_id.as_str()).collect();
    assert_eq!(got, vec!["on-project", "on-toolset", "on-key"]);

    let routed = reg
        .entries(&Boundary {
            project_id: "p".to_owned(),
            route_id: "r".to_owned(),
            key_id: "k".to_owned(),
            ..Boundary::default()
        })
        .expect("route entries");
    assert!(routed.iter().all(|e| e.guardrail_id != "on-toolset"));
}

#[test]
fn staged_attachments_replace_only_matching_slot_immutably() {
    let kept = Attachment {
        id: "kept".to_owned(),
        scope: Scope::Route,
        scope_id: "r".to_owned(),
        policy_revision_id: "a".to_owned(),
        order: 1,
    };
    let replaced = Attachment {
        id: "replaced".to_owned(),
        scope: Scope::Route,
        scope_id: "r".to_owned(),
        policy_revision_id: "a".to_owned(),
        order: 0,
    };
    let other = Attachment {
        id: "other".to_owned(),
        scope: Scope::Route,
        scope_id: "s".to_owned(),
        policy_revision_id: "a".to_owned(),
        order: 0,
    };
    let published = Registry {
        attachments: vec![replaced.clone(), kept.clone(), other.clone()],
        ..Registry::default()
    };
    let staged = Attachment {
        id: "b".to_owned(),
        scope: Scope::Route,
        scope_id: "r".to_owned(),
        policy_revision_id: "b".to_owned(),
        order: 0,
    };
    let merged = published.with_staged(std::slice::from_ref(&staged));
    assert_eq!(
        merged.attachments,
        vec![kept.clone(), other.clone(), staged]
    );
    assert_eq!(published.attachments, vec![replaced, kept, other]);
}

#[test]
fn registry_rejects_over_16_pinned_plugins_and_cross_project_policies() {
    let mut reg = Registry::default();
    for i in 0..17 {
        let digest = format!("{i:064x}");
        let id = format!("plugin-{i}");
        reg.definitions.insert(
            id.clone(),
            Revision {
                revision: 1,
                id: id.clone(),
                guardrail_id: id,
                project_id: "p".to_owned(),
                name: "p".to_owned(),
                kind: "plugin".to_owned(),
                configuration: json!({"plugin_id": "guard", "plugin_version": digest}),
                timeout_ms: 1000,
                on_error: OnError::FailClosed,
            },
        );
    }
    assert!(reg.validate().is_err());

    let mut cross = Registry::default();
    cross.definitions.insert(
        "rev1".to_owned(),
        kw_rev("rev1", "proj-a", &["bad"], OnError::FailClosed),
    );
    cross.policies.insert(
        "pol1".to_owned(),
        PolicyRevision {
            id: "pol1".to_owned(),
            policy_id: "pol1".to_owned(),
            project_id: "proj-b".to_owned(),
            entries: vec![Entry {
                guardrail_id: "rev1".to_owned(),
                revision_id: "rev1".to_owned(),
                phase: Phase::Input,
                action: Action::Block,
                monitor: false,
                mandatory: false,
            }],
            ..PolicyRevision::default()
        },
    );
    assert!(cross.validate().is_err());
}

#[tokio::test]
async fn action_precedence_fail_open_fail_closed_and_masking_roundtrip() {
    assert!(action_severity(Action::Block, false) > action_severity(Action::Mask, false));
    assert_eq!(
        action_severity(Action::Mask, false),
        action_severity(Action::Redact, false)
    );
    assert!(action_severity(Action::Redact, false) > action_severity(Action::Annotate, false));
    assert!(action_severity(Action::Annotate, false) > action_severity(Action::Block, true));

    let mut defs = BTreeMap::new();
    defs.insert(
        "ann".to_owned(),
        kw_rev("ann", "p", &["secret"], OnError::FailClosed),
    );
    defs.insert(
        "mask".to_owned(),
        kw_rev("mask", "p", &["secret"], OnError::FailClosed),
    );
    defs.insert(
        "block".to_owned(),
        kw_rev("block", "p", &["forbidden"], OnError::FailClosed),
    );
    let entries = vec![
        Entry {
            guardrail_id: "ann".to_owned(),
            revision_id: "ann".to_owned(),
            phase: Phase::Input,
            action: Action::Annotate,
            monitor: false,
            mandatory: false,
        },
        Entry {
            guardrail_id: "mask".to_owned(),
            revision_id: "mask".to_owned(),
            phase: Phase::Input,
            action: Action::Mask,
            monitor: false,
            mandatory: false,
        },
        Entry {
            guardrail_id: "block".to_owned(),
            revision_id: "block".to_owned(),
            phase: Phase::Input,
            action: Action::Block,
            monitor: false,
            mandatory: false,
        },
    ];
    let engine = compile(&entries, &defs)
        .expect("compile")
        .expect("non-empty");
    let masks = Masking::new();

    let (res, err) = engine
        .evaluate(
            &Evaluation::new(Phase::Input, vec![Segment::text("s1", "my secret value")]),
            Some(&masks),
        )
        .await;
    assert!(err.is_none());
    assert!(res.changed);
    assert_eq!(res.decisions.len(), 3);
    assert_eq!(res.decisions[0].outcome, Outcome::Annotated);
    assert_eq!(res.decisions[1].outcome, Outcome::Masked);
    assert_eq!(res.decisions[2].outcome, Outcome::Passed);
    assert!(!res.segments[0].text.contains("secret"));
    assert_eq!(
        res.segments[0].restore(Some(&masks)).text,
        "my secret value"
    );

    let (blocked_res, blocked_err) = engine
        .evaluate(
            &Evaluation::new(
                Phase::Input,
                vec![Segment::text("s1", "my secret and forbidden")],
            ),
            Some(&masks),
        )
        .await;
    assert_eq!(blocked_err, Some(GuardrailError::Blocked));
    assert_eq!(blocked_res.decisions[2].outcome, Outcome::Blocked);
}

#[test]
fn masking_restores_in_single_pass_and_handles_incremental_placeholders() {
    let m = Masking::new();
    let p1 = m.placeholder("alice@example.com").expect("p1");
    assert_eq!(
        m.restore(&format!("send to {p1}")),
        "send to alice@example.com"
    );
    let p2 = m.placeholder("bob@example.com").expect("p2");
    assert_eq!(
        m.restore(&format!("{p1} and {p2}")),
        "alice@example.com and bob@example.com"
    );
    let p3 = m.placeholder(&p1).expect("nested placeholder");
    assert_eq!(m.restore(&p3), p1);
}

fn compression_test_engine() -> olp_guardrails::Engine {
    let mut defs = BTreeMap::new();
    defs.insert(
        "redact".to_owned(),
        kw_rev("redact", "p", &["private"], OnError::FailClosed),
    );
    for (id, kind, cfg) in [
        (
            "first",
            "headroom",
            json!({"endpoint": "https://guardrail.example/scan", "credential_ref": "c", "content_egress": true}),
        ),
        (
            "second",
            "compresr",
            json!({"endpoint": "https://guardrail.example/scan", "credential_ref": "c", "content_egress": true, "parameters": {"query": "task"}}),
        ),
    ] {
        defs.insert(
            id.to_owned(),
            Revision {
                revision: 1,
                id: id.to_owned(),
                guardrail_id: id.to_owned(),
                project_id: "p".to_owned(),
                name: id.to_owned(),
                kind: kind.to_owned(),
                configuration: cfg,
                timeout_ms: 1000,
                on_error: OnError::FailClosed,
            },
        );
    }
    let entries: Vec<Entry> = ["redact", "first", "second"]
        .into_iter()
        .map(|id| Entry {
            guardrail_id: id.to_owned(),
            revision_id: id.to_owned(),
            phase: Phase::Input,
            action: Action::Redact,
            monitor: false,
            mandatory: false,
        })
        .collect();
    let eval_fn: Arc<dyn olp_guardrails::Evaluator> = Arc::new(FnEvaluator(
        |rev: &Revision, _spec: &ExternalSpec, eval: &Evaluation| {
            let id = rev.id.clone();
            let segments = eval.segments.clone();
            Box::pin(async move {
                for s in &segments {
                    assert_ne!(s.id, "recovered");
                    assert!(!s.text.contains("private"));
                }
                let Some(seg) = segments.iter().find(|s| s.id == id) else {
                    return Ok(Verdict::pass());
                };
                Ok(Verdict::redacting(
                    vec![Redaction {
                        segment: seg.id.clone(),
                        start: 0,
                        end: seg.text.len(),
                        replacement: format!("{id} summary"),
                    }],
                    ["compresr.compression"],
                ))
            })
        },
    ));
    let Ok(Some(engine)) = compile(&entries, &defs) else {
        panic!("compile compression engine");
    };
    engine.bind(&eval_fn)
}

#[tokio::test]
async fn compression_workflow_recovery_respects_redaction_and_exemptions() {
    let engine = compression_test_engine();
    assert!(engine.has_compression());

    let segments = vec![
        Segment::text("first", "first private details").with_role(Role::User),
        Segment::tool_result("recovered", "", "recovered private details")
            .with_tool_call_id("recover-call"),
        Segment::text("second", "second private details").with_role(Role::User),
    ];
    let mut req = Evaluation::new(Phase::Input, segments.clone());
    req.compression_exempt_ids = vec!["recovered".to_owned()];
    req.workflow_recovery = true;

    let (res, err) = engine.evaluate(&req, None).await;
    assert!(err.is_none());
    assert!(res.changed);
    assert_eq!(res.segments[0].text, "first summary\n[recovery id: 0]");
    assert_eq!(res.segments[1].text, "recovered [REDACTED] details");
    assert_eq!(res.segments[2].text, "second summary\n[recovery id: 1]");
    assert_eq!(res.recovery.len(), 2);
    assert_eq!(res.recovery[0].text, "first [REDACTED] details");
    assert_eq!(res.recovery[1].text, "second [REDACTED] details");

    let serialized = serde_json::to_string(&applied(res, None)).expect("serialize");
    assert!(!serialized.contains("recover-call"));
    assert!(!serialized.contains("first [REDACTED] details"));

    let prov = input_provenance(&segments);
    assert_eq!(prov.len(), 1);
    assert_eq!(prov[0].id, "input_recovered");
}

#[tokio::test]
async fn typesafe_policies_preview_and_parallel_execution() {
    let mut defs = BTreeMap::new();
    defs.insert(
        "ts".to_owned(),
        Revision {
            revision: 1,
            id: "ts".to_owned(),
            guardrail_id: "ts".to_owned(),
            project_id: "p".to_owned(),
            name: "ts".to_owned(),
            kind: "typesafe".to_owned(),
            configuration: json!({"route": "relevance-route"}),
            timeout_ms: 1000,
            on_error: OnError::FailOpen,
        },
    );
    defs.insert(
        "par".to_owned(),
        kw_rev("par", "p", &["blocked"], OnError::FailClosed),
    );
    let entries = vec![
        Entry {
            guardrail_id: "ts".to_owned(),
            revision_id: "ts".to_owned(),
            phase: Phase::Input,
            action: Action::Block,
            monitor: false,
            mandatory: false,
        },
        Entry {
            guardrail_id: "par".to_owned(),
            revision_id: "par".to_owned(),
            phase: Phase::InputParallel,
            action: Action::Block,
            monitor: false,
            mandatory: false,
        },
    ];
    let engine = Arc::new(compile(&entries, &defs).expect("compile").expect("engine"));
    assert_eq!(engine.typesafe_policies().len(), 1);
    assert!(!engine.only_typesafe());
    assert!(engine.without_model_guardrails().is_some());
    assert!(engine.validate_route(true, 1000).is_ok());
    assert!(engine.validate_route(true, 500).is_err());

    let handle = engine.spawn_parallel(Evaluation::new(
        Phase::InputParallel,
        vec![Segment::text("s", "blocked word")],
    ));
    let (res, err) = handle.await.expect("join");
    assert_eq!(err, Some(GuardrailError::Blocked));
    assert_eq!(res.decisions[0].outcome, Outcome::Blocked);

    let ts_only = compile(&entries[..1], &defs).expect("compile").expect("ts");
    assert!(ts_only.only_typesafe());
    assert!(ts_only.without_model_guardrails().is_none());
    let notes = ts_only.preview(
        &Compatibility {
            uninspected: true,
            typesafe_input: true,
            ..Compatibility::default()
        },
        |_| true,
    );
    assert_eq!(notes.len(), 1);
    assert_eq!(notes[0].notes.len(), 0);

    let strict_notes = ts_only.preview(
        &Compatibility {
            uninspected: true,
            typesafe_input: false,
            ..Compatibility::default()
        },
        |_| true,
    );
    assert_eq!(
        strict_notes[0].notes,
        vec![CompatibilityNote::SurfaceUninspected]
    );

    assert!(
        parse_revision(&Revision {
            revision: 1,
            id: "bad".to_owned(),
            guardrail_id: "bad".to_owned(),
            project_id: "p".to_owned(),
            name: "bad".to_owned(),
            kind: "typesafe".to_owned(),
            configuration: json!({"route": "bad route"}),
            timeout_ms: 1000,
            on_error: OnError::FailClosed,
        })
        .is_err()
    );
}
