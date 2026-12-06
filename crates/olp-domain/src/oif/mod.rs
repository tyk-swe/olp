mod change;
mod contract;
mod document;
mod envelope;
mod event;
mod parser;
mod patch;
mod value;

pub use change::{Change, Origin, Provenance};
pub use contract::{
    Binding, BlobReference, Disposition, Incompatibility, Obligations, Operation, Receipt,
    Registry, ServingIdentity, decode_strict,
};
pub use document::{
    Document, Kind, Limits, OifDocument, Presence, SourceError, Span, parse_json, parse_json_str,
    pointer,
};
pub use envelope::{
    Descriptor, Execution, Identity, IdentityRule, IdentityValidator, OifError, OifResult, Outcome,
    Prepared, Request, Resource, prepare_destination, prepare_identity,
    prepare_identity_with_rules,
};
pub use event::{Event, Framing};
pub use patch::{apply, apply_sorted};
pub use value::{Member, MemberEntry, Value};

#[cfg(test)]
mod tests {
    use serde::Deserialize;

    use super::*;

    #[test]
    fn parse_preserves_nested_values_and_enforces_node_limit() {
        let source =
            r#" {"output":[{"text":"a\u0062"},null,{"values":[0,1,2],"ok":true}],"finish":true} "#;
        let doc = parse_json(
            source.as_bytes(),
            Limits {
                max_nodes: 12,
                ..Limits::default()
            },
        )
        .expect("parse within node limit");
        assert_eq!(doc.raw(), source);
        let cases = [
            ("/output/0/text", r#""a\u0062""#),
            ("/output/1", "null"),
            ("/output/2/values", "[0,1,2]"),
            ("/output/2/values/2", "2"),
            ("/output/2/ok", "true"),
            ("/finish", "true"),
        ];
        for (ptr, want) in cases {
            let val = doc.lookup(ptr).expect("lookup pointer");
            assert_eq!(val.raw(), want);
        }
        assert_eq!(
            doc.lookup("/output/0/text")
                .and_then(|v| v.text())
                .as_deref(),
            Some("ab")
        );
        assert_eq!(doc.presence("/output/1"), Presence::ExplicitNull);
        assert_eq!(doc.presence("/output/0/text"), Presence::Present);
        assert_eq!(doc.presence("/does_not_exist"), Presence::Missing);

        let err = parse_json_str(
            source,
            Limits {
                max_nodes: 11,
                ..Limits::default()
            },
        )
        .expect_err("node limit exceeded");
        assert_eq!(err.code, "node_limit");
    }

    #[test]
    fn rejects_duplicate_keys_across_set_threshold_and_escapes() {
        use std::fmt::Write as _;

        let make_obj = |n: usize, dup: Option<&str>| {
            let mut out = String::from("{");
            for i in 0..n {
                if i > 0 {
                    out.push(',');
                }
                let _ = write!(out, r#""k{i}":{i}"#);
            }
            if let Some(key) = dup {
                let _ = write!(out, r#","{key}":999"#);
            }
            out.push('}');
            out
        };
        assert!(parse_json_str(&make_obj(16, None), Limits::default()).is_ok());
        assert!(parse_json_str(&make_obj(24, None), Limits::default()).is_ok());
        assert_eq!(
            parse_json_str(&make_obj(15, Some("k0")), Limits::default())
                .expect_err("small dup")
                .code,
            "duplicate_key"
        );
        assert_eq!(
            parse_json_str(&make_obj(16, Some("k0")), Limits::default())
                .expect_err("threshold dup")
                .code,
            "duplicate_key"
        );
        assert_eq!(
            parse_json_str(&make_obj(24, Some("k20")), Limits::default())
                .expect_err("large dup")
                .code,
            "duplicate_key"
        );
        assert_eq!(
            parse_json_str(r#"{"a":1,"\u0061":2}"#, Limits::default())
                .expect_err("escaped dup")
                .code,
            "duplicate_key"
        );
    }

    #[test]
    fn rejects_invalid_utf8_and_unpaired_surrogates() {
        assert!(parse_json_str(r#"{"s":"aé😀a"}"#, Limits::default()).is_ok());
        assert_eq!(
            parse_json(b"{\"s\":\"\xff\"}", Limits::default())
                .expect_err("invalid utf8")
                .code,
            "invalid_utf8"
        );
        assert_eq!(
            parse_json_str(r#"{"s":"\uD800"}"#, Limits::default())
                .expect_err("unpaired high")
                .code,
            "unpaired_surrogate"
        );
        assert_eq!(
            parse_json_str(r#"{"s":"\uDC00"}"#, Limits::default())
                .expect_err("unpaired low")
                .code,
            "unpaired_surrogate"
        );
        assert!(parse_json_str(r#"{"s":"\uD83D\uDE00"}"#, Limits::default()).is_ok());
    }

    #[test]
    fn apply_and_apply_sorted_preserve_subtrees_and_bounds() {
        let src = parse_json_str(
            r#"{"z":1,"nested":{"b":"old","keep":[10,20]},"drop":true}"#,
            Limits::default(),
        )
        .expect("parse");
        let patched = apply_sorted(
            &src,
            &[
                Change::set(
                    "/nested/b",
                    r#""longer-value""#,
                    Origin::IdentityBinding,
                    "test",
                ),
                Change::remove("/drop", Origin::IdentityBinding, "test"),
                Change::set("/a", "42", Origin::IdentityBinding, "test"),
            ],
        )
        .expect("apply_sorted");
        assert_eq!(
            patched.raw(),
            r#"{"a":42,"nested":{"b":"longer-value","keep":[10,20]},"z":1}"#
        );
        let root = patched.root();
        for i in 0..root.len() {
            let entry = root.member_entry(i).expect("entry");
            assert_eq!(
                &patched.raw()[entry.key_span.as_range()],
                format!(r#""{}""#, entry.name)
            );
            assert_eq!(
                &patched.raw()[entry.value_span.as_range()],
                entry.value.raw()
            );
        }

        let root_replaced = apply_sorted(
            &src,
            &[Change::set(
                "",
                r#"{"z":1,"a":2}"#,
                Origin::IdentityBinding,
                "replace root",
            )],
        )
        .expect("root replace");
        assert_eq!(root_replaced.raw(), r#"{"a":2,"z":1}"#);
    }

    #[test]
    fn identity_rules_and_registry_enforce_strict_contracts() {
        let op = Identity::new("generation", "v1");
        let dialect = Identity::new("openai.chat", "v1");
        let registry = Registry::new(
            vec![Operation {
                identity: op.clone(),
            }],
            vec![Binding {
                dialect: dialect.clone(),
                operation: op.clone(),
                identity_rules: vec![
                    IdentityRule::new("/model", Origin::IdentityBinding, Kind::String),
                    IdentityRule::new("/messages/*/content", Origin::ResourceBinding, Kind::String),
                ],
            }],
        )
        .expect("registry");

        let desc = Descriptor {
            operation: op,
            dialect,
            ..Descriptor::default()
        };
        let src = parse_json_str(
            r#"{"model":"alias","messages":[{"content":"hi"}]}"#,
            Limits::default(),
        )
        .expect("parse");
        let req = Request::new(desc.clone(), src).expect("req");

        let ok = registry
            .prepare_identity(
                &req,
                desc.clone(),
                &[
                    Change::set(
                        "/model",
                        r#""gpt-4.1""#,
                        Origin::IdentityBinding,
                        "route target",
                    ),
                    Change::set(
                        "/messages/0/content",
                        r#""resolved""#,
                        Origin::ResourceBinding,
                        "resource ref",
                    ),
                ],
            )
            .expect("allowed identity edits");
        assert!(ok.is_identity());
        assert_eq!(
            ok.document()
                .lookup("/model")
                .and_then(|v| v.text())
                .as_deref(),
            Some("gpt-4.1")
        );

        let rejected = registry.prepare_identity(
            &req,
            desc,
            &[Change::set(
                "/temperature",
                "0.5",
                Origin::ProviderDefault,
                "default",
            )],
        );
        assert!(rejected.is_err());
    }

    #[test]
    fn decode_strict_rejects_unknown_fields_and_trailing_data() {
        #[derive(Debug, Deserialize, PartialEq, Eq)]
        #[serde(deny_unknown_fields)]
        struct Payload {
            name: String,
        }

        let ok: Payload = decode_strict(br#" {"name":"ok"} "#).expect("valid");
        assert_eq!(ok.name, "ok");

        assert!(decode_strict::<Payload>(br#"{"name":"ok","extra":1}"#).is_err());
        let err =
            decode_strict::<Payload>(br#"{"name":"ok"}{"name":"two"}"#).expect_err("trailing");
        assert!(matches!(err, OifError::TrailingData));
    }
}
