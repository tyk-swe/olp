use std::collections::BTreeMap;
use std::sync::Arc;

use olp_guardrails::{
    Action, Delta, Entry, Evaluation, GuardrailError, Masking, OnError, Phase, Revision, Stream,
    compile,
};
use serde_json::json;

fn stream_engine(
    kind: &str,
    cfg: serde_json::Value,
    action: Action,
    monitor: bool,
) -> Arc<olp_guardrails::Engine> {
    let rev = Revision {
        revision: 1,
        id: "rev".to_owned(),
        guardrail_id: "guard".to_owned(),
        project_id: "p".to_owned(),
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
            phase: Phase::OutputStream,
            action,
            monitor,
            mandatory: false,
        }],
        &defs,
    ) else {
        panic!("failed to compile stream engine");
    };
    Arc::new(engine)
}

#[tokio::test]
async fn stream_keyword_waits_for_word_boundary() {
    for action in [Action::Block, Action::Redact] {
        for suffix in ["alogue", "é", "_name", "1", ""] {
            let engine =
                stream_engine("builtin.keywords", json!({"words": ["cat"]}), action, false);
            let mut stream = Stream::new(
                Some(engine),
                Evaluation::new(Phase::OutputStream, vec![]),
                1024,
            )
            .expect("stream");
            stream.set_segment_rewriter(Box::new(|_frame, texts| {
                Ok(texts
                    .get("stream")
                    .cloned()
                    .unwrap_or_default()
                    .into_bytes())
            }));
            let out = stream
                .push_segments(b"cat", &[Delta::new("stream", "cat")], &[])
                .await
                .expect("first push");
            assert_eq!(out.len(), 0, "acted early on {action:?}/{suffix}");

            let mut collected = String::new();
            if !suffix.is_empty() {
                let out = stream
                    .push_segments(suffix.as_bytes(), &[Delta::new("stream", suffix)], &[])
                    .await
                    .expect("suffix push");
                for frame in out {
                    collected.push_str(&String::from_utf8(frame).expect("utf8"));
                }
            }
            let finished = stream.finish().await;
            if suffix.is_empty() && action == Action::Block {
                assert_eq!(finished.unwrap_err(), GuardrailError::Blocked);
                continue;
            }
            for frame in finished.expect("finish") {
                collected.push_str(&String::from_utf8(frame).expect("utf8"));
            }
            let want = if suffix.is_empty() {
                "[REDACTED]".to_owned()
            } else {
                format!("cat{suffix}")
            };
            assert_eq!(collected, want);
        }
    }

    let engine = stream_engine(
        "builtin.keywords",
        json!({"words": ["cat"]}),
        Action::Block,
        false,
    );
    let mut stream = Stream::new(
        Some(engine),
        Evaluation::new(Phase::OutputStream, vec![]),
        1024,
    )
    .expect("stream");
    let _ = stream
        .push_segments(b"cat", &[Delta::new("stream", "cat")], &[])
        .await
        .expect("first");
    let err = stream
        .push_segments(b" ", &[Delta::new("stream", " ")], &[])
        .await
        .unwrap_err();
    assert_eq!(err, GuardrailError::Blocked);
}

#[tokio::test]
async fn monitor_and_annotate_keywords_do_not_pin_paused_channels() {
    for (action, monitor) in [(Action::Block, true), (Action::Annotate, false)] {
        let engine = stream_engine(
            "builtin.keywords",
            json!({"words": ["forbidden"]}),
            action,
            monitor,
        );
        let mut stream = Stream::new(
            Some(engine),
            Evaluation::new(Phase::OutputStream, vec![]),
            1024,
        )
        .expect("stream");
        let first = stream
            .push_segments(
                b"reasoning",
                &[Delta::new("reasoning", "forbidden").with_group("candidate")],
                &[],
            )
            .await
            .expect("first");
        assert_eq!(first.len(), 0);

        let second = stream
            .push_segments(
                b"answer",
                &[Delta::new("answer", "answer").with_group("candidate")],
                &[],
            )
            .await
            .expect("second");
        assert_eq!(second, vec![b"reasoning".to_vec()]);

        let end = stream.finish().await.expect("finish");
        assert_eq!(end, vec![b"answer".to_vec()]);
        assert_ne!(stream.decisions().len(), 0);
    }
}

#[tokio::test]
async fn stream_restores_masks_across_chunks_and_rejects_unbounded_regex() {
    let masks = Arc::new(Masking::new());
    let token = masks.placeholder("alice@example.com").expect("mask");
    let split = token.len() / 2;
    let part1 = &token[..split];
    let part2 = &token[split..];

    let mut stream =
        Stream::new(None, Evaluation::new(Phase::OutputStream, vec![]), 1024).expect("stream");
    stream.set_masking(Arc::clone(&masks));
    stream.set_segment_rewriter(Box::new(|_frame, texts| {
        Ok(texts.get("s").cloned().unwrap_or_default().into_bytes())
    }));
    let mut out = String::new();
    for frame in stream
        .push_segments(part1.as_bytes(), &[Delta::new("s", part1)], &[])
        .await
        .expect("p1")
    {
        out.push_str(&String::from_utf8(frame).expect("utf8"));
    }
    for frame in stream
        .push_segments(part2.as_bytes(), &[Delta::new("s", part2)], &[])
        .await
        .expect("p2")
    {
        out.push_str(&String::from_utf8(frame).expect("utf8"));
    }
    for frame in stream.finish().await.expect("finish") {
        out.push_str(&String::from_utf8(frame).expect("utf8"));
    }
    assert_eq!(out, "alice@example.com");

    let unbounded = stream_engine(
        "builtin.regex",
        json!({"rules": [{"id": "star", "pattern": "a.*b"}]}),
        Action::Block,
        false,
    );
    assert_eq!(
        unbounded.validate_stream(1024),
        Err(GuardrailError::SurfaceUnavailable)
    );
}
