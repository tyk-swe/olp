use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use axum::body::to_bytes;
use http::{HeaderMap, HeaderValue, StatusCode, header};
use olp_access::{AccessConfig, AccessError, AccessServer, ManagementRouter};
use olp_domain::problem::Problem;
use olp_platform::egress::IdentityHttpClient;
use olp_platform::secrets::{AuthKey, KeyRing};
use serde_json::{Value, json};
use sqlx::postgres::PgPoolOptions;

use crate::scim::discovery::{resource_types_for, schemas_for, service_provider_config_for};
use crate::scim::document::{
    Document, ERROR_SCHEMA, GROUP_EXTENSION, GROUP_SCHEMA, MAX_BODY, PATCH_SCHEMA, SCIM_MEDIA_TYPE,
    ScimError, USER_EXTENSION, USER_SCHEMA, decode_document, format_weak_etag, matches_if_match,
    name_subattributes, normalize_value, parse_etag,
};
use crate::scim::filter::FilterExpr;
use crate::scim::filter_eval::evaluate_filter;
use crate::scim::filter_parse::parse_filter;
use crate::scim::groups::parse_scim_extension;
use crate::scim::patch::{ValueSelector, apply_patch, apply_patch_with_selector};
use crate::scim::projection::parse_projection;
use crate::scim::register;
use crate::scim::resources::scim_list_window;
use crate::scim::sql_filter::SqlFilter;
use crate::scim::transport::{
    ScimReply, ScimTransportError, check_scim_content_type, render_scim_error, render_scim_reply,
    scim_failure_for,
};
use crate::scim::users::{parse_scim_user_document, parse_scim_user_emails};
use crate::state::{IdentityConfig, IdentityState};

struct FixedSelector(Vec<usize>);

impl ValueSelector for FixedSelector {
    fn select<'a>(
        &'a mut self,
        _values: &'a [Value],
        _expr: &'a FilterExpr,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<usize>, ScimError>> + Send + 'a>> {
        let indices = self.0.clone();
        Box::pin(async move { Ok(indices) })
    }
}

const STORED_USER: &str = r#"{
    "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"],
    "id": "user-1",
    "userName": "ada@example.com",
    "displayName": "Ada",
    "name": {"givenName": "Ada", "familyName": "Lovelace"},
    "emails": [{"value": "ada@example.com", "type": "work", "primary": true}],
    "meta": {"resourceType": "User"}
}"#;

fn decode(raw: &str) -> Document {
    decode_document(raw.as_bytes()).expect("decode valid SCIM doc")
}

fn patch_doc(ops: &str) -> Document {
    decode(&format!(
        r#"{{"schemas":["{PATCH_SCHEMA}"],"Operations":[{ops}]}}"#
    ))
}

fn encode(val: &impl serde::Serialize) -> String {
    serde_json::to_string(val).expect("serialize JSON")
}

#[test]
fn decode_refuses_names_differing_only_by_case_and_enforces_limits() {
    let doc = decode(r#"{"USERNAME":"ada","Name":{"GIVENNAME":"Ada"}}"#);
    assert_eq!(
        encode(&doc),
        r#"{"name":{"givenName":"Ada"},"userName":"ada"}"#
    );

    let too_large = format!(r#"{{"userName":"{}"}}"#, "a".repeat(MAX_BODY));
    let cases = [
        (r#"{"userName":"ada","USERNAME":"eve"}"#, "invalidSyntax"),
        (
            r#"{"name":{"givenName":"Ada","givenname":"Eve"}}"#,
            "invalidSyntax",
        ),
        (r#"{"userName":"ada","userName":"eve"}"#, "invalidSyntax"),
        (r#"["userName"]"#, "invalidSyntax"),
        (&too_large, "tooLarge"),
    ];
    for (raw, want) in cases {
        let err = decode_document(raw.as_bytes()).expect_err("must reject");
        assert_eq!(err.scim_type, want, "raw={raw:.60}");
    }
}

#[test]
fn normalize_value_does_not_mutate_input() {
    let input = json!([
        [{"USERNAME": "ada", "VALUE": "ada@example.com"}],
        {"DISPLAYNAME": "Ada"}
    ]);
    let snapshot = input.clone();
    let got = normalize_value(&input).expect("normalize");
    assert_eq!(input, snapshot);
    assert_eq!(
        encode(&got),
        r#"[[{"userName":"ada","value":"ada@example.com"}],{"displayName":"Ada"}]"#
    );
}

#[test]
fn patch_applies_operations_to_a_copy() {
    let current = decode(STORED_USER);
    let before = current.clone();
    let body = patch_doc(
        r#"
        {"op":"Replace","path":"displayName","value":"Countess"},
        {"op":"add","path":"emails","value":[{"value":"ada@home.example","primary":true}]},
        {"op":"add","path":"emails","value":{"value":"ada@example.com","type":"archive"}},
        {"op":"remove","path":"name.familyName"},
        {"op":"add","value":{"EXTERNALID":"directory-7"}}
        "#,
    );
    let patched = apply_patch(&current, &body, false).expect("patch user");
    let want = decode(
        r#"{
            "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"],
            "id": "user-1",
            "externalId": "directory-7",
            "userName": "ada@example.com",
            "displayName": "Countess",
            "name": {"givenName": "Ada"},
            "emails": [
                {"value": "ada@example.com", "type": "archive", "primary": false},
                {"value": "ada@home.example", "primary": true}
            ],
            "meta": {"resourceType": "User"}
        }"#,
    );
    assert_eq!(encode(&patched), encode(&want));
    assert_eq!(current, before);
}

#[test]
fn patch_adds_first_email_from_single_object() {
    let current = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"ada@example.com"}}"#
    ));
    let body = patch_doc(
        r#"{"op":"add","path":"emails","value":{"value":"ada@example.com","primary":true}}"#,
    );
    let patched = apply_patch(&current, &body, false).expect("patch");
    assert_eq!(
        encode(&patched["emails"]),
        r#"[{"primary":true,"value":"ada@example.com"}]"#
    );
}

#[test]
fn patch_rejects_role_and_immutable_changes_atomically() {
    let current = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"ada@example.com","displayName":"Ada","roles":[{{"value":"viewer"}}]}}"#
    ));
    for op in [
        r#"{"op":"remove","path":"roles"}"#,
        r#"{"op":"remove","path":"Roles[value eq \"viewer\"]"}"#,
        r#"{"op":"add","value":{"Roles":[{"value":"viewer"}]}}"#,
    ] {
        let body = patch_doc(&format!(
            r#"{{"op":"replace","path":"displayName","value":"Countess"}},{op}"#
        ));
        let err = apply_patch(&current, &body, false).expect_err("must reject");
        assert_eq!(err.scim_type, "mutability", "op={op}");
    }

    let too_many_ops = r#"{"op":"replace","path":"displayName","value":"Countess"},"#
        .repeat(33)
        .trim_end_matches(',')
        .to_owned();
    let cross_schema =
        format!(r#"{{"op":"replace","path":"{GROUP_SCHEMA}:displayName","value":"Countess"}}"#);
    let cases = [
        (
            r#"{"op":"replace","path":"id","value":"other"}"#,
            "mutability",
        ),
        (
            r#"{"op":"replace","path":"meta.created","value":"2020-01-01"}"#,
            "mutability",
        ),
        (
            r#"{"op":"replace","path":"password","value":"secret"}"#,
            "mutability",
        ),
        (
            r#"{"op":"add","path":"groups","value":[{"value":"admins"}]}"#,
            "mutability",
        ),
        (r#"{"op":"replace","value":{"ID":"other"}}"#, "mutability"),
        (r#"{"op":"remove"}"#, "noTarget"),
        (r#"{"op":"remove","path":"externalId"}"#, "noTarget"),
        (
            r#"{"op":"replace","path":"emails[type eq \"home\"]","value":1}"#,
            "noTarget",
        ),
        (
            r#"{"op":"move","path":"displayName","value":"Countess"}"#,
            "invalidValue",
        ),
        (r#"{"op":"replace","path":"displayName"}"#, "invalidValue"),
        (
            r#"{"op":"replace","path":7,"value":"Countess"}"#,
            "invalidPath",
        ),
        (
            r#"{"op":"replace","path":"emails[","value":"Countess"}"#,
            "invalidPath",
        ),
        (&cross_schema, "invalidPath"),
        (&too_many_ops, "invalidValue"),
    ];
    for (op, want) in cases {
        let err = apply_patch(&decode(STORED_USER), &patch_doc(op), false).expect_err("reject");
        assert_eq!(err.scim_type, want, "op={op:.80}");
    }
    let wrong_schema = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"Operations":[{{"op":"remove","path":"displayName"}}]}}"#
    ));
    let err = apply_patch(&decode(STORED_USER), &wrong_schema, false).expect_err("reject");
    assert_eq!(err.scim_type, "invalidValue");
}

#[tokio::test]
async fn patch_nested_and_filtered_edge_cases() {
    let base = decode(&format!(
        r#"{{
            "schemas": ["{USER_SCHEMA}"],
            "id": "user-1",
            "userName": "ada@example.com",
            "name": {{"givenName": "Ada"}},
            "emails": [
                {{"value": "ada@work.example", "type": "work", "primary": true}},
                {{"value": "ada@home.example", "type": "home", "primary": false}}
            ]
        }}"#
    ));

    let body =
        patch_doc(r#"{"op":"replace","path":"emails[type eq \"home\"].primary","value":true}"#);
    let patched = apply_patch(&base, &body, false).expect("patch filtered primary");
    assert_eq!(
        encode(&patched["emails"]),
        r#"[{"primary":false,"type":"work","value":"ada@work.example"},{"primary":true,"type":"home","value":"ada@home.example"}]"#
    );

    let body = patch_doc(r#"{"op":"remove","path":"emails[type eq \"home\"]"}"#);
    let patched = apply_patch(&base, &body, false).expect("filtered remove");
    assert_eq!(
        encode(&patched["emails"]),
        r#"[{"primary":true,"type":"work","value":"ada@work.example"}]"#
    );

    let body =
        patch_doc(r#"{"op":"add","path":"emails[type eq \"work\"]","value":{"display":"Work"}}"#);
    let patched = apply_patch(&base, &body, false).expect("filtered add merge");
    assert_eq!(
        encode(&patched["emails"]),
        r#"[{"display":"Work","primary":true,"type":"work","value":"ada@work.example"},{"primary":false,"type":"home","value":"ada@home.example"}]"#
    );

    let body = patch_doc(
        r#"
        {"op":"add","path":"name","value":{"familyName":"Lovelace"}},
        {"op":"replace","path":"emails.type","value":"other"}
        "#,
    );
    let patched = apply_patch(&base, &body, false).expect("nested and multi-valued subattr");
    assert_eq!(
        encode(&patched["name"]),
        r#"{"familyName":"Lovelace","givenName":"Ada"}"#
    );
    assert_eq!(
        encode(&patched["emails"]),
        r#"[{"primary":true,"type":"other","value":"ada@work.example"},{"primary":false,"type":"other","value":"ada@home.example"}]"#
    );

    let scalar_items = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"ada@example.com","emails":["raw"]}}"#
    ));
    let body =
        patch_doc(r#"{"op":"replace","path":"emails[value eq \"raw\"].value","value":"next"}"#);
    let mut fixed = FixedSelector(vec![0]);
    let err = apply_patch_with_selector(&scalar_items, &body, false, &mut fixed)
        .await
        .expect_err("scalar subattr must fail");
    assert_eq!(err.scim_type, "invalidPath");

    let no_emails = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"ada@example.com"}}"#
    ));
    let err = apply_patch(&no_emails, &body, false).expect_err("missing target");
    assert_eq!(err.scim_type, "noTarget");

    let group_doc = decode(&format!(
        r#"{{"schemas":["{GROUP_SCHEMA}"],"displayName":"Eng","members":[{{"value":"u1"}}]}}"#
    ));
    let cross_body = patch_doc(&format!(
        r#"{{"op":"remove","path":"members[{USER_SCHEMA}:value eq \"u1\"]"}}"#
    ));
    let err = apply_patch(&group_doc, &cross_body, true).expect_err("cross-schema");
    assert_eq!(err.scim_type, "invalidFilter");
}

#[test]
fn projection_always_retains_identifying_attributes() {
    let cases = [
        (
            "userName,emails.value",
            "",
            r#"{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"id":"user-1","meta":{"resourceType":"User"},"userName":"ada@example.com","emails":[{"value":"ada@example.com"}]}"#,
        ),
        (
            "",
            "ID, emails.type, NAME, meta",
            r#"{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"id":"user-1","meta":{"resourceType":"User"},"userName":"ada@example.com","displayName":"Ada","emails":[{"value":"ada@example.com","primary":true}]}"#,
        ),
        ("", "", STORED_USER),
    ];
    for (attrs, excluded, want) in cases {
        let proj = parse_projection(attrs, excluded, USER_SCHEMA).expect("valid projection");
        assert_eq!(
            encode(&proj.apply(&decode(STORED_USER))),
            encode(&decode(want))
        );
    }

    let cross_attr = format!("{GROUP_SCHEMA}:displayName");
    for (attrs, excluded) in [
        ("userName", "emails"),
        (r#"emails[type eq "work"]"#, ""),
        (&cross_attr, ""),
        ("userName,", ""),
    ] {
        assert!(parse_projection(attrs, excluded, USER_SCHEMA).is_err());
    }
}

#[test]
fn parse_filter_bounds_size_and_nesting() {
    let nested = |depth: usize| format!("{}userName pr{}", "(".repeat(depth), ")".repeat(depth));
    let long_quoted_parens = format!(r#"userName eq "{}""#, "(".repeat(64));
    let too_long = format!(r#"userName eq "{}""#, "a".repeat(4096));
    let cases = [
        (nested(16), true),
        (nested(17), false),
        (long_quoted_parens, true),
        (too_long, false),
        (r#"userName eq "ada"#.to_owned(), false),
        (r#"userName eq "ada")"#.to_owned(), false),
        (r#"userName is "ada""#.to_owned(), false),
    ];
    for (raw, accepted) in cases {
        assert_eq!(parse_filter(&raw).is_ok(), accepted, "raw={raw:.40}");
    }
}

#[test]
fn evaluate_filter_matches_rfc7644_semantics() {
    let directory: Vec<Value> = serde_json::from_str(&format!(
        r#"[
            {{"id":"ada","userName":"ada@example.test","externalId":"EXT-1","displayName":"Ada Lovelace","active":true,
              "emails":[{{"value":"zed@home.example.test","type":"home"}},{{"value":"ada@work.example.test","type":"work","primary":true}}],
              "meta":{{"created":"2026-01-10T00:00:00Z"}},
              "{USER_EXTENSION}":{{"role":"owner"}}}},
            {{"id":"grace","userName":"grace@example.test","externalId":"ext-1","active":false,
              "emails":[{{"value":"grace@home.example.test","type":"home"}}],
              "meta":{{"created":"2026-03-01T00:30:00+02:00"}},
              "{USER_EXTENSION}":{{"role":"viewer"}}}},
            {{"id":"linus","userName":"linus@example.test","externalId":"","displayName":"Linus","active":true,
              "meta":{{"created":"2026-03-05T00:00:00Z"}},
              "{USER_EXTENSION}":{{"role":"viewer"}}}}
        ]"#
    ))
    .expect("directory fixture");

    let ext_role_eq = format!(r#"{USER_EXTENSION}:role eq "OWNER""#);
    let ext_combo = format!(r#"emails[value co "example"] and {USER_EXTENSION}:role ne "owner""#);
    let cases: [(&str, &[&str]); 23] = [
        (r#"userName eq "ADA@EXAMPLE.TEST""#, &["ada"]),
        (r#"userName sw "GRACE""#, &["grace"]),
        (r#"userName ew "example""#, &[]),
        (r#"displayName eq "ada lovelace""#, &["ada"]),
        (r#"externalId eq "ext-1""#, &["grace"]),
        (r#"externalId co "EXT""#, &["ada"]),
        (r#"displayName co "a.a""#, &[]),
        (r#"userName eq "x' OR '1'='1""#, &[]),
        (r"active eq false", &["grace"]),
        (r#"not (userName sw "a")"#, &["grace", "linus"]),
        (
            r#"userName sw "ada" or userName sw "linus" and active eq false"#,
            &["ada"],
        ),
        (r"displayName pr", &["ada", "linus"]),
        (r"externalId pr", &["ada", "grace"]),
        (r"displayName eq null", &["grace"]),
        (r"externalId ne null", &["ada", "grace"]),
        (r"nickName eq null", &[]),
        (r#"emails[type eq "home"]"#, &["ada", "grace"]),
        (
            r#"emails[type eq "work" and value ew "home.example.test"]"#,
            &[],
        ),
        (
            r#"emails.type eq "work" and emails.value ew "home.example.test""#,
            &["ada"],
        ),
        (
            r#"meta.created lt "2026-02-28T23:00:00Z""#,
            &["ada", "grace"],
        ),
        (r#"meta.created ge "2026-03-05T01:00:00+01:00""#, &["linus"]),
        (&ext_role_eq, &["ada"]),
        (&ext_combo, &["grace"]),
    ];
    for (raw, want) in cases {
        let expr = parse_filter(raw).expect("parse filter");
        let got: Vec<&str> = directory
            .iter()
            .filter(|doc| evaluate_filter(doc, &expr, Some(USER_SCHEMA)).expect("eval"))
            .filter_map(|doc| doc.get("id").and_then(Value::as_str))
            .collect();
        assert_eq!(got.as_slice(), want, "filter={raw}");
    }
}

#[test]
fn sql_filter_keeps_caller_values_parameterized() {
    let values = [
        "ada",
        "x' OR 1=1 --",
        r#""; DROP TABLE olp.users; --"#,
        r"\",
        "$1",
        "%_",
        "2026-01-02T03:04:05Z",
        "[*]",
    ];
    for attr in ["userName", "id", "meta.created", "emails[value"] {
        for op in ["eq", "ne", "co", "sw", "ew", "gt", "le"] {
            let suffix = "]".repeat(attr.matches('[').count());
            let ref_filter = format!(r#"{attr} {op} "2020-02-03T04:05:06Z"{suffix}"#);
            let mut ref_compiler = SqlFilter::new(USER_SCHEMA);
            let Ok(ref_sql) = ref_compiler.compile(&ref_filter, "resource") else {
                continue;
            };
            for val in values {
                let lit = serde_json::to_string(val).expect("quote");
                let candidate = format!("{attr} {op} {lit}{suffix}");
                let mut compiler = SqlFilter::new(USER_SCHEMA);
                let Ok(sql) = compiler.compile(&candidate, "resource") else {
                    continue;
                };
                assert_eq!(sql, ref_sql, "SQL must not depend on value for {candidate}");
                assert_eq!(sql.matches('$').count(), compiler.args.len());
            }
        }
    }

    let mut sorter = SqlFilter::new(USER_SCHEMA);
    let expr = sorter
        .sort("emails.value", "resource")
        .expect("sort emails");
    assert!(expr.contains("COALESCE"));
    assert_eq!(sorter.args.len(), 2);
    assert!(sorter.sort("emails", "resource").is_err());
    assert!(sorter.sort("meta", "resource").is_err());
}

#[test]
fn parse_scim_user_document_and_emails_and_extension() {
    let doc = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"Ada@Example.COM"}}"#
    ));
    let parsed = parse_scim_user_document(&doc).expect("minimal user");
    assert_eq!(parsed.address, "ada@example.com");
    assert_eq!(parsed.display, "ada@example.com");
    assert!(parsed.active);
    assert_eq!(parsed.extension.role, "viewer");
    assert_eq!(parsed.extension.access_scope, "assigned");
    let stored: Value = serde_json::to_value(&parsed.stored).expect("to value");
    assert!(stored.get("externalId").is_none());
    assert!(stored.get("name").is_none());
    assert!(stored.get("emails").is_none());
    assert!(stored.get(USER_EXTENSION).is_some());

    let long_email = format!("{}@{}.example", "a".repeat(60), "b".repeat(50));
    let long_doc = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"{long_email}"}}"#
    ));
    let long_parsed = parse_scim_user_document(&long_doc).expect("long email");
    assert_eq!(long_parsed.display.chars().count(), 100);

    let explicit = decode(&format!(
        r#"{{
            "schemas":["{USER_SCHEMA}"],
            "userName":"ada@example.com",
            "externalId":"dir-42",
            "displayName":"Ada",
            "active":false,
            "emails":[],
            "{USER_EXTENSION}":{{"role":"operator","accessScope":"global"}}
        }}"#
    ));
    let explicit_parsed = parse_scim_user_document(&explicit).expect("explicit");
    assert!(!explicit_parsed.active);
    assert_eq!(explicit_parsed.external, "dir-42");
    assert!(encode(&explicit_parsed.stored).contains(r#""emails":[]"#));

    let pw_doc = decode(&format!(
        r#"{{"schemas":["{USER_SCHEMA}"],"userName":"ada@example.com","password":"secret"}}"#
    ));
    assert_eq!(
        parse_scim_user_document(&pw_doc)
            .expect_err("password")
            .scim_type,
        "mutability"
    );

    let emails_val = json!([
        {"value": "UserA@Example.com", "type": "work", "primary": true},
        {"value": "UserB@Example.com", "type": "work", "primary": false},
        {"value": "UserC@Example.com", "type": "work"}
    ]);
    let emails = parse_scim_user_emails(&emails_val).expect("emails");
    assert_eq!(
        encode(&emails),
        r#"[{"value":"usera@example.com","type":"work","primary":true},{"value":"userb@example.com","type":"work","primary":false},{"value":"userc@example.com","type":"work"}]"#
    );
    let dup_primary = json!([
        {"value": "a@example.com", "primary": true},
        {"value": "b@example.com", "primary": true}
    ]);
    assert_eq!(
        parse_scim_user_emails(&dup_primary)
            .expect_err("two primary")
            .scim_type,
        "invalidValue"
    );

    let group_ext = parse_scim_extension(&Document::new(), GROUP_EXTENSION, false).expect("group");
    assert_eq!(group_ext.role, "");
    assert_eq!(group_ext.access_scope, "assigned");
}

#[test]
fn list_window_etag_transport_and_discovery() {
    let mut map = BTreeMap::new();
    assert_eq!(scim_list_window(&map).expect("defaults"), (1, 100));
    map.insert("startIndex".to_owned(), "0".to_owned());
    map.insert("count".to_owned(), "999".to_owned());
    assert_eq!(scim_list_window(&map).expect("clamped"), (1, 200));
    map.insert("startIndex".to_owned(), "10000001".to_owned());
    assert!(scim_list_window(&map).is_err());

    assert_eq!(format_weak_etag("abc"), "W/\"abc\"");
    assert_eq!(parse_etag("W/\"abc\""), Some("abc"));
    assert_eq!(parse_etag("\"abc\""), Some("abc"));
    assert!(matches_if_match(None, "abc"));
    assert!(matches_if_match(Some("*"), "abc"));
    assert!(matches_if_match(Some("\"abc\""), "abc"));
    assert!(matches_if_match(Some("W/\"abc\""), "abc"));
    assert!(!matches_if_match(Some("W/\"other\""), "abc"));

    let mut headers = HeaderMap::new();
    headers.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/scim+json; charset=utf-8"),
    );
    assert!(check_scim_content_type(&headers).is_ok());
    headers.insert(header::CONTENT_TYPE, HeaderValue::from_static("text/plain"));
    assert_eq!(
        check_scim_content_type(&headers).expect_err("415").status,
        415
    );

    let (e422, known) = scim_failure_for(&ScimTransportError::Access(AccessError::Problem(
        Problem::invalid("field", "bad"),
    )));
    assert!(known && e422.status == 400 && e422.scim_type == "invalidValue");
    let (e412, known) = scim_failure_for(&ScimTransportError::Access(AccessError::Problem(
        Problem::fail(412, "etag_mismatch", "stale"),
    )));
    assert!(known && e412.status == 412 && e412.scim_type == "invalidVers");
    let (e404, known) = scim_failure_for(&ScimTransportError::Access(AccessError::Database(
        sqlx::Error::RowNotFound,
    )));
    assert!(known && e404.status == 404);

    let origin = "https://olp.example";
    let spc = service_provider_config_for(origin);
    assert!(spc.patch.supported && spc.filter.supported && spc.filter.max_results == 200);
    assert!(!spc.bulk.supported && spc.etag.supported);
    assert_eq!(
        spc.meta.location,
        "https://olp.example/scim/v2/ServiceProviderConfig"
    );

    let schemas = schemas_for(origin);
    assert_eq!(schemas.len(), 4);
    assert_eq!(schemas[0].id, USER_SCHEMA);
    let name_attr = schemas[0]
        .attributes
        .iter()
        .find(|a| a.name == "name")
        .expect("name attr");
    assert_eq!(name_attr.sub_attributes.len(), name_subattributes().len());

    let rts = resource_types_for(origin);
    assert_eq!(rts.len(), 2);
    assert_eq!(rts[0].id, "User");
    assert_eq!(rts[1].id, "Group");
}

#[tokio::test]
async fn render_scim_error_and_reply_headers() {
    let resp = render_scim_error(&ScimError::fail(401, "", "Token required."));
    assert_eq!(resp.status(), StatusCode::UNAUTHORIZED);
    assert_eq!(
        resp.headers()
            .get(header::WWW_AUTHENTICATE)
            .and_then(|v| v.to_str().ok()),
        Some("Bearer realm=\"SCIM\"")
    );
    assert_eq!(
        resp.headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some(SCIM_MEDIA_TYPE)
    );
    let body = to_bytes(resp.into_body(), 4096).await.expect("body");
    let parsed: Value = serde_json::from_slice(&body).expect("json");
    assert_eq!(parsed["schemas"], json!([ERROR_SCHEMA]));
    assert_eq!(parsed["status"], "401");
    assert!(parsed.get("scimType").is_none());

    let reply = ScimReply::detail(json!({"id": "1"}), "etag-1")
        .with_status(StatusCode::CREATED)
        .with_location("https://olp.example/scim/v2/Users/1");
    let ok_resp = render_scim_reply(reply);
    assert_eq!(ok_resp.status(), StatusCode::CREATED);
    assert_eq!(
        ok_resp
            .headers()
            .get(header::ETAG)
            .and_then(|v| v.to_str().ok()),
        Some("W/\"etag-1\"")
    );
    assert_eq!(
        ok_resp
            .headers()
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok()),
        Some("https://olp.example/scim/v2/Users/1")
    );
}

#[tokio::test]
async fn register_mounts_all_21_scim_contract_routes() {
    let pool = PgPoolOptions::new()
        .connect_lazy("postgres://postgres@127.0.0.1:5432/postgres")
        .expect("lazy pool");
    let auth = Arc::new(AuthKey::new(&[7_u8; 32], "test-inst"));
    let keys = Arc::new(KeyRing::from_raw_keys(1, &[(1, [9_u8; 32])]).expect("keyring"));
    let access = Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation: "test-inst".to_owned(),
        origin: "https://olp.example".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: false,
        local_login_disabled: false,
    }));
    let identity_http = IdentityHttpClient::new().expect("identity http");
    let state = Arc::new(IdentityState::new(IdentityConfig::new(
        Arc::clone(&access),
        identity_http,
    )));
    let router = ManagementRouter::new(access).expect("management router");
    let before = router.registered_patterns().len();
    let router = register(router, &state).expect("register all 21 SCIM routes");
    assert_eq!(router.registered_patterns().len() - before, 21);
    for expected in [
        "GET /scim/v2/Users",
        "POST /scim/v2/Users",
        "POST /scim/v2/Users/.search",
        "GET /scim/v2/Users/{scim_id}",
        "PUT /scim/v2/Users/{scim_id}",
        "PATCH /scim/v2/Users/{scim_id}",
        "DELETE /scim/v2/Users/{scim_id}",
        "GET /scim/v2/Groups",
        "POST /scim/v2/Groups",
        "POST /scim/v2/Groups/.search",
        "GET /scim/v2/Groups/{scim_id}",
        "PUT /scim/v2/Groups/{scim_id}",
        "PATCH /scim/v2/Groups/{scim_id}",
        "DELETE /scim/v2/Groups/{scim_id}",
        "GET /scim/v2/ServiceProviderConfig",
        "GET /scim/v2/Schemas",
        "GET /scim/v2/Schemas/{schema_id}",
        "GET /scim/v2/ResourceTypes",
        "GET /scim/v2/ResourceTypes/{scim_type}",
        "GET /api/v1/scim/groups",
        "PUT /api/v1/scim/groups/{scim_id}/mapping",
    ] {
        assert!(
            router.registered_patterns().contains(expected),
            "missing route {expected}"
        );
    }
}
