use std::fs;
use std::path::PathBuf;

use axum::body::to_bytes;
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use olp_access::{ConsoleError, ConsoleHandler, accepted_coding, build_csp_header};
use sha2::{Digest, Sha256};
use uuid::Uuid;

struct TempDir(PathBuf);

impl TempDir {
    fn new(label: &str) -> Self {
        let dir = std::env::temp_dir().join(format!("olp-access-{label}-{}", Uuid::now_v7()));
        if let Err(err) = fs::create_dir_all(&dir) {
            panic!("create temp dir failed: {err}");
        }
        Self(dir)
    }

    fn path(&self) -> &std::path::Path {
        &self.0
    }
}

impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

async fn read_body(resp: axum::response::Response) -> Vec<u8> {
    match to_bytes(resp.into_body(), 1024 * 1024).await {
        Ok(b) => b.to_vec(),
        Err(err) => panic!("read body failed: {err}"),
    }
}

fn build_fixture_console() -> (TempDir, TempDir, ConsoleHandler, String) {
    let root = TempDir::new("console");
    let outside = TempDir::new("outside");
    let write = |path: PathBuf, data: &[u8]| {
        if let Err(err) = fs::write(&path, data) {
            panic!("write {} failed: {err}", path.display());
        }
    };
    write(outside.path().join("secret.txt"), b"top-secret");

    let script_one = "window.__OLP__ = 1;";
    let script_two = "\nconsole.log('ready');\n";
    let index_html = format!(
        "<!doctype html><html><head><script>{script_one}</script></head><body><script type=\"module\">{script_two}</script></body></html>"
    );
    write(root.path().join("index.html"), index_html.as_bytes());
    write(root.path().join("index.html.br"), b"BR-INDEX");
    write(root.path().join("index.html.gz"), b"GZ-INDEX");

    let immutable_dir = root.path().join("_app/immutable");
    if let Err(err) = fs::create_dir_all(&immutable_dir) {
        panic!("create immutable dir failed: {err}");
    }
    write(immutable_dir.join("app.js"), b"console.log('raw');");
    write(immutable_dir.join("app.js.br"), b"BR-APP");
    write(immutable_dir.join("app.js.gz"), b"GZ-APP");
    write(root.path().join("robots.txt"), b"User-agent: *\n");

    #[cfg(unix)]
    {
        let _ = std::os::unix::fs::symlink(
            outside.path().join("secret.txt"),
            root.path().join("escape.txt"),
        );
    }

    let handler = match ConsoleHandler::from_dir(root.path()) {
        Ok(h) => h,
        Err(err) => panic!("console init failed: {err}"),
    };
    (root, outside, handler, index_html)
}

#[tokio::test]
async fn missing_dir_serves_503_and_dir_without_index_fails() {
    let missing = std::env::temp_dir().join(format!("olp-missing-{}", Uuid::now_v7()));
    let handler = match ConsoleHandler::from_dir(&missing) {
        Ok(h) => h,
        Err(err) => panic!("missing dir should degrade to unavailable: {err}"),
    };
    let resp = handler.serve(&Method::GET, "/", &HeaderMap::new());
    assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
    let body = String::from_utf8_lossy(&read_body(resp).await).into_owned();
    assert!(body.contains("Console assets are unavailable"));

    let empty = TempDir::new("empty");
    assert_eq!(
        ConsoleHandler::from_dir(empty.path()).err(),
        Some(ConsoleError::MissingIndex)
    );
}

#[tokio::test]
async fn console_handler_serves_csp_spa_and_precompressed_negotiation() {
    let (_root, _outside, handler, index_html) = build_fixture_console();
    let expected_h1 = STANDARD.encode(Sha256::digest(b"window.__OLP__ = 1;"));
    let expected_h2 = STANDARD.encode(Sha256::digest(b"\nconsole.log('ready');\n"));
    let expected_csp = build_csp_header(index_html.as_bytes());
    assert!(expected_csp.contains(&format!("'sha256-{expected_h1}'")));
    assert!(expected_csp.contains(&format!("'sha256-{expected_h2}'")));
    assert!(expected_csp.contains("frame-ancestors 'none'"));

    let mut br_headers = HeaderMap::new();
    br_headers.insert(
        header::ACCEPT_ENCODING,
        HeaderValue::from_static("gzip, br"),
    );
    let spa_resp = handler.serve(&Method::GET, "/login", &br_headers);
    assert_eq!(spa_resp.status(), StatusCode::OK);
    assert_eq!(
        spa_resp
            .headers()
            .get(header::CONTENT_SECURITY_POLICY)
            .and_then(|v| v.to_str().ok()),
        Some(expected_csp.as_str())
    );
    assert_eq!(
        spa_resp
            .headers()
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok()),
        Some("br")
    );
    assert_eq!(
        spa_resp
            .headers()
            .get(header::VARY)
            .and_then(|v| v.to_str().ok()),
        Some("Accept-Encoding")
    );
    assert_eq!(read_body(spa_resp).await, b"BR-INDEX");

    let mut gz_pref = HeaderMap::new();
    gz_pref.insert(
        header::ACCEPT_ENCODING,
        HeaderValue::from_static("gzip;q=0.9, br;q=0.5"),
    );
    let immutable_resp = handler.serve(&Method::GET, "/_app/immutable/app.js", &gz_pref);
    assert_eq!(immutable_resp.status(), StatusCode::OK);
    assert_eq!(
        immutable_resp
            .headers()
            .get(header::CACHE_CONTROL)
            .and_then(|v| v.to_str().ok()),
        Some("public, max-age=31536000, immutable")
    );
    assert_eq!(
        immutable_resp
            .headers()
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok()),
        Some("gzip")
    );
    assert_eq!(
        immutable_resp
            .headers()
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok()),
        Some("text/javascript; charset=utf-8")
    );
    assert_eq!(read_body(immutable_resp).await, b"GZ-APP");
}

#[tokio::test]
async fn console_handler_enforces_methods_404_rules_and_root_confinement() {
    let (_root, _outside, handler, _index_html) = build_fixture_console();
    let mut br_headers = HeaderMap::new();
    br_headers.insert(
        header::ACCEPT_ENCODING,
        HeaderValue::from_static("gzip, br"),
    );

    let plain_resp = handler.serve(&Method::GET, "/robots.txt", &br_headers);
    assert_eq!(plain_resp.status(), StatusCode::OK);
    assert!(plain_resp.headers().get(header::VARY).is_none());
    assert_eq!(read_body(plain_resp).await, b"User-agent: *\n");

    let head_resp = handler.serve(&Method::HEAD, "/robots.txt", &HeaderMap::new());
    assert_eq!(head_resp.status(), StatusCode::OK);
    assert_eq!(
        head_resp
            .headers()
            .get(header::CONTENT_LENGTH)
            .and_then(|v| v.to_str().ok()),
        Some("14")
    );
    assert_eq!(read_body(head_resp).await, Vec::<u8>::new());

    let post_resp = handler.serve(&Method::POST, "/login", &HeaderMap::new());
    assert_eq!(post_resp.status(), StatusCode::METHOD_NOT_ALLOWED);
    assert_eq!(
        post_resp
            .headers()
            .get(header::ALLOW)
            .and_then(|v| v.to_str().ok()),
        Some("GET, HEAD")
    );

    assert_eq!(
        handler
            .serve(&Method::GET, "/missing.js", &HeaderMap::new())
            .status(),
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        handler
            .serve(&Method::GET, "/_app/missing-route", &HeaderMap::new())
            .status(),
        StatusCode::NOT_FOUND
    );

    for bad_path in [
        "/../../etc/passwd",
        "/%2e%2e/%2e%2e/etc/passwd",
        "/escape.txt",
        "/bad%00path.txt",
    ] {
        let resp = handler.serve(&Method::GET, bad_path, &HeaderMap::new());
        let body = read_body(resp).await;
        assert!(
            !String::from_utf8_lossy(&body).contains("top-secret")
                && !String::from_utf8_lossy(&body).contains("root:"),
            "traversal leaked content for {bad_path}"
        );
    }

    assert_eq!(accepted_coding("gzip, br", true, true), Some("br"));
    assert_eq!(
        accepted_coding("br;q=0, gzip;q=1", true, true),
        Some("gzip")
    );
    assert_eq!(accepted_coding("*;q=0.5", true, true), Some("br"));
    assert_eq!(accepted_coding("br;q=0, *;q=0.5", true, true), Some("gzip"));
    assert_eq!(accepted_coding("identity", true, true), None);
}
