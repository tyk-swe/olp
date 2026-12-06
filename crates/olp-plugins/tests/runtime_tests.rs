use std::collections::HashMap;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use olp_platform::signing::{self, Key, Keyring};
use olp_plugins::index;
use olp_plugins::{
    ABI_VERSION, CODE_ABI_UNSUPPORTED, CODE_FAILED, CODE_MODULE_INVALID, CODE_TIMED_OUT,
    CallOptions, Capabilities, GuardrailRequest, GuardrailSegment, HttpFuture, HttpGrant,
    HttpRequest, HttpResponse, HttpTransport, InstalledPlugin, Manifest, PluginError, PluginHost,
    PluginRuntime, PluginSource, RoutePredicate, RuntimeLimits, SignRequest, WasmtimeRuntime,
    call_typed, pack,
};

fn leb_u32(mut value: u32) -> Vec<u8> {
    let mut out = Vec::new();
    loop {
        let mut byte = (value & 0x7F) as u8;
        value >>= 7;
        if value != 0 {
            byte |= 0x80;
        }
        out.push(byte);
        if value == 0 {
            break;
        }
    }
    out
}

fn leb_i32(mut value: i32) -> Vec<u8> {
    let mut out = Vec::new();
    loop {
        let byte = u8::try_from(value & 0x7F).unwrap_or(0);
        value >>= 7;
        let done = (value == 0 && (byte & 0x40) == 0) || (value == -1 && (byte & 0x40) != 0);
        if done {
            out.push(byte);
            break;
        }
        out.push(byte | 0x80);
    }
    out
}

fn leb_i64(mut value: i64) -> Vec<u8> {
    let mut out = Vec::new();
    loop {
        let byte = u8::try_from(value & 0x7F).unwrap_or(0);
        value >>= 7;
        let done = (value == 0 && (byte & 0x40) == 0) || (value == -1 && (byte & 0x40) != 0);
        if done {
            out.push(byte);
            break;
        }
        out.push(byte | 0x80);
    }
    out
}

fn wasm_section(id: u8, payload: &[u8]) -> Vec<u8> {
    let mut out = vec![id];
    out.extend_from_slice(&leb_u32(u32::try_from(payload.len()).unwrap_or(0)));
    out.extend_from_slice(payload);
    out
}

fn wasm_name(name: &str) -> Vec<u8> {
    let mut out = leb_u32(u32::try_from(name.len()).unwrap_or(0));
    out.extend_from_slice(name.as_bytes());
    out
}

fn wasm_vec(items: &[Vec<u8>]) -> Vec<u8> {
    let mut out = leb_u32(u32::try_from(items.len()).unwrap_or(0));
    for item in items {
        out.extend_from_slice(item);
    }
    out
}

fn func_type(params: &[u8], results: &[u8]) -> Vec<u8> {
    let mut out = vec![0x60];
    out.extend_from_slice(&leb_u32(u32::try_from(params.len()).unwrap_or(0)));
    out.extend_from_slice(params);
    out.extend_from_slice(&leb_u32(u32::try_from(results.len()).unwrap_or(0)));
    out.extend_from_slice(results);
    out
}

fn func_body(locals: &[(u32, u8)], code: &[u8]) -> Vec<u8> {
    let mut inner = leb_u32(u32::try_from(locals.len()).unwrap_or(0));
    for &(count, ty) in locals {
        inner.extend_from_slice(&leb_u32(count));
        inner.push(ty);
    }
    inner.extend_from_slice(code);
    inner.push(0x0B);
    let mut out = leb_u32(u32::try_from(inner.len()).unwrap_or(0));
    out.extend_from_slice(&inner);
    out
}

fn i32_const(val: i32) -> Vec<u8> {
    let mut out = vec![0x41];
    out.extend_from_slice(&leb_i32(val));
    out
}

fn i64_const(val: i64) -> Vec<u8> {
    let mut out = vec![0x42];
    out.extend_from_slice(&leb_i64(val));
    out
}

const I32: u8 = 0x7F;
const I64: u8 = 0x7E;

enum CallBehavior {
    StaticJson(Vec<u8>),
    HostCallAndReturn(Vec<u8>),
    InfiniteLoop,
    GrowMemoryPages(i32),
    OversizedReturn(u32),
}

fn encode_call_body(behavior: CallBehavior, data_segments: &mut Vec<Vec<u8>>) -> Vec<u8> {
    match behavior {
        CallBehavior::StaticJson(payload) => {
            let offset: u32 = 1024;
            let packed = pack(offset, u32::try_from(payload.len()).unwrap_or(0));
            let mut seg = vec![0x00];
            seg.extend_from_slice(&i32_const(i32::try_from(offset).unwrap_or(0)));
            seg.push(0x0B);
            seg.extend_from_slice(&leb_u32(u32::try_from(payload.len()).unwrap_or(0)));
            seg.extend_from_slice(&payload);
            data_segments.push(seg);
            func_body(&[], &i64_const(i64::from_ne_bytes(packed.to_ne_bytes())))
        }
        CallBehavior::HostCallAndReturn(host_req) => {
            let offset: u32 = 1024;
            let len = i32::try_from(host_req.len()).unwrap_or(0);
            let mut seg = vec![0x00];
            seg.extend_from_slice(&i32_const(i32::try_from(offset).unwrap_or(0)));
            seg.push(0x0B);
            seg.extend_from_slice(&leb_u32(u32::try_from(host_req.len()).unwrap_or(0)));
            seg.extend_from_slice(&host_req);
            data_segments.push(seg);
            let mut code = Vec::new();
            code.extend_from_slice(&i32_const(i32::try_from(offset).unwrap_or(0)));
            code.extend_from_slice(&i32_const(len));
            code.push(0x10);
            code.extend_from_slice(&leb_u32(0));
            func_body(&[], &code)
        }
        CallBehavior::InfiniteLoop => func_body(&[], &[0x03, 0x40, 0x0C, 0x00, 0x0B, 0x00]),
        CallBehavior::GrowMemoryPages(pages) => {
            let mut code = i32_const(pages);
            code.extend_from_slice(&[0x40, 0x00]);
            code.extend_from_slice(&i32_const(-1));
            code.push(0x46);
            code.extend_from_slice(&[0x04, 0x40, 0x00, 0x0B]);
            code.extend_from_slice(&i64_const(0));
            func_body(&[], &code)
        }
        CallBehavior::OversizedReturn(size) => {
            let packed = pack(1024, size);
            func_body(&[], &i64_const(i64::from_ne_bytes(packed.to_ne_bytes())))
        }
    }
}

fn build_plugin_wasm(
    abi_version: i32,
    export_start: bool,
    extra_import: Option<(&str, &str)>,
    behavior: CallBehavior,
) -> Vec<u8> {
    let mut wasm = vec![0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00];

    let uses_host_call = matches!(behavior, CallBehavior::HostCallAndReturn(_));
    let types = vec![
        func_type(&[], &[I32]),
        func_type(&[I32], &[I32]),
        func_type(&[I32, I32], &[I64]),
        func_type(&[], &[]),
    ];
    wasm.extend_from_slice(&wasm_section(1, &wasm_vec(&types)));

    let mut imports = Vec::new();
    let mut func_index_base: u32 = 0;
    if uses_host_call {
        let mut imp = wasm_name("olp");
        imp.extend_from_slice(&wasm_name("host_call"));
        imp.push(0x00);
        imp.extend_from_slice(&leb_u32(2));
        imports.push(imp);
        func_index_base += 1;
    }
    if let Some((m, n)) = extra_import {
        let mut imp = wasm_name(m);
        imp.extend_from_slice(&wasm_name(n));
        imp.push(0x00);
        imp.extend_from_slice(&leb_u32(3));
        imports.push(imp);
        func_index_base += 1;
    }
    if !imports.is_empty() {
        wasm.extend_from_slice(&wasm_section(2, &wasm_vec(&imports)));
    }

    let mut func_types = vec![leb_u32(0), leb_u32(1), leb_u32(2)];
    if export_start {
        func_types.push(leb_u32(3));
    }
    wasm.extend_from_slice(&wasm_section(3, &wasm_vec(&func_types)));
    wasm.extend_from_slice(&wasm_section(5, &wasm_vec(&[vec![0x00, 0x01]])));

    let mut global_cursor = vec![I32, 0x01];
    global_cursor.extend_from_slice(&i32_const(8192));
    global_cursor.push(0x0B);
    wasm.extend_from_slice(&wasm_section(6, &wasm_vec(&[global_cursor])));

    let mut exports = Vec::new();
    let mut add_export = |name: &str, kind: u8, idx: u32| {
        let mut e = wasm_name(name);
        e.push(kind);
        e.extend_from_slice(&leb_u32(idx));
        exports.push(e);
    };
    add_export("memory", 0x02, 0);
    add_export("olp_abi_version", 0x00, func_index_base);
    add_export("olp_alloc", 0x00, func_index_base + 1);
    add_export("olp_call", 0x00, func_index_base + 2);
    if export_start {
        add_export("_start", 0x00, func_index_base + 3);
    }
    wasm.extend_from_slice(&wasm_section(7, &wasm_vec(&exports)));

    let version_body = func_body(&[], &i32_const(abi_version));
    let alloc_body = func_body(
        &[(1, I32)],
        &[
            0x23, 0x00, 0x21, 0x01, 0x20, 0x01, 0x20, 0x00, 0x6A, 0x24, 0x00, 0x20, 0x01,
        ],
    );
    let mut data_segments = Vec::new();
    let call_body = encode_call_body(behavior, &mut data_segments);

    let mut bodies = vec![version_body, alloc_body, call_body];
    if export_start {
        bodies.push(func_body(&[], &[]));
    }
    wasm.extend_from_slice(&wasm_section(10, &wasm_vec(&bodies)));
    if !data_segments.is_empty() {
        wasm.extend_from_slice(&wasm_section(11, &wasm_vec(&data_segments)));
    }
    wasm
}

struct MockTransport {
    calls: AtomicUsize,
}

impl HttpTransport for MockTransport {
    fn send(&self, request: HttpRequest) -> HttpFuture<'_> {
        self.calls.fetch_add(1, Ordering::SeqCst);
        Box::pin(async move {
            Ok(HttpResponse {
                status: 200,
                header: std::collections::BTreeMap::new(),
                body: format!("echo:{}", request.url).into_bytes(),
            })
        })
    }
}

struct MemorySource {
    plugins: HashMap<String, InstalledPlugin>,
}

impl PluginSource for MemorySource {
    fn fetch<'a>(
        &'a self,
        digest: &'a str,
    ) -> olp_plugins::BoxFuture<'a, Result<InstalledPlugin, PluginError>> {
        let found = self.plugins.get(digest).cloned();
        Box::pin(async move {
            found.ok_or_else(|| PluginError::refuse(olp_plugins::CODE_NOT_INSTALLED, "not found"))
        })
    }
}

#[tokio::test]
async fn abi_v2_reactor_inspect_and_typed_calls_succeed() {
    let runtime = match WasmtimeRuntime::new(RuntimeLimits::default()) {
        Ok(rt) => rt,
        Err(err) => panic!("runtime init failed: {err}"),
    };

    let manifest_reply = br#"{"result":{"name":"demo-guardrail","version":"1.0.0","description":"Demo","origins":["https://api.example.com"],"capabilities":{"guardrail":true,"route_predicate":true}}}"#.to_vec();
    let wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::StaticJson(manifest_reply),
    );

    let manifest = match runtime.inspect(&wasm).await {
        Ok(m) => m,
        Err(err) => panic!("inspect failed: {err}"),
    };
    assert_eq!(manifest.name, "demo-guardrail");
    assert!(manifest.capabilities.guardrail);
    assert!(manifest.capabilities.route_predicate);

    let sign_reply = br#"{"result":{"headers":{"X-Signed":"sig-123"}}}"#.to_vec();
    let sign_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::StaticJson(sign_reply),
    );
    let loaded = match runtime.load(&sign_wasm).await {
        Ok(m) => m,
        Err(err) => panic!("load failed: {err}"),
    };
    let sign_res: olp_plugins::SignResult = match call_typed(
        loaded.as_ref(),
        CallOptions {
            method: "sign".to_owned(),
            ..CallOptions::default()
        },
        &SignRequest {
            profile: "custom".to_owned(),
            method: "POST".to_owned(),
            url: "https://api.example.com/v1/chat".to_owned(),
            credential: "secret".to_owned(),
            ..SignRequest::default()
        },
    )
    .await
    {
        Ok(res) => res,
        Err(err) => panic!("sign call failed: {err}"),
    };
    assert_eq!(
        sign_res.headers.get("X-Signed").map(String::as_str),
        Some("sig-123")
    );
}

#[tokio::test]
async fn rejects_wasi_command_wrong_abi_and_unknown_imports() {
    let runtime = match WasmtimeRuntime::new(RuntimeLimits::default()) {
        Ok(rt) => rt,
        Err(err) => panic!("runtime init failed: {err}"),
    };

    let command_wasm = build_plugin_wasm(
        ABI_VERSION,
        true,
        None,
        CallBehavior::StaticJson(b"{\"result\":null}".to_vec()),
    );
    let Err(err) = runtime.load(&command_wasm).await else {
        panic!("command module should be rejected");
    };
    assert_eq!(err.problem_code(), Some(CODE_MODULE_INVALID));

    let wrong_abi = build_plugin_wasm(
        1,
        false,
        None,
        CallBehavior::StaticJson(b"{\"result\":null}".to_vec()),
    );
    let Err(err) = runtime.load(&wrong_abi).await else {
        panic!("ABI v1 module should be rejected");
    };
    assert_eq!(err.problem_code(), Some(CODE_ABI_UNSUPPORTED));

    let bad_olp_import = build_plugin_wasm(
        ABI_VERSION,
        false,
        Some(("olp", "future_call")),
        CallBehavior::StaticJson(b"{\"result\":null}".to_vec()),
    );
    let Err(err) = runtime.load(&bad_olp_import).await else {
        panic!("unknown olp import should be rejected");
    };
    assert_eq!(err.problem_code(), Some(CODE_ABI_UNSUPPORTED));

    let bad_foreign_import = build_plugin_wasm(
        ABI_VERSION,
        false,
        Some(("env", "exec")),
        CallBehavior::StaticJson(b"{\"result\":null}".to_vec()),
    );
    let Err(err) = runtime.load(&bad_foreign_import).await else {
        panic!("unknown foreign import should be rejected");
    };
    assert_eq!(err.problem_code(), Some(CODE_MODULE_INVALID));
}

#[tokio::test]
async fn enforces_memory_limit_epoch_timeout_and_message_cap() {
    let limits = RuntimeLimits {
        memory_bytes: 64 << 20,
        timeout: Duration::from_millis(120),
        max_message_bytes: 1 << 20,
        max_instances_per_module: 4,
        epoch_tick: Duration::from_millis(15),
        ..RuntimeLimits::default()
    };
    let runtime = match WasmtimeRuntime::new(limits) {
        Ok(rt) => rt,
        Err(err) => panic!("runtime init failed: {err}"),
    };

    // 1. Memory cap: 1 initial page + 1024 pages = 1025 pages > 64 MiB (1024 pages)
    let oom_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::GrowMemoryPages(1024),
    );
    let oom_mod = match runtime.load(&oom_wasm).await {
        Ok(m) => m,
        Err(err) => panic!("oom module load failed: {err}"),
    };
    let Err(oom_err) = oom_mod
        .call_raw(
            CallOptions {
                method: "test".to_owned(),
                ..CallOptions::default()
            },
            None,
        )
        .await
    else {
        panic!("growing beyond 64 MiB must fail");
    };
    assert_eq!(oom_err.problem_code(), Some(CODE_FAILED));

    let loop_wasm = build_plugin_wasm(ABI_VERSION, false, None, CallBehavior::InfiniteLoop);
    let loop_mod = match runtime.load(&loop_wasm).await {
        Ok(m) => m,
        Err(err) => panic!("loop module load failed: {err}"),
    };
    let Err(timeout_err) = loop_mod
        .call_raw(
            CallOptions {
                method: "spin".to_owned(),
                ..CallOptions::default()
            },
            None,
        )
        .await
    else {
        panic!("infinite loop must time out");
    };
    assert_eq!(timeout_err.problem_code(), Some(CODE_TIMED_OUT));

    let big_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::OversizedReturn((1 << 20) + 1),
    );
    let big_mod = match runtime.load(&big_wasm).await {
        Ok(m) => m,
        Err(err) => panic!("big module load failed: {err}"),
    };
    let Err(cap_err) = big_mod
        .call_raw(
            CallOptions {
                method: "big".to_owned(),
                ..CallOptions::default()
            },
            None,
        )
        .await
    else {
        panic!("oversized reply must be rejected");
    };
    assert_eq!(cap_err.problem_code(), Some(CODE_FAILED));
}

#[tokio::test]
async fn host_call_enforces_http_origin_approval_and_log_capability() {
    let runtime = match WasmtimeRuntime::new(RuntimeLimits::default()) {
        Ok(rt) => rt,
        Err(err) => panic!("runtime init failed: {err}"),
    };
    let transport = Arc::new(MockTransport {
        calls: AtomicUsize::new(0),
    });

    let approved_req =
        br#"{"method":"http","params":{"method":"GET","url":"https://api.example.com/v1/token"}}"#
            .to_vec();
    let wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::HostCallAndReturn(approved_req),
    );
    let loaded = match runtime.load(&wasm).await {
        Ok(m) => m,
        Err(err) => panic!("load failed: {err}"),
    };

    let Err(no_http_err) = loaded
        .call_raw(
            CallOptions {
                method: "grant_refresh".to_owned(),
                ..CallOptions::default()
            },
            None,
        )
        .await
    else {
        panic!("http without grant must fail");
    };
    assert!(matches!(no_http_err, PluginError::Abi(ref e) if e.code == "unknown_method"));

    let Err(unapproved_err) = loaded
        .call_raw(
            CallOptions {
                method: "grant_refresh".to_owned(),
                http: Some(HttpGrant {
                    origins: vec!["https://other.example.com".to_owned()],
                    transport: Arc::clone(&transport) as Arc<dyn HttpTransport>,
                }),
                ..CallOptions::default()
            },
            None,
        )
        .await
    else {
        panic!("unapproved origin must fail");
    };
    assert!(matches!(unapproved_err, PluginError::Abi(ref e) if e.code == "origin_not_approved"));
    assert_eq!(transport.calls.load(Ordering::SeqCst), 0);

    let ok_val = match loaded
        .call_raw(
            CallOptions {
                method: "grant_refresh".to_owned(),
                http: Some(HttpGrant {
                    origins: vec!["https://api.example.com".to_owned()],
                    transport: Arc::clone(&transport) as Arc<dyn HttpTransport>,
                }),
                ..CallOptions::default()
            },
            None,
        )
        .await
    {
        Ok(v) => v,
        Err(err) => panic!("approved origin failed: {err}"),
    };
    assert_eq!(
        ok_val.get("status").and_then(serde_json::Value::as_u64),
        Some(200)
    );
    assert_eq!(transport.calls.load(Ordering::SeqCst), 1);

    let log_req =
        br#"{"method":"log","params":{"level":"info","message":"hello secret-token"}}"#.to_vec();
    let log_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::HostCallAndReturn(log_req),
    );
    let log_mod = match runtime.load(&log_wasm).await {
        Ok(m) => m,
        Err(err) => panic!("log module load failed: {err}"),
    };
    let log_outcome = log_mod
        .call_raw(
            CallOptions {
                method: "test".to_owned(),
                secrets: vec!["secret-token".to_owned()],
                ..CallOptions::default()
            },
            None,
        )
        .await;
    assert!(log_outcome.is_ok());
}

fn build_lru_test_source(pinned_digest: &str) -> MemorySource {
    let mut plugins = HashMap::new();
    let guardrail_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::StaticJson(br#"{"result":{"action":"allow"}}"#.to_vec()),
    );
    let predicate_wasm = build_plugin_wasm(
        ABI_VERSION,
        false,
        None,
        CallBehavior::StaticJson(br#"{"result":{"match":true}}"#.to_vec()),
    );
    plugins.insert(
        pinned_digest.to_owned(),
        InstalledPlugin {
            digest: pinned_digest.to_owned(),
            wasm_bytes: guardrail_wasm,
            manifest: Manifest {
                name: "pinned-guardrail".to_owned(),
                version: "1.0.0".to_owned(),
                capabilities: Capabilities {
                    guardrail: true,
                    route_predicate: false,
                },
                ..Manifest::default()
            },
        },
    );
    for idx in 0..20u8 {
        let digest = format!("{idx:064x}");
        plugins.insert(
            digest.clone(),
            InstalledPlugin {
                digest,
                wasm_bytes: predicate_wasm.clone(),
                manifest: Manifest {
                    name: format!("pred-{idx}"),
                    version: "1.0.0".to_owned(),
                    capabilities: Capabilities {
                        guardrail: false,
                        route_predicate: true,
                    },
                    ..Manifest::default()
                },
            },
        );
    }
    MemorySource { plugins }
}

#[tokio::test]
async fn host_lru_cache_and_guardrail_pin_refcounting_prevent_eviction() {
    let runtime = Arc::new(match WasmtimeRuntime::new(RuntimeLimits::default()) {
        Ok(rt) => rt,
        Err(err) => panic!("runtime init failed: {err}"),
    });
    let pinned_digest = "a".repeat(64);
    let host =
        PluginHost::with_capacity(runtime, Arc::new(build_lru_test_source(&pinned_digest)), 4);

    let pin1 = match host.pin_guardrail(&pinned_digest).await {
        Ok(pin) => pin,
        Err(err) => panic!("pin 1 failed: {err}"),
    };
    let pin2 = match host.pin_guardrail(&pinned_digest).await {
        Ok(pin) => pin,
        Err(err) => panic!("pin 2 failed: {err}"),
    };
    assert_eq!(host.pin_count(&pinned_digest), 2);
    assert!(host.pin_guardrail(&format!("{:064x}", 0u8)).await.is_err());

    let verdict = match host
        .guardrail(
            &pinned_digest,
            &GuardrailRequest {
                guardrail: "pii".to_owned(),
                phase: "input".to_owned(),
                request_id: "req-1".to_owned(),
                route: "default".to_owned(),
                segments: vec![GuardrailSegment {
                    id: "seg-1".to_owned(),
                    text: "hello".to_owned(),
                    ..GuardrailSegment::default()
                }],
            },
        )
        .await
    {
        Ok(v) => v,
        Err(err) => panic!("guardrail call failed: {err}"),
    };
    assert_eq!(verdict.action, "allow");

    for idx in 0..8u8 {
        let digest = format!("{idx:064x}");
        let matched = match host
            .route_predicate(
                &digest,
                &RoutePredicate {
                    route: "r".to_owned(),
                    selector: "s".to_owned(),
                    operation: "generation".to_owned(),
                    ..RoutePredicate::default()
                },
            )
            .await
        {
            Ok(m) => m,
            Err(err) => panic!("predicate failed: {err}"),
        };
        assert!(matched);
    }

    let cached = host.cached_digests();
    assert!(
        cached.contains(&pinned_digest),
        "pinned guardrail was evicted"
    );
    assert_eq!(cached.len(), 5);
    assert!(!cached.contains(&format!("{:064x}", 0u8)));
    assert!(cached.contains(&format!("{:064x}", 7u8)));

    drop(pin1);
    assert_eq!(host.pin_count(&pinned_digest), 1);
    assert!(host.cached_digests().contains(&pinned_digest));

    drop(pin2);
    assert_eq!(host.pin_count(&pinned_digest), 0);
    assert_eq!(host.cached_digests().len(), 4);
    assert!(!host.cached_digests().contains(&pinned_digest));
}

#[test]
fn signed_embedded_plugin_index_verifies_and_rejects_tampering() {
    let signed = match index::embedded() {
        Ok(s) => s,
        Err(err) => panic!("embedded plugin index failed verification: {err}"),
    };
    assert_eq!(signed.index.api_version, index::API_VERSION);
    assert_ne!(signed.index.plugins.len(), 0);
    assert_eq!(signed.sha256.len(), 64);

    let encoded = match index::encode(&signed.index) {
        Ok(bytes) => bytes,
        Err(err) => panic!("encode failed: {err}"),
    };
    let dev_key = match signing::parse_seed("BNHFPXb/+yFwldjgk+QqwBHjBKirR5WthosOdbN69EA=") {
        Ok(k) => k,
        Err(err) => panic!("parse seed failed: {err}"),
    };
    let sig = match signing::sign(&[], "test-2026a", &dev_key, &encoded) {
        Ok(s) => s,
        Err(err) => panic!("sign failed: {err}"),
    };
    let ring = match Keyring::new(vec![Key {
        id: "test-2026a".to_owned(),
        public: dev_key.verifying_key(),
    }]) {
        Ok(r) => r,
        Err(err) => panic!("keyring failed: {err}"),
    };
    let verified = match index::load(&encoded, &sig, &ring) {
        Ok(s) => s,
        Err(err) => panic!("load verified index failed: {err}"),
    };
    assert_eq!(verified.key_id, "test-2026a");

    let mut tampered = encoded;
    tampered[0] = b' ';
    assert!(index::load(&tampered, &sig, &ring).is_err());
}
