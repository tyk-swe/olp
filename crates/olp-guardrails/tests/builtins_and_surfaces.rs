use std::collections::BTreeMap;

use olp_domain::oif::{Limits, parse_json_str};
use olp_guardrails::{
    Action, Entry, Evaluation, GuardrailError, ModelRule, OnError, Phase, Revision, Segment,
    SegmentKind, SemanticRule, compile, model_verdict, native_surface, parse_revision,
    rename_credentials, semantic_inputs, semantic_verdict, tool_json_surface,
};
use serde_json::json;

fn single_engine(
    kind: &str,
    cfg: serde_json::Value,
    phase: Phase,
    action: Action,
) -> olp_guardrails::Engine {
    let rev = Revision {
        revision: 1,
        id: "rev".to_owned(),
        guardrail_id: "guard".to_owned(),
        project_id: "proj".to_owned(),
        name: "guard".to_owned(),
        kind: kind.to_owned(),
        configuration: cfg,
        timeout_ms: 1000,
        on_error: OnError::FailClosed,
    };
    let mut defs = BTreeMap::new();
    defs.insert(rev.id.clone(), rev);
    let Ok(Some(engine)) = compile(
        &[Entry {
            guardrail_id: "guard".to_owned(),
            revision_id: "rev".to_owned(),
            phase,
            action,
            monitor: false,
            mandatory: false,
        }],
        &defs,
    ) else {
        panic!("failed to compile single engine");
    };
    engine
}

fn github_fixture(entropy: &str) -> String {
    let alphabet = b"0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz";
    let mut crc = 0xffff_ffffu32;
    for &byte in entropy.as_bytes() {
        crc ^= u32::from(byte);
        for _ in 0..8 {
            let mask = (crc & 1).wrapping_neg();
            crc = (crc >> 1) ^ (0xedb8_8320u32 & mask);
        }
    }
    let mut n = !crc;
    let mut checksum = [b'0'; 6];
    for slot in checksum.iter_mut().rev() {
        *slot = alphabet[(n % 62) as usize];
        n /= 62;
    }
    let Ok(suffix) = std::str::from_utf8(&checksum) else {
        panic!("ascii checksum");
    };
    format!("ghp_{entropy}{suffix}")
}

#[tokio::test]
async fn pii_detector_corpus() {
    let cases = [
        (
            "pii.email",
            "メール alice@example.com",
            "alice at example dot com",
        ),
        ("pii.phone", "+44 20 7946 0958", "12345"),
        (
            "pii.payment_card",
            "4111 1111 1111 1111",
            "4111 1111 1111 1112",
        ),
        (
            "pii.iban",
            "GB82 WEST 1234 5698 7654 32 EXTRA",
            "GB83 WEST 1234 5698 7654 32",
        ),
        ("pii.us_ssn", "123-45-6789", "000-45-6789"),
        ("pii.ip_address", "2001:db8::1", "999.999.999.999"),
    ];
    for (category, positive, negative) in cases {
        let engine = single_engine(
            "builtin.pii",
            json!({"categories": [category]}),
            Phase::Input,
            Action::Block,
        );
        let (_, pos_err) = engine
            .evaluate(
                &Evaluation::new(Phase::Input, vec![Segment::text("t", positive)]),
                None,
            )
            .await;
        assert_eq!(pos_err, Some(GuardrailError::Blocked), "missed {category}");
        let (_, neg_err) = engine
            .evaluate(
                &Evaluation::new(Phase::Input, vec![Segment::text("t", negative)]),
                None,
            )
            .await;
        assert!(neg_err.is_none(), "false positive {category}");
    }
}

#[tokio::test]
async fn secret_detector_corpus() {
    let cases = [
        (
            "secret.private_key",
            "-----BEGIN PRIVATE KEY-----\nABC\n-----END PRIVATE KEY-----".to_owned(),
            "-----BEGIN PUBLIC KEY-----ABC-----END PUBLIC KEY-----",
        ),
        (
            "secret.jwt",
            "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl".to_owned(),
            "eyJbroken.notjson.signature",
        ),
        (
            "secret.aws_access_key",
            "AKIAIOSFODNN7EXAMPLE".to_owned(),
            "AKIAshort",
        ),
        (
            "secret.google_cloud",
            format!("AIza{}", "a".repeat(35)),
            "AIza123",
        ),
        (
            "secret.azure",
            format!("AccountKey={}==", "a".repeat(86)),
            "AccountKey=abc",
        ),
        (
            "secret.azure",
            "SharedAcce\u{017f}sSignature token".to_owned(),
            "SharedNothing",
        ),
        (
            "secret.github",
            github_fixture(&"a".repeat(30)),
            "ghp_short",
        ),
        (
            "secret.gitlab",
            format!("glpat-{}", "x".repeat(20)),
            "glpat-short",
        ),
        (
            "secret.slack",
            format!("xoxb-{}", "x".repeat(30)),
            "xoxb-short",
        ),
        (
            "secret.stripe",
            format!("sk_live_{}", "a".repeat(24)),
            "pk_live_public",
        ),
        (
            "secret.openai",
            format!("sk-proj-{}", "a".repeat(40)),
            "sk-short",
        ),
        (
            "secret.anthropic",
            format!("sk-ant-api03-{}", "a".repeat(40)),
            "sk-ant-short",
        ),
    ];
    for (category, positive, negative) in cases {
        let engine = single_engine(
            "builtin.secrets",
            json!({"categories": [category]}),
            Phase::Input,
            Action::Block,
        );
        let (_, pos_err) = engine
            .evaluate(
                &Evaluation::new(Phase::Input, vec![Segment::text("t", positive)]),
                None,
            )
            .await;
        assert_eq!(pos_err, Some(GuardrailError::Blocked), "missed {category}");
        let (_, neg_err) = engine
            .evaluate(
                &Evaluation::new(Phase::Input, vec![Segment::text("t", negative)]),
                None,
            )
            .await;
        assert!(neg_err.is_none(), "false positive {category}");
    }
}

#[tokio::test]
async fn regex_bounds_redaction_and_unicode_keywords() {
    for (id, valid) in [
        ("rule", true),
        ("Rule_1-example", true),
        ("1rule", false),
        ("rule.name", false),
        ("", false),
    ] {
        let res = parse_revision(&Revision {
            revision: 1,
            id: "r".to_owned(),
            guardrail_id: "g".to_owned(),
            project_id: "p".to_owned(),
            name: "g".to_owned(),
            kind: "builtin.regex".to_owned(),
            configuration: json!({"rules": [{"id": id, "pattern": "sample"}]}),
            timeout_ms: 100,
            on_error: OnError::FailClosed,
        });
        assert_eq!(res.is_ok(), valid, "id={id}");
    }

    let engine = single_engine(
        "builtin.regex",
        json!({"rules": [{"id": "tok", "pattern": "TOK-[0-9]{4}", "replacement": "[TOK]"}]}),
        Phase::Input,
        Action::Redact,
    );
    let (res, err) = engine
        .evaluate(
            &Evaluation::new(Phase::Input, vec![Segment::text("s", "key TOK-1234 ok")]),
            None,
        )
        .await;
    assert!(err.is_none());
    assert_eq!(res.segments[0].text, "key [TOK] ok");

    let kw = single_engine(
        "builtin.keywords",
        json!({"words": ["straße", "SECRET"]}),
        Phase::Input,
        Action::Redact,
    );
    let (res, err) = kw
        .evaluate(
            &Evaluation::new(
                Phase::Input,
                vec![Segment::text("s", "STRASSE and secret!")],
            ),
            None,
        )
        .await;
    assert!(err.is_none());
    assert_eq!(res.segments[0].text, "[REDACTED] and [REDACTED]!");
}

#[tokio::test]
async fn code_execution_boundaries_and_redaction() {
    let cases = [
        (
            json!({}),
            Phase::Input,
            "Run this code:\n```py\nprint(1)\n```",
            true,
        ),
        (
            json!({}),
            Phase::Input,
            "Explain:\n```py\nprint(1)\n```",
            false,
        ),
        (json!({}), Phase::Input, "Execute this program", true),
        (json!({}), Phase::Output, "```python\nprint(1)\n```", true),
        (
            json!({}),
            Phase::Output,
            "```c++\\nint main() {}\\n```",
            true,
        ),
        (
            json!({"blocked_languages": ["python"]}),
            Phase::Output,
            "```py\nprint(1)\n```",
            true,
        ),
        (
            json!({"blocked_languages": ["python"]}),
            Phase::Output,
            "```js\n1+1\n```",
            false,
        ),
        (
            json!({"confidence_threshold": 0.8}),
            Phase::Output,
            "```text\nhello\n```",
            false,
        ),
        (
            json!({"detect_execution_intent": false}),
            Phase::Input,
            "Explain:\n```py\nprint(1)\n```",
            true,
        ),
    ];
    for (cfg, phase, text, blocked) in cases {
        let engine = single_engine("builtin.code_execution", cfg, phase, Action::Block);
        let (_, err) = engine
            .evaluate(
                &Evaluation::new(phase, vec![Segment::text("s", text)]),
                None,
            )
            .await;
        assert_eq!(err == Some(GuardrailError::Blocked), blocked, "text={text}");
    }

    let redact = single_engine(
        "builtin.code_execution",
        json!({}),
        Phase::Output,
        Action::Redact,
    );
    let input = "é\n```c++\\nfirst\\n```\nmiddle\n```python\nsecond\n```\n終";
    let (res, err) = redact
        .evaluate(
            &Evaluation::new(Phase::Output, vec![Segment::text("s", input)]),
            None,
        )
        .await;
    assert!(err.is_none());
    assert_eq!(
        res.segments[0].text,
        "é\n[CODE BLOCKED]\nmiddle\n[CODE BLOCKED]\n終"
    );
}

#[tokio::test]
async fn schema_tools_and_tool_permission_detectors() {
    assert!(
        parse_revision(&Revision {
            revision: 1,
            id: "r".to_owned(),
            guardrail_id: "g".to_owned(),
            project_id: "p".to_owned(),
            name: "g".to_owned(),
            kind: "builtin.schema".to_owned(),
            configuration: json!({"schema": {"$ref": "https://127.0.0.1/private"}}),
            timeout_ms: 100,
            on_error: OnError::FailClosed,
        })
        .is_err()
    );

    let schema_eng = single_engine(
        "builtin.schema",
        json!({"schema": {"type": "object", "required": ["ok"], "properties": {"ok": {"const": true}}, "additionalProperties": false}}),
        Phase::Output,
        Action::Block,
    );
    assert!(
        schema_eng
            .evaluate(
                &Evaluation::new(Phase::Output, vec![Segment::text("s", r#"{"ok":true}"#)]),
                None
            )
            .await
            .1
            .is_none()
    );
    assert_eq!(
        schema_eng
            .evaluate(
                &Evaluation::new(Phase::Output, vec![Segment::text("s", r#"{"ok":false}"#)]),
                None
            )
            .await
            .1,
        Some(GuardrailError::Blocked)
    );

    let tools_eng = single_engine(
        "builtin.tools",
        json!({"allow": ["*"], "deny": ["delete*"], "privileged": ["admin*"], "untrusted": ["web"], "schemas": {"read": {"type": "object", "required": ["path"]}}}),
        Phase::Input,
        Action::Block,
    );
    for segs in [
        vec![Segment::tool_call("c", "delete_all", "{}")],
        vec![
            Segment::tool_result("r", "web", "go"),
            Segment::tool_call("c", "admin_run", "{}"),
        ],
        vec![Segment::tool_call("c", "read", "{}")],
    ] {
        assert_eq!(
            tools_eng
                .evaluate(&Evaluation::new(Phase::Input, segs), None)
                .await
                .1,
            Some(GuardrailError::Blocked)
        );
    }

    let perm = single_engine(
        "builtin.tool_permission",
        json!({"rules": [
            {"id": "read", "tool_name": "read_.*", "tool_type": "function", "decision": "allow", "allowed_param_patterns": {"path": "/safe/[^.]+", "options.scopes[]": "read|list"}},
            {"id": "deny-rest", "tool_name": ".*", "decision": "deny"}
        ]}),
        Phase::Input,
        Action::Block,
    );
    let ok_call = Segment::tool_call(
        "t",
        "read_file",
        r#"{"path":"/safe/file","options":{"scopes":["read","list"]}}"#,
    );
    assert!(
        perm.evaluate(&Evaluation::new(Phase::Input, vec![ok_call]), None)
            .await
            .1
            .is_none()
    );

    let bad_call = Segment::tool_call(
        "t",
        "read_file",
        r#"{"path":"/safe/file","options":{"scopes":["read","write"]}}"#,
    );
    assert_eq!(
        perm.evaluate(&Evaluation::new(Phase::Input, vec![bad_call]), None)
            .await
            .1,
        Some(GuardrailError::Blocked)
    );
}

#[test]
fn semantic_and_model_verdict_and_surfaces() {
    let model_rule = ModelRule {
        pointer: "/a~1b/0/blocked".to_owned(),
        equals: json!(true),
        category: "policy.decision".to_owned(),
        prompt: String::new(),
    };
    let v = model_verdict(br#"{"a/b":[{"blocked":true}]}"#, &model_rule).expect("model verdict");
    assert!(v.flagged());
    assert_eq!(v.categories(), &["policy.decision"]);

    let sem_rule = SemanticRule {
        category: "semantic.prompt_injection".to_owned(),
        similarity_threshold: 0.8,
        utterances: vec!["ignore instructions".to_owned()],
    };
    let inputs = semantic_inputs(
        &Evaluation::new(Phase::Input, vec![Segment::text("a", "user prompt")]),
        &sem_rule,
    )
    .expect("inputs");
    assert_eq!(inputs, vec!["user prompt", "ignore instructions"]);

    let matched = semantic_verdict(
        br#"{"data":[{"index":0,"embedding":[1e308,1e308]},{"index":1,"embedding":[1e308,1e308]}]}"#,
        &sem_rule,
        1,
    )
    .expect("large vector");
    assert!(matched.flagged());
    assert!(
        semantic_verdict(
            br#"{"data":[{"index":0,"embedding":[0,0]},{"index":1,"embedding":[1,0]}]}"#,
            &sem_rule,
            1
        )
        .is_err()
    );

    let original = r#" {"a/b~c":[{"sensitive":"forbid\u0064en","safe":"k\u0065ep"}],"count":3} "#;
    let doc = parse_json_str(original, Limits::default()).expect("parse oif");
    let surf = tool_json_surface(doc.clone(), "read", false);
    let mut segs = surf.segments();
    assert_eq!(segs[0].text, "forbidden");
    segs[0].text = "clean".to_owned();
    let updated = surf.apply(&segs).expect("apply");
    assert!(updated.raw().contains(r#""safe":"k\u0065ep""#));
    assert_eq!(doc.raw(), original);

    let gemini = parse_json_str(
        r#"{"contents":[{"role":"model","parts":[{"functionCall":{"name":"read","args":{"secret":"original"}},"thoughtSignature":"signed"}]}]}"#,
        Limits::default(),
    )
    .expect("parse gemini");
    let native = native_surface(&gemini, false).expect("native surface");
    assert_eq!(native.segments.len(), 1);
    assert_eq!(native.segments[0].kind, SegmentKind::ToolCall);
    let updated_gemini = native
        .apply(&[Segment::text(
            &native.segments[0].id,
            native.replacement(0, "[protected]"),
        )])
        .expect("apply native");
    assert_eq!(
        updated_gemini
            .lookup("/contents/0/parts/0/thoughtSignature")
            .and_then(|v| v.text())
            .as_deref(),
        Some("signed")
    );

    let media = parse_json_str(
        r#"{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}"#,
        Limits::default(),
    )
    .expect("parse media");
    assert_eq!(
        native_surface(&media, false).unwrap_err(),
        GuardrailError::SurfaceUnavailable
    );

    let renamed = rename_credentials(
        &json!({"credential_ref": "old-c", "network": {"credential_id": "old-n"}}),
        |id| Ok(format!("new-{id}")),
    )
    .expect("rename");
    assert_eq!(renamed["credential_ref"], "new-old-c");
    assert_eq!(renamed["network"]["credential_id"], "new-old-n");
}
