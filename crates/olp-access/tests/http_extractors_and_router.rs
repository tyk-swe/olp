use std::fs;
use std::path::PathBuf;
use std::sync::{Arc, Mutex};

use axum::Router;
use axum::body::{Body, to_bytes};
use axum::response::IntoResponse;
use axum::routing::{get, post};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use http::{HeaderMap, HeaderValue, Method, Request, StatusCode, header};
use olp_access::{
    AccessConfig, AccessError, AccessServer, AuditFilter, BrowserPolicy, CsrfPolicy, CursorPage,
    IdempotencyKey, IfMatch, InferenceKeyFuture, ManagementRouter, OPENAPI_DOCUMENT,
    PARENT_ETAG_HEADER, PREVIOUS_PARENT_ETAG_HEADER, PageCursor, PathId, ProblemResponse,
    RECENT_COOKIE, RawReply, Reply, RouteDecl, RouteOptions, RouteVisibility, RouterError,
    StrictJson, check_browser, check_cookies, clear_cookie, lookup_operation, new_cookie,
    operations, presented_inference_key,
};
use olp_domain::authority::{Authority, KeyPolicy};
use olp_domain::ids::ProjectTag;
use olp_domain::problem::Problem;
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;
use sqlx::postgres::PgPoolOptions;
use tower::ServiceExt;

fn test_server() -> Arc<AccessServer> {
    let pool = match PgPoolOptions::new().connect_lazy("postgres://olp:olp@127.0.0.1:1/olp") {
        Ok(p) => p,
        Err(err) => panic!("connect_lazy failed: {err}"),
    };
    let auth = Arc::new(AuthKey::new(&[0x42; 32], "inst-test"));
    let keys = match KeyRing::from_raw_keys(1, &[(1, [0x11; 32])]) {
        Ok(r) => Arc::new(r),
        Err(err) => panic!("keyring failed: {err}"),
    };
    Arc::new(AccessServer::new(AccessConfig {
        pool,
        installation: "inst-test".to_owned(),
        origin: "https://console.example.test/".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: true,
        local_login_disabled: false,
    }))
}

fn new_access_router(server: &Arc<AccessServer>) -> ManagementRouter<Arc<AccessServer>> {
    match ManagementRouter::new(Arc::clone(server)) {
        Ok(r) => r,
        Err(err) => panic!("router init failed: {err}"),
    }
}

async fn send(app: &Router, req: Request<Body>) -> axum::response::Response {
    match app.clone().oneshot(req).await {
        Ok(r) => r,
        Err(err) => panic!("oneshot failed: {err}"),
    }
}

async fn body_bytes(resp: axum::response::Response) -> Vec<u8> {
    match to_bytes(resp.into_body(), 10 * 1024 * 1024).await {
        Ok(b) => b.to_vec(),
        Err(err) => panic!("failed to read body: {err}"),
    }
}

#[tokio::test]
async fn openapi_endpoint_is_byte_equal_and_unmatched_api_returns_404_problem() {
    let server = test_server();
    let app = new_access_router(&server).into_access_router();
    let disk_path =
        PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../management/management.json");
    let disk_bytes = fs::read(&disk_path).unwrap_or_else(|e| panic!("read failed: {e}"));
    assert_eq!(OPENAPI_DOCUMENT, disk_bytes.as_slice());

    let req = Request::builder()
        .uri("/api/v1/openapi.json")
        .body(Body::empty())
        .unwrap_or_else(|e| panic!("{e}"));
    let resp = send(&app, req).await;
    assert_eq!(resp.status(), StatusCode::OK);
    assert_eq!(
        resp.headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("application/json")
    );
    assert_eq!(
        resp.headers()
            .get(header::CACHE_CONTROL)
            .and_then(|v| v.to_str().ok()),
        Some("no-cache")
    );
    assert_eq!(body_bytes(resp).await, disk_bytes);

    let missing_req = Request::builder()
        .uri("/api/v1/does-not-exist")
        .body(Body::empty())
        .unwrap_or_else(|e| panic!("{e}"));
    let missing_resp = send(&app, missing_req).await;
    assert_eq!(missing_resp.status(), StatusCode::NOT_FOUND);
    assert_eq!(
        missing_resp
            .headers()
            .get(header::CACHE_CONTROL)
            .and_then(|v| v.to_str().ok()),
        Some("no-store")
    );
    assert_eq!(
        missing_resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("application/problem+json")
    );
    let body = body_bytes(missing_resp).await;
    let json: serde_json::Value = serde_json::from_slice(&body).unwrap_or_else(|e| panic!("{e}"));
    assert_eq!(
        json["type"],
        "https://openllmproxy.dev/problems/operation_not_found"
    );
}

#[test]
fn embedded_operations_registry_parses_and_looks_up_operations() {
    let ops = operations().unwrap_or_else(|e| panic!("operations parse failed: {e}"));
    assert!(!ops.is_empty());
    let first = &ops[0];
    let Some(found) = lookup_operation(&first.name).unwrap_or_else(|e| panic!("{e}")) else {
        panic!("first operation missing from lookup");
    };
    assert_eq!(found.name, first.name);
    assert_eq!(found.path, first.path);
}

#[tokio::test]
async fn management_router_rejects_undeclared_mismatched_and_incomplete_routes() {
    let server = test_server();
    assert!(matches!(
        new_access_router(&server).route(Method::GET, "/api/v1/not-in-contract", || async {
            Reply::ok("ok")
        }),
        Err(RouterError::UndeclaredRoute(_))
    ));
    assert!(matches!(
        new_access_router(&server).route(Method::GET, "/api/v1/branding", || async {
            Reply::ok("ok")
        }),
        Err(RouterError::VisibilityMismatch {
            expected_public: true,
            actual_public: false,
            ..
        })
    ));
    let bad_csrf = RouteDecl::declared(
        Method::POST,
        "/api/v1/projects",
        RouteVisibility::Secured,
        CsrfPolicy::None,
    );
    assert!(matches!(
        new_access_router(&server).route_with(bad_csrf, || async { Reply::ok("ok") }),
        Err(RouterError::CsrfMismatch {
            expected: true,
            actual: false,
            ..
        })
    ));
    assert!(matches!(
        new_access_router(&server)
            .route(Method::GET, "/api/v1/catalog", || async { Reply::ok("ok") }),
        Err(RouterError::InvalidInferenceKeyAuth(_))
    ));
    assert!(matches!(
        new_access_router(&server).validate_complete(),
        Err(RouterError::MissingContractRoutes(missing)) if !missing.is_empty()
    ));
}

fn stub_inference_key_auth() -> olp_access::InferenceKeyAuthenticator {
    Arc::new(|headers: &HeaderMap| {
        let scopes = if headers
            .get(header::AUTHORIZATION)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|v| v.contains("models"))
        {
            vec!["models_read".to_owned()]
        } else {
            vec!["inference".to_owned()]
        };
        Box::pin(async move {
            Ok(Authority {
                policy: KeyPolicy {
                    scopes,
                    ..KeyPolicy::default()
                },
                ..Authority::default()
            })
        }) as InferenceKeyFuture
    })
}

#[tokio::test]
async fn management_router_guards_browser_and_inference_key_routes() {
    let server = test_server();
    let key_auth = stub_inference_key_auth();

    let app = new_access_router(&server)
        .mount_builtins()
        .and_then(|r| {
            r.public(
                Method::GET,
                "/api/v1/branding",
                RouteOptions::default(),
                || async { Reply::ok(serde_json::json!({"name": "OLP"})) },
            )
        })
        .and_then(|r| {
            r.route(Method::GET, "/api/v1/projects", || async {
                Reply::ok("list")
            })
        })
        .and_then(|r| {
            r.route(Method::POST, "/api/v1/projects", || async {
                Reply::ok("ok")
            })
        })
        .and_then(|r| {
            let decl = RouteDecl::secured(Method::GET, "/api/v1/catalog")
                .with_options(RouteOptions::default().with_key_auth(key_auth));
            r.route_with(decl, || async {
                Reply::ok(serde_json::json!({"models": []}))
            })
        })
        .unwrap_or_else(|e| panic!("router build failed: {e}"))
        .into_access_router();

    let resp = send(
        &app,
        Request::builder()
            .uri("/api/v1/branding")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(resp.status(), StatusCode::OK);
    assert_eq!(
        resp.headers()
            .get(header::CACHE_CONTROL)
            .and_then(|v| v.to_str().ok()),
        Some("no-store")
    );

    let cross = send(
        &app,
        Request::builder()
            .uri("/api/v1/branding")
            .header("sec-fetch-site", "cross-site")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(cross.status(), StatusCode::FORBIDDEN);

    let allowed = send(
        &app,
        Request::builder()
            .uri("/api/v1/catalog")
            .header(header::AUTHORIZATION, "Bearer olp_models_secret")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(allowed.status(), StatusCode::OK);

    let denied = send(
        &app,
        Request::builder()
            .uri("/api/v1/catalog")
            .header(header::AUTHORIZATION, "Bearer olp_inference_secret")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(denied.status(), StatusCode::FORBIDDEN);

    let bad_origin = send(
        &app,
        Request::builder()
            .method(Method::POST)
            .uri("/api/v1/projects")
            .header(header::ORIGIN, "https://evil.example")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(bad_origin.status(), StatusCode::FORBIDDEN);
}

#[derive(Debug, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct SampleInput {
    name: String,
    count: u64,
}

fn extractor_test_app() -> Router {
    Router::new()
        .route(
            "/projects/{id}",
            get(|PathId(id): PathId<ProjectTag>| async move { Reply::ok(id.to_string()) }),
        )
        .route(
            "/match",
            post(|if_match: IfMatch| async move {
                match if_match.verify("abc-etag") {
                    Ok(()) => Reply::ok("matched").into_response(),
                    Err(p) => ProblemResponse::new(p).into_response(),
                }
            }),
        )
        .route(
            "/idem",
            post(|IdempotencyKey(k): IdempotencyKey| async move { Reply::ok(k) }),
        )
        .route(
            "/page",
            get(|page: PageCursor| async move {
                Reply::ok(serde_json::json!({"limit": page.limit, "before": page.before}))
            }),
        )
        .route(
            "/json",
            post(|StrictJson(body): StrictJson<SampleInput, 128>| async move { Reply::ok(body) }),
        )
}

#[tokio::test]
async fn path_id_if_match_and_idempotency_extractors_validate_inputs() {
    let app = extractor_test_app();
    let ok_uuid = "01955555-5555-7555-8555-555555555555";
    assert_eq!(
        send(
            &app,
            Request::builder()
                .uri(format!("/projects/{ok_uuid}"))
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::OK
    );

    let bad_id = send(
        &app,
        Request::builder()
            .uri("/projects/not-a-uuid")
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(bad_id.status(), StatusCode::BAD_REQUEST);
    assert!(String::from_utf8_lossy(&body_bytes(bad_id).await).contains("invalid_identifier"));

    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/match")
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::PRECONDITION_REQUIRED
    );
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/match")
                .header(header::IF_MATCH, "\"other\"")
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::PRECONDITION_FAILED
    );
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/match")
                .header(header::IF_MATCH, "\"abc-etag\"")
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::OK
    );

    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/idem")
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/idem")
                .header("idempotency-key", "k".repeat(201))
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
}

#[tokio::test]
async fn page_cursor_and_strict_json_extractors_validate_inputs() {
    let app = extractor_test_app();
    let ok_uuid = "01955555-5555-7555-8555-555555555555";
    let encoded_cursor = URL_SAFE_NO_PAD.encode(ok_uuid.as_bytes());
    let page_resp = send(
        &app,
        Request::builder()
            .uri(format!("/page?limit=25&cursor={encoded_cursor}"))
            .body(Body::empty())
            .unwrap_or_else(|e| panic!("{e}")),
    )
    .await;
    assert_eq!(page_resp.status(), StatusCode::OK);
    let page_json: serde_json::Value =
        serde_json::from_slice(&body_bytes(page_resp).await).unwrap_or_else(|e| panic!("{e}"));
    assert_eq!(page_json["limit"], 25);
    assert_eq!(page_json["before"], ok_uuid);

    assert_eq!(
        send(
            &app,
            Request::builder()
                .uri("/page?limit=201")
                .body(Body::empty())
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::UNPROCESSABLE_ENTITY
    );

    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/json")
                .header(header::CONTENT_TYPE, "text/plain")
                .body(Body::from(r#"{"name":"a","count":1}"#))
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::UNSUPPORTED_MEDIA_TYPE
    );
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/json")
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"name":"a","name":"b","count":1}"#))
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
    let huge = format!(r#"{{"name":"{}","count":1}}"#, "x".repeat(200));
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/json")
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(huge))
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
    assert_eq!(
        send(
            &app,
            Request::builder()
                .method(Method::POST)
                .uri("/json")
                .header(header::CONTENT_TYPE, "application/json; charset=utf-8")
                .body(Body::from(r#"{"name":"ok","count":7}"#))
                .unwrap_or_else(|e| panic!("{e}")),
        )
        .await
        .status(),
        StatusCode::OK
    );
}

#[tokio::test]
async fn reply_headers_and_replay_precision_match_contract() {
    let reply = Reply::created(serde_json::json!({"ok": true, "amp": "a&b"}))
        .with_etag("etag-2")
        .with_location("/api/v1/projects/1")
        .with_parent_mutation("prev-1", "curr-2")
        .with_csrf("csrf-tok")
        .with_cookie(new_cookie(
            "__Host-olp_session",
            "s1",
            std::time::Duration::from_hours(1),
            true,
        ))
        .with_cookie(clear_cookie("__Host-olp_csrf"));

    let resp = reply.into_response();
    assert_eq!(resp.status(), StatusCode::CREATED);
    assert_eq!(
        resp.headers()
            .get(header::ETAG)
            .and_then(|v| v.to_str().ok()),
        Some("\"etag-2\"")
    );
    assert_eq!(
        resp.headers()
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok()),
        Some("/api/v1/projects/1")
    );
    assert_eq!(
        resp.headers()
            .get(PREVIOUS_PARENT_ETAG_HEADER)
            .and_then(|v| v.to_str().ok()),
        Some("\"prev-1\"")
    );
    assert_eq!(
        resp.headers()
            .get(PARENT_ETAG_HEADER)
            .and_then(|v| v.to_str().ok()),
        Some("\"curr-2\"")
    );
    assert_eq!(
        resp.headers()
            .get("x-csrf-token")
            .and_then(|v| v.to_str().ok()),
        Some("csrf-tok")
    );
    let cookies: Vec<&str> = resp
        .headers()
        .get_all(header::SET_COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .collect();
    assert_eq!(cookies.len(), 2);
    assert!(cookies[0].contains("__Host-olp_session=s1") && cookies[0].contains("HttpOnly"));
    assert!(cookies[1].contains("__Host-olp_csrf=") && cookies[1].contains("Max-Age=0"));
    assert!(String::from_utf8_lossy(&body_bytes(resp).await).contains("\"a&b\""));

    let precise_raw = RawValue::from_string(r#"{"big":9007199254740993,"dec":1e-20}"#.to_owned())
        .unwrap_or_else(|e| panic!("{e}"));
    let raw_reply = Reply::ok(precise_raw)
        .with_etag("e1")
        .into_raw()
        .unwrap_or_else(|e| panic!("{e}"));
    let encoded = raw_reply
        .to_replay_bytes()
        .unwrap_or_else(|e| panic!("{e}"));
    let decoded = RawReply::from_replayed_json(&encoded).unwrap_or_else(|e| panic!("{e}"));
    assert_eq!(
        decoded.body.as_deref().map(RawValue::get),
        Some(r#"{"big":9007199254740993,"dec":1e-20}"#)
    );
}

#[test]
fn problem_response_sqlx_mapping_and_cursor_page_match_contract() {
    let rate_limited =
        ProblemResponse::new(Problem::fail(429, "rate_limit_exceeded", "Slow down."))
            .into_response();
    assert_eq!(rate_limited.status(), StatusCode::TOO_MANY_REQUESTS);
    assert_eq!(
        rate_limited
            .headers()
            .get(header::RETRY_AFTER)
            .and_then(|v| v.to_str().ok()),
        Some("60")
    );
    assert_eq!(
        rate_limited
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("application/problem+json")
    );

    let not_found_err: ProblemResponse = sqlx::Error::RowNotFound.into();
    assert_eq!(not_found_err.status, 404);
    assert_eq!(not_found_err.code, "not_found");

    let unavailable_err: ProblemResponse = sqlx::Error::PoolTimedOut.into();
    assert_eq!(unavailable_err.status, 503);
    assert_eq!(unavailable_err.code, "service_unavailable");

    let page = CursorPage::from_rows(vec!["id-3", "id-2", "id-1"], 2, |item| (*item).to_owned());
    assert_eq!(page.items, vec!["id-3", "id-2"]);
    assert_eq!(
        page.next_cursor.as_deref(),
        Some(URL_SAFE_NO_PAD.encode(b"id-2").as_str())
    );
    let last_page = CursorPage::from_rows(vec!["id-1"], 2, |item| (*item).to_owned());
    assert_eq!(last_page.next_cursor, None);
}

#[tokio::test]
async fn inference_key_shapes_browser_guards_and_audit_filters_match_go() {
    let key_cases = [
        ("Bearer olp_abc123_secret", true),
        ("bearer olp_abc123_secret", true),
        ("Bearer   olp_abc123_secret  ", true),
        ("Bearer eyJhbGciOiJSUzI1NiJ9.eyJpc3MiOiJ4In0.c2ln", true),
        ("", false),
        ("Basic olp_abc123_secret", false),
        ("Bearer", false),
        ("Bearer    ", false),
        ("Bearer session-token", false),
        ("Bearer a.b", false),
        ("Bearer ..", false),
        ("Bearer .a.b", false),
        ("Bearer a.b.", false),
        ("Bearer a..b", false),
    ];
    for (header_val, want) in key_cases {
        let mut headers = HeaderMap::new();
        if !header_val.is_empty()
            && let Ok(val) = HeaderValue::from_str(header_val)
        {
            headers.insert(header::AUTHORIZATION, val);
        }
        assert_eq!(
            presented_inference_key(&headers),
            want,
            "header {header_val:?}"
        );
    }

    let mut conflict = HeaderMap::new();
    conflict.insert(
        header::COOKIE,
        HeaderValue::from_static("__Host-olp_session=a; __Host-olp_session=b"),
    );
    assert_eq!(
        check_cookies(&conflict).err().map(|p| p.code.into_owned()),
        Some("conflicting_cookie_values".to_owned())
    );

    let mut cross_headers = HeaderMap::new();
    cross_headers.insert("sec-fetch-site", HeaderValue::from_static("cross-site"));
    assert!(
        check_browser(
            &Method::GET,
            &cross_headers,
            "https://console.example.test",
            BrowserPolicy::SameOrigin,
        )
        .is_err()
    );
    assert!(
        check_browser(
            &Method::GET,
            &cross_headers,
            "https://console.example.test",
            BrowserPolicy::CrossSiteNavigation,
        )
        .is_ok()
    );

    assert!(AuditFilter::parse(Some("outcome=success&action=project.create")).is_ok());
    assert_eq!(
        AuditFilter::parse(Some("outcome=invalid"))
            .err()
            .map(|p| p.status),
        Some(422)
    );
    assert_eq!(
        AuditFilter::parse(Some(
            "occurred_after=2026-01-02T00:00:00Z&occurred_before=2026-01-01T00:00:00Z"
        ))
        .err()
        .map(|p| p.field.as_deref().map(str::to_owned)),
        Some(Some("occurred_before".to_owned()))
    );
    assert_eq!(
        AuditFilter::parse(Some("action=bad%0aline"))
            .err()
            .map(|p| p.status),
        Some(422)
    );

    let server = test_server();
    let expected_csrf = URL_SAFE_NO_PAD.encode(
        server
            .auth_key()
            .digest(DigestPurpose::Csrf, "session-tok-1"),
    );
    assert_eq!(server.csrf_token("session-tok-1"), expected_csrf);
    assert_eq!(RECENT_COOKIE, "__Host-olp_recent_auth");
    let captured: Arc<Mutex<Option<Vec<u8>>>> = Arc::new(Mutex::new(None));
    assert!(captured.lock().is_ok());
    let _err: AccessError = Problem::not_found().into();
}
