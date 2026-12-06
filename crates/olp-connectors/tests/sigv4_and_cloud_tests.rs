use std::collections::HashMap;
use std::process::Command;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::SystemTime;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{TimeZone, Utc};
use http::header::{AUTHORIZATION, HOST, HeaderValue};
use http::{HeaderMap, Method};
use olp_connectors::cloud::google::{ServiceAccountKey, build_service_account_jwt};
use olp_connectors::cloud::sigv4::{
    AwsCredentials, ChunkSigner, EMPTY_SHA256, STREAMING_PAYLOAD, SigV4Options, SigV4Params,
    parse_static_aws_credentials, presign_http, sagemaker_bearer_token, sha256_hex, sign_http,
};
use olp_connectors::cloud::{
    CloudAuthError, CloudCredential, CloudEndpoints, CloudSource, cache_key,
};
use olp_platform::egress::Policy;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;
use url::Url;

#[test]
fn aws_sigv4_matches_official_iam_list_users_test_vector() {
    // Official AWS Signature Version 4 documentation example:
    // https://docs.aws.amazon.com/IAM/latest/UserGuide/create-signed-request.html
    let creds = AwsCredentials {
        access_key_id: "AKIDEXAMPLE".to_owned(),
        secret_access_key: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY".to_owned(),
        session_token: None,
    };
    let url = match Url::parse("https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08") {
        Ok(u) => u,
        Err(err) => panic!("parse url: {err}"),
    };
    let mut headers = HeaderMap::new();
    headers.insert(HOST, HeaderValue::from_static("iam.amazonaws.com"));
    headers.insert(
        http::header::CONTENT_TYPE,
        HeaderValue::from_static("application/x-www-form-urlencoded; charset=utf-8"),
    );
    let Some(now) = Utc.with_ymd_and_hms(2015, 8, 30, 12, 36, 0).single() else {
        panic!("invalid datetime");
    };

    let signed = match sign_http(
        &Method::GET,
        &url,
        &mut headers,
        EMPTY_SHA256,
        SigV4Params {
            creds: &creds,
            region: "us-east-1",
            service: "iam",
            now,
            options: SigV4Options::default(),
        },
    ) {
        Ok(s) => s,
        Err(err) => panic!("sign_http failed: {err}"),
    };

    assert_eq!(
        signed.signature,
        "5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
    );
    assert_eq!(
        signed.authorization,
        "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-date, Signature=5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7"
    );
    assert_eq!(
        headers.get(AUTHORIZATION).and_then(|v| v.to_str().ok()),
        Some(signed.authorization.as_str())
    );
}

#[test]
fn aws_sigv4_supports_streaming_chunked_signing_presign_and_sagemaker_token() {
    let creds = AwsCredentials {
        access_key_id: "AKIAIOSFODNN7EXAMPLE".to_owned(),
        secret_access_key: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY".to_owned(),
        session_token: Some("session-tok-123".to_owned()),
    };
    let Some(now) = Utc.with_ymd_and_hms(2026, 5, 24, 0, 0, 0).single() else {
        panic!("invalid datetime");
    };

    // 1. Streaming chunked payload signing
    let url = match Url::parse("https://examplebucket.s3.amazonaws.com/test.txt") {
        Ok(u) => u,
        Err(err) => panic!("parse s3 url: {err}"),
    };
    let mut headers = HeaderMap::new();
    let seed = match sign_http(
        &Method::PUT,
        &url,
        &mut headers,
        STREAMING_PAYLOAD,
        SigV4Params {
            creds: &creds,
            region: "us-east-1",
            service: "s3",
            now,
            options: SigV4Options {
                disable_uri_path_escaping: true,
                include_content_sha256: true,
            },
        },
    ) {
        Ok(s) => s,
        Err(err) => panic!("streaming seed sign failed: {err}"),
    };
    assert_eq!(
        headers
            .get("x-amz-content-sha256")
            .and_then(|v| v.to_str().ok()),
        Some(STREAMING_PAYLOAD)
    );
    assert_eq!(
        headers
            .get("x-amz-security-token")
            .and_then(|v| v.to_str().ok()),
        Some("session-tok-123")
    );

    let mut chunker = ChunkSigner::from_signed(&seed);
    let (sig1, frame1) = match chunker.sign_chunk(b"hello chunk 1") {
        Ok(res) => res,
        Err(err) => panic!("chunk 1 failed: {err}"),
    };
    assert_eq!(sig1.len(), 64);
    assert_ne!(sig1, seed.signature);
    let frame1_text = String::from_utf8_lossy(&frame1);
    assert!(frame1_text.starts_with(&format!("d;chunk-signature={sig1}\r\nhello chunk 1\r\n")));

    let (sig2, final_frame) = match chunker.finish() {
        Ok(res) => res,
        Err(err) => panic!("final chunk failed: {err}"),
    };
    assert_ne!(sig2, sig1);
    assert_eq!(
        String::from_utf8_lossy(&final_frame),
        format!("0;chunk-signature={sig2}\r\n\r\n")
    );

    // 2. Presign and SageMaker bearer token
    let presigned = match presign_http(
        &Method::POST,
        &url,
        &sha256_hex(b""),
        SigV4Params {
            creds: &creds,
            region: "us-west-2",
            service: "s3",
            now,
            options: SigV4Options::default(),
        },
        900,
    ) {
        Ok(u) => u,
        Err(err) => panic!("presign failed: {err}"),
    };
    let q = presigned.query().unwrap_or("");
    assert!(q.contains("X-Amz-Algorithm=AWS4-HMAC-SHA256"));
    assert!(q.contains("X-Amz-Signature="));
    assert!(q.contains("X-Amz-Security-Token=session-tok-123"));

    let sm_token = match sagemaker_bearer_token(&creds, "us-west-2", now) {
        Ok(t) => t,
        Err(err) => panic!("sagemaker token failed: {err}"),
    };
    assert!(sm_token.starts_with("sagemaker-api-key-"));

    // 3. Static credentials JSON parser validation
    let valid_json = br#"{"access_key_id":"AKIAIOSFODNN7EXAMPLE","secret_access_key":"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}"#;
    assert!(parse_static_aws_credentials(valid_json).is_ok());
    assert!(matches!(
        parse_static_aws_credentials(br#"{"access_key_id":"short","secret_access_key":"short"}"#),
        Err(CloudAuthError::Rejected)
    ));
}

fn local_policy() -> Policy {
    let mut policy = Policy {
        allowed_networks: Vec::new(),
        plain_http_hosts: vec!["127.0.0.1".to_owned()],
    };
    let net = match "127.0.0.0/8".parse() {
        Ok(n) => n,
        Err(err) => panic!("cidr: {err}"),
    };
    policy.allowed_networks.push(net);
    policy
}

fn generate_ephemeral_test_rsa_pem() -> String {
    let output = match Command::new("openssl")
        .args([
            "genpkey",
            "-algorithm",
            "RSA",
            "-pkeyopt",
            "rsa_keygen_bits:2048",
        ])
        .output()
    {
        Ok(o) => o,
        Err(err) => panic!("openssl genpkey failed: {err}"),
    };
    assert!(output.status.success(), "openssl genpkey exited non-zero");
    String::from_utf8_lossy(&output.stdout).into_owned()
}

struct MockHits {
    gcp: Arc<AtomicUsize>,
    azure: Arc<AtomicUsize>,
    ibm: Arc<AtomicUsize>,
    metadata: Arc<AtomicUsize>,
    imds: Arc<AtomicUsize>,
}

async fn spawn_cloud_mock_server() -> (std::net::SocketAddr, MockHits, tokio::task::JoinHandle<()>)
{
    let listener = match TcpListener::bind("127.0.0.1:0").await {
        Ok(l) => l,
        Err(err) => panic!("bind failed: {err}"),
    };
    let addr = match listener.local_addr() {
        Ok(a) => a,
        Err(err) => panic!("local_addr failed: {err}"),
    };
    let hits = MockHits {
        gcp: Arc::new(AtomicUsize::new(0)),
        azure: Arc::new(AtomicUsize::new(0)),
        ibm: Arc::new(AtomicUsize::new(0)),
        metadata: Arc::new(AtomicUsize::new(0)),
        imds: Arc::new(AtomicUsize::new(0)),
    };
    let gcp_c = Arc::clone(&hits.gcp);
    let azure_c = Arc::clone(&hits.azure);
    let ibm_c = Arc::clone(&hits.ibm);
    let metadata_c = Arc::clone(&hits.metadata);
    let imds_c = Arc::clone(&hits.imds);

    let server = tokio::spawn(async move {
        for _ in 0..12 {
            let Ok((mut socket, _)) = listener.accept().await else {
                break;
            };
            let mut buf = vec![0u8; 8192];
            let Ok(n) = socket.read(&mut buf).await else {
                break;
            };
            let req = String::from_utf8_lossy(&buf[..n]);
            let resp =
                route_mock_cloud_request(&req, &gcp_c, &azure_c, &ibm_c, &metadata_c, &imds_c);
            let _ = socket.write_all(resp.as_bytes()).await;
        }
    });
    (addr, hits, server)
}

fn route_mock_cloud_request(
    req: &str,
    gcp_c: &AtomicUsize,
    azure_c: &AtomicUsize,
    ibm_c: &AtomicUsize,
    metadata_c: &AtomicUsize,
    imds_c: &AtomicUsize,
) -> String {
    if req.starts_with("POST /google/token ") {
        gcp_c.fetch_add(1, Ordering::SeqCst);
        let body = r#"{"access_token":"gcp-tok-1","expires_in":3600,"token_type":"Bearer"}"#;
        format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
    } else if req.starts_with("GET /gce/instance/service-accounts/default/token") {
        if req.contains("metadata-flavor: Google") || req.contains("Metadata-Flavor: Google") {
            metadata_c.fetch_add(1, Ordering::SeqCst);
            let body = r#"{"access_token":"gce-meta-tok","expires_in":1800}"#;
            format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
                body.len()
            )
        } else {
            "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n".to_owned()
        }
    } else if req.starts_with("POST /azure/tenant-1/oauth2/v2.0/token ") {
        azure_c.fetch_add(1, Ordering::SeqCst);
        if req.contains("client_secret=bad-secret") {
            "HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n".to_owned()
        } else {
            let body = r#"{"access_token":"entra-tok-1","expires_in":3600}"#;
            format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
                body.len()
            )
        }
    } else if req.starts_with("GET /azure-imds?") {
        if req.contains("metadata: true") || req.contains("Metadata: true") {
            imds_c.fetch_add(1, Ordering::SeqCst);
            let body = r#"{"access_token":"azure-imds-tok","expires_in":"3600"}"#;
            format!(
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
                body.len()
            )
        } else {
            "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n".to_owned()
        }
    } else if req.starts_with("POST /ibm/token ") {
        ibm_c.fetch_add(1, Ordering::SeqCst);
        let body = r#"{"access_token":"ibm-tok-1","expires_in":3600}"#;
        format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\n\r\n{body}",
            body.len()
        )
    } else {
        "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n".to_owned()
    }
}

async fn assert_gcp_tokens(source: &CloudSource, addr: std::net::SocketAddr, hits: &MockHits) {
    let pem = generate_ephemeral_test_rsa_pem();
    let sa_key = ServiceAccountKey {
        kind: "service_account".to_owned(),
        client_email: "svc@my-project.iam.gserviceaccount.com".to_owned(),
        private_key: pem.clone(),
        private_key_id: "kid-42".to_owned(),
        token_uri: format!("http://{addr}/google/token"),
    };
    let jwt = match build_service_account_jwt(
        &sa_key,
        &sa_key.token_uri,
        "https://www.googleapis.com/auth/cloud-platform",
        SystemTime::now(),
    ) {
        Ok(j) => j,
        Err(err) => panic!("build jwt failed: {err}"),
    };
    let parts: Vec<&str> = jwt.split('.').collect();
    assert_eq!(parts.len(), 3);
    let header_json = match URL_SAFE_NO_PAD.decode(parts[0]) {
        Ok(b) => String::from_utf8_lossy(&b).into_owned(),
        Err(err) => panic!("decode jwt header: {err}"),
    };
    assert!(header_json.contains("\"alg\":\"RS256\""));
    assert!(header_json.contains("\"kid\":\"kid-42\""));

    let sa_bytes = match serde_json::to_vec(&serde_json::json!({
        "type": "service_account",
        "client_email": sa_key.client_email,
        "private_key": pem,
        "private_key_id": "kid-42",
        "token_uri": sa_key.token_uri,
    })) {
        Ok(b) => b,
        Err(err) => panic!("encode sa json: {err}"),
    };
    let gcp_k = cache_key(&[b"gcp-sa"]);
    assert_eq!(
        source
            .google_token(gcp_k, CloudCredential::Stored(&sa_bytes))
            .await,
        Ok("gcp-tok-1".to_owned())
    );
    assert_eq!(
        source
            .google_token(gcp_k, CloudCredential::Stored(&sa_bytes))
            .await,
        Ok("gcp-tok-1".to_owned())
    );
    assert_eq!(hits.gcp.load(Ordering::SeqCst), 1);
    assert_eq!(
        source
            .google_token(cache_key(&[b"gcp-adc"]), CloudCredential::Ambient)
            .await,
        Ok("gce-meta-tok".to_owned())
    );
    assert_eq!(hits.metadata.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn gcp_azure_and_ibm_token_exchange_and_caching_work_against_mock_servers() {
    let (addr, hits, server) = spawn_cloud_mock_server().await;
    let policy = local_policy();
    let endpoints = CloudEndpoints {
        ibm_iam: format!("http://{addr}/ibm/token"),
        azure_authority: format!("http://{addr}/azure"),
        google_token_uri: format!("http://{addr}/google/token"),
        google_metadata_base: format!("http://{addr}/gce"),
        azure_imds_base: format!("http://{addr}/azure-imds"),
        aws_imds_base: format!("http://{addr}/aws-imds"),
    };
    let empty_env: HashMap<String, String> = HashMap::new();
    let source = match CloudSource::new(
        &policy,
        &policy,
        Arc::new(move |k| empty_env.get(k).cloned()),
        endpoints,
    ) {
        Ok(s) => s,
        Err(err) => panic!("cloud source init failed: {err}"),
    };

    assert_gcp_tokens(&source, addr, &hits).await;

    let az_secret =
        br#"{"tenant_id":"tenant-1","client_id":"cid-1","client_secret":"good-secret"}"#;
    let az_k = cache_key(&[b"az-cs"]);
    assert_eq!(
        source
            .azure_token(
                az_k,
                CloudCredential::Stored(az_secret),
                "https://cognitiveservices.azure.com/.default"
            )
            .await,
        Ok("entra-tok-1".to_owned())
    );
    assert_eq!(
        source
            .azure_token(
                az_k,
                CloudCredential::Stored(az_secret),
                "https://cognitiveservices.azure.com/.default"
            )
            .await,
        Ok("entra-tok-1".to_owned())
    );
    assert_eq!(hits.azure.load(Ordering::SeqCst), 1);

    let bad_az = br#"{"tenant_id":"tenant-1","client_id":"cid-1","client_secret":"bad-secret"}"#;
    assert_eq!(
        source
            .azure_token(
                cache_key(&[b"az-bad"]),
                CloudCredential::Stored(bad_az),
                "https://cognitiveservices.azure.com/.default"
            )
            .await,
        Err(CloudAuthError::Rejected)
    );
    assert_eq!(
        source
            .azure_token(
                cache_key(&[b"az-imds"]),
                CloudCredential::Ambient,
                "https://cognitiveservices.azure.com/.default"
            )
            .await,
        Ok("azure-imds-tok".to_owned())
    );
    assert_eq!(hits.imds.load(Ordering::SeqCst), 1);

    let ibm_k = cache_key(&[b"ibm-1"]);
    let valid_ibm_key = b"ibm-api-key-0123456789abcdef";
    assert_eq!(
        source.ibm_token(ibm_k, valid_ibm_key).await,
        Ok("ibm-tok-1".to_owned())
    );
    assert_eq!(
        source.ibm_token(ibm_k, valid_ibm_key).await,
        Ok("ibm-tok-1".to_owned())
    );
    assert_eq!(hits.ibm.load(Ordering::SeqCst), 1);
    assert_eq!(
        source.ibm_token(cache_key(&[b"ibm-short"]), b"short").await,
        Err(CloudAuthError::Rejected)
    );
    server.abort();
}
