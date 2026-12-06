use std::sync::Arc;
use std::time::Duration;

use chrono::{Duration as ChronoDuration, Utc};
use http::{HeaderMap, HeaderValue, Method, header};
use olp_access::{
    AccessConfig, AccessServer, AuditEvent, AuditFilter, CSRF_HEADER, PageCursor, PreflightOutcome,
    Reply, RequestMeta, SESSION_COOKIE, contract_requirements, list_audit, overview_summary,
    prepare_installation, unlocked,
};
use olp_platform::database::{PoolConfig, installation_id, migrate, open_pool};
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing};
use sqlx::PgPool;
use uuid::Uuid;

async fn setup_live_db() -> Option<(PgPool, Arc<AccessServer>, Uuid, String, String)> {
    let url = std::env::var("OLP_TEST_DATABASE_URL").ok()?;
    let cfg = match PoolConfig::parse(&url, 4, Duration::from_secs(5)) {
        Ok(c) => c,
        Err(err) => panic!("invalid OLP_TEST_DATABASE_URL: {err}"),
    };
    let pool = match open_pool(&cfg).await {
        Ok(p) => p,
        Err(err) => panic!("open_pool failed: {err}"),
    };
    if let Err(err) = migrate(&pool).await {
        panic!("migrate failed: {err}");
    }
    let inst_id = match installation_id(&pool).await {
        Ok(id) => id,
        Err(err) => panic!("installation_id failed: {err}"),
    };
    let auth = Arc::new(AuthKey::new(&[0x55; 32], &inst_id));
    let keys = match KeyRing::from_raw_keys(1, &[(1, [0x77; 32])]) {
        Ok(r) => Arc::new(r),
        Err(err) => panic!("keyring failed: {err}"),
    };
    if let Err(err) = prepare_installation(&pool, &inst_id, &auth, &keys).await {
        panic!("prepare_installation failed: {err}");
    }

    let user_id = Uuid::now_v7();
    let email = format!("owner-{}@example.test", user_id.simple());
    if let Err(err) = sqlx::query(
        "INSERT INTO olp.users(id, email, display_name, role, active, etag, access_scope, oidc_authorized) \
         VALUES ($1, $2, 'Owner', 'owner', true, $3, 'global', true)",
    )
    .bind(user_id)
    .bind(&email)
    .bind(Uuid::now_v7())
    .execute(&pool)
    .await
    {
        panic!("insert user failed: {err}");
    }

    let session_token = format!("sess-{}", Uuid::now_v7().simple());
    let session_digest = auth.digest(DigestPurpose::Session, &session_token);
    if let Err(err) = sqlx::query(
        "INSERT INTO olp.sessions(id, user_id, digest, expires_at, browser_hint, auth_method, mfa_verified) \
         VALUES ($1, $2, $3, $4, 'test', 'local', true)",
    )
    .bind(Uuid::now_v7())
    .bind(user_id)
    .bind(session_digest.as_slice())
    .bind(Utc::now() + ChronoDuration::hours(1))
    .execute(&pool)
    .await
    {
        panic!("insert session failed: {err}");
    }

    let server = Arc::new(AccessServer::new(AccessConfig {
        pool: pool.clone(),
        installation: inst_id,
        origin: "https://console.example.test".to_owned(),
        auth,
        keys,
        egress: None,
        client_ip: None,
        consume_recent: None,
        limits_enforced: true,
        local_login_disabled: false,
    }));
    Some((pool, server, user_id, session_token, email))
}

fn build_post_meta(server: &AccessServer, session_token: &str) -> (HeaderMap, RequestMeta) {
    let csrf = server.csrf_token(session_token);
    let mut headers = HeaderMap::new();
    let cookie_val = format!("{SESSION_COOKIE}={session_token}");
    headers.insert(
        header::COOKIE,
        HeaderValue::from_str(&cookie_val).unwrap_or_else(|e| panic!("{e}")),
    );
    headers.insert(
        CSRF_HEADER,
        HeaderValue::from_str(&csrf).unwrap_or_else(|e| panic!("{e}")),
    );
    let idem_key = format!("idem-{}", Uuid::now_v7().simple());
    headers.insert(
        "idempotency-key",
        HeaderValue::from_str(&idem_key).unwrap_or_else(|e| panic!("{e}")),
    );
    let reqs = contract_requirements().unwrap_or_else(|e| panic!("{e}"));
    let post_projects_req = reqs
        .get("POST /api/v1/projects")
        .cloned()
        .unwrap_or_else(|| panic!("missing POST /api/v1/projects"));
    let meta = RequestMeta {
        method: Method::POST,
        path: "/api/v1/projects".to_owned(),
        headers: headers.clone(),
        client_ip: "127.0.0.1".to_owned(),
        requirement: Some(post_projects_req),
    };
    (headers, meta)
}

#[tokio::test]
async fn postgres_mutation_helpers_replay_audit_and_overview_work_end_to_end() {
    let Some((pool, server, user_id, session_token, _email)) = setup_live_db().await else {
        return;
    };
    let (headers, meta) = build_post_meta(&server, &session_token);
    let input = serde_json::json!({"name": "alpha"});
    let first = server
        .mutate(&meta, &input, unlocked, |_tx, _p, ()| {
            Box::pin(async move {
                Ok((
                    Reply::created(serde_json::json!({"created": true})).with_etag("e1"),
                    AuditEvent::success("project.create", "project", Uuid::now_v7().to_string()),
                ))
            })
        })
        .await
        .unwrap_or_else(|e| panic!("first mutate failed: {e}"));
    assert_eq!(first.status, 201);
    assert_eq!(first.etag.as_deref(), Some("e1"));

    let replayed = server
        .mutate::<_, _, (), _, _>(&meta, &input, unlocked, |_tx, _p, ()| {
            Box::pin(async move {
                panic!("apply must not run on idempotent replay");
            })
        })
        .await
        .unwrap_or_else(|e| panic!("replayed mutate failed: {e}"));
    assert_eq!(replayed.status, 201);
    assert_eq!(replayed.etag.as_deref(), Some("e1"));

    let preflight_replayed = server
        .preflight(&meta, &input, unlocked)
        .await
        .unwrap_or_else(|e| panic!("preflight failed: {e}"));
    assert!(matches!(preflight_replayed, PreflightOutcome::Replayed(_)));

    let conflict = server
        .mutate(
            &meta,
            &serde_json::json!({"name": "different"}),
            unlocked,
            |_tx, _p, ()| Box::pin(async move { Ok((Reply::ok("never"), AuditEvent::default())) }),
        )
        .await;
    assert_eq!(conflict.err().map(|e| e.into_problem().status), Some(409));

    let serialized_val = server
        .serialize(|_tx| Box::pin(async move { Ok((42_i32, false)) }))
        .await
        .unwrap_or_else(|e| panic!("serialize failed: {e}"));
    assert_eq!(serialized_val, 42);

    let principal = server
        .authenticate_pool(&Method::GET, &headers)
        .await
        .unwrap_or_else(|e| panic!("authenticate_pool failed: {e}"));
    assert_eq!(principal.user.id, user_id.to_string());

    let page = PageCursor::parse(None).unwrap_or_else(|e| panic!("{e}"));
    let filter =
        AuditFilter::parse(Some("action=project.create")).unwrap_or_else(|e| panic!("{e}"));
    let audit_reply = list_audit(&server, &page, &filter, &principal)
        .await
        .unwrap_or_else(|e| panic!("list_audit failed: {e}"));
    assert!(audit_reply.body.is_some_and(|b| !b.items.is_empty()));

    let overview_reply = overview_summary(&server, &principal)
        .await
        .unwrap_or_else(|e| panic!("overview_summary failed: {e}"));
    assert!(overview_reply.body.is_some());
    drop(pool);
}
