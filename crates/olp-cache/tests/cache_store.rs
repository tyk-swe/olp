use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use chrono::{DateTime, Duration as ChronoDuration, TimeZone, Utc};
use olp_cache::remote::{BoxFuture, CacheCommander, CmdArg, Remote, parse_server_run_id};
use olp_cache::{
    CacheError, CacheService, Entry, LOOKUP_SCRIPT, PUT_SCRIPT, Space, Store, Ticket, exact_lookup,
};
use olp_domain::cache::{Controls, Policy};
use olp_platform::coordination::{CommandError, LuaScript, SearchDocument};
use olp_platform::secrets::{AuthKey, KeyRing};
use redis::{ErrorKind, RedisError, Value};

#[derive(Default)]
struct FakeState {
    values: HashMap<String, String>,
    hashes: HashMap<String, HashMap<String, Vec<u8>>>,
    loaded_scripts: HashMap<String, String>,
    search_err: Option<CommandError>,
    search_err_once: Option<CommandError>,
    ft_create_calls: usize,
    evalsha_calls: usize,
    eval_calls: usize,
    distance_override: Option<String>,
}

struct FakeCacheCommander {
    state: Mutex<FakeState>,
}

impl FakeCacheCommander {
    fn new() -> Arc<Self> {
        Arc::new(Self {
            state: Mutex::new(FakeState::default()),
        })
    }

    fn run_script(
        state: &mut FakeState,
        source: &str,
        args: &[CmdArg],
    ) -> Result<Value, CommandError> {
        if source == LOOKUP_SCRIPT {
            let n: usize = args[2]
                .as_str()
                .and_then(|s| s.parse().ok())
                .ok_or_else(|| CommandError::rejected("invalid key count"))?;
            let keys = &args[3..3 + n];
            let script_params = &args[3 + n..];
            let mut generations = Vec::with_capacity(n);
            for (idx, key_arg) in keys.iter().enumerate() {
                let key = key_arg.as_str().unwrap_or_default().to_owned();
                let val = if let Some(existing) = state.values.get(&key) {
                    existing.clone()
                } else {
                    let fresh = script_params[idx].as_str().unwrap_or_default().to_owned();
                    state.values.insert(key, fresh.clone());
                    fresh
                };
                generations.push(val);
            }
            let suffix = generations.join(":");
            let base = script_params[n].as_str().unwrap_or_default();
            let space_digest = script_params[n + 1].as_str().unwrap_or_default();
            let read_flag = script_params[n + 2].as_str().unwrap_or_default();
            let key = format!("{base}:{suffix}");
            let bucket_input = format!("{space_digest}:{suffix}");
            let bucket = LuaScript::new(&bucket_input).sha1().to_owned();
            let entry = if read_flag == "1" {
                state
                    .hashes
                    .get(&key)
                    .and_then(|h| h.get("sealed"))
                    .and_then(|b| String::from_utf8(b.clone()).ok())
                    .unwrap_or_default()
            } else {
                String::new()
            };
            let mut reply = vec![
                Value::SimpleString(key),
                Value::SimpleString(bucket),
                Value::SimpleString(entry),
            ];
            for g in generations {
                reply.push(Value::SimpleString(g));
            }
            return Ok(Value::Array(reply));
        }
        if source == PUT_SCRIPT {
            let key = args[3].as_str().unwrap_or_default().to_owned();
            let mut hash = HashMap::new();
            hash.insert("sealed".to_owned(), args[4].as_bytes().to_vec());
            hash.insert("bucket".to_owned(), args[6].as_bytes().to_vec());
            if !args[7].as_bytes().is_empty() {
                hash.insert("vector".to_owned(), args[7].as_bytes().to_vec());
            }
            state.hashes.insert(key, hash);
            return Ok(Value::Int(1));
        }
        Err(CommandError::rejected("unsupported script"))
    }
}

impl CacheCommander for FakeCacheCommander {
    fn execute_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Value, CommandError>> {
        Box::pin(async move {
            let mut state = self
                .state
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            let cmd = args[0].as_str().unwrap_or_default();
            match cmd {
                "EVALSHA" => {
                    state.evalsha_calls += 1;
                    let sha = args[1].as_str().unwrap_or_default().to_owned();
                    if let Some(source) = state.loaded_scripts.get(&sha).cloned() {
                        return Self::run_script(&mut state, &source, args);
                    }
                    Err(CommandError::from_redis(RedisError::from((
                        ErrorKind::Extension,
                        "NOSCRIPT",
                        "NOSCRIPT No matching script. Please use EVAL.".to_owned(),
                    ))))
                }
                "EVAL" => {
                    state.eval_calls += 1;
                    let source = args[1].as_str().unwrap_or_default().to_owned();
                    let sha = LuaScript::new(&source).sha1().to_owned();
                    state.loaded_scripts.insert(sha, source.clone());
                    Self::run_script(&mut state, &source, args)
                }
                "FT.CREATE" => {
                    state.ft_create_calls += 1;
                    Ok(Value::SimpleString("OK".to_owned()))
                }
                "HGET" => {
                    let key = args[1].as_str().unwrap_or_default();
                    let field = args[2].as_str().unwrap_or_default();
                    Ok(state
                        .hashes
                        .get(key)
                        .and_then(|h| h.get(field))
                        .map_or(Value::Nil, |v| Value::BulkString(v.clone())))
                }
                "SET" => {
                    let key = args[1].as_str().unwrap_or_default().to_owned();
                    let val = args[2].as_str().unwrap_or_default().to_owned();
                    state.values.insert(key, val);
                    Ok(Value::SimpleString("OK".to_owned()))
                }
                "MGET" => {
                    let reply = args[1..]
                        .iter()
                        .map(|arg| {
                            let k = arg.as_str().unwrap_or_default();
                            state
                                .values
                                .get(k)
                                .map_or(Value::Nil, |v| Value::SimpleString(v.clone()))
                        })
                        .collect();
                    Ok(Value::Array(reply))
                }
                _ => Err(CommandError::rejected("unsupported command")),
            }
        })
    }

    fn search_args<'a>(
        &'a self,
        args: &'a [CmdArg],
    ) -> BoxFuture<'a, Result<Vec<SearchDocument>, CommandError>> {
        Box::pin(async move {
            let mut state = self
                .state
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if let Some(err) = state.search_err_once.take() {
                return Err(err);
            }
            if let Some(err) = state.search_err.take() {
                return Err(err);
            }
            let query = args[1].as_str().unwrap_or_default();
            let start = query
                .find('{')
                .ok_or_else(|| CommandError::rejected("bad query"))?;
            let end = query
                .find('}')
                .ok_or_else(|| CommandError::rejected("bad query"))?;
            let bucket = &query.as_bytes()[start + 1..end];
            let score = state
                .distance_override
                .clone()
                .unwrap_or_else(|| "0".to_owned());
            let mut docs = Vec::new();
            for (key, hash) in &state.hashes {
                if hash.get("bucket").map(Vec::as_slice) == Some(bucket)
                    && hash.get("vector").is_some_and(|v| !v.is_empty())
                {
                    let mut fields = HashMap::new();
                    fields.insert("__vector_score".to_owned(), score.clone());
                    docs.push(SearchDocument {
                        key: key.clone(),
                        fields,
                    });
                }
            }
            Ok(docs)
        })
    }
}

fn build_store(client: Arc<FakeCacheCommander>, now: &Arc<Mutex<DateTime<Utc>>>) -> Store {
    let ring = match KeyRing::from_raw_keys(1, &[(1, [0x01; 32])]) {
        Ok(r) => Arc::new(r),
        Err(err) => panic!("keyring failed: {err}"),
    };
    let auth = Arc::new(AuthKey::new(&[b'k'; 32], "installation"));
    let clock_ref = Arc::clone(now);
    let clock: Arc<dyn Fn() -> DateTime<Utc> + Send + Sync> = Arc::new(move || {
        *clock_ref
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    });
    Store::with_clock(client, ring, auth, "installation", clock)
}

fn test_clock() -> Arc<Mutex<DateTime<Utc>>> {
    Arc::new(Mutex::new(
        Utc.with_ymd_and_hms(2026, 5, 1, 12, 0, 0)
            .single()
            .unwrap_or(Utc::now()),
    ))
}

#[tokio::test]
async fn exact_kv_enforces_no_store_max_entry_and_scope_isolation() {
    let now = test_clock();
    let client = FakeCacheCommander::new();
    let store = build_store(client, &now);
    let policy = Policy {
        mode: "exact".to_owned(),
        ttl_seconds: 60,
        max_entry_bytes: 1024,
        ..Policy::default()
    };
    let space_a = Space {
        project: "proj-1".to_owned(),
        route: "route-1".to_owned(),
        named_route: String::new(),
        scope: "key-a".to_owned(),
        fingerprint: "fp-1".to_owned(),
    };
    let space_b = Space {
        scope: "key-b".to_owned(),
        ..space_a.clone()
    };

    let Ok(ticket) = store.begin(&space_a, br#"{"q":"hello"}"#).await else {
        panic!("begin failed");
    };
    let Ok(entry) = Entry::with_body(b"response-a".to_vec(), r#"{"upstream_model":"gpt-4"}"#)
    else {
        panic!("entry build failed");
    };
    let no_store_ctrl = Controls {
        no_store: true,
        ..Controls::default()
    };
    assert_eq!(
        store
            .put(&ticket, entry.clone(), &policy, &no_store_ctrl, None)
            .await,
        Err(CacheError::NotStored)
    );
    let Ok(oversized) = Entry::with_body(vec![b'x'; 2048], "{}") else {
        panic!("oversized entry failed");
    };
    assert_eq!(
        store
            .put(&ticket, oversized, &policy, &Controls::default(), None)
            .await,
        Err(CacheError::NotStored)
    );
    assert!(
        store
            .put(&ticket, entry, &policy, &Controls::default(), None)
            .await
            .is_ok()
    );

    let Ok((_, hit)) = store
        .lookup(&space_a, br#"{"q":"hello"}"#, &Controls::default())
        .await
    else {
        panic!("lookup failed");
    };
    assert_eq!(
        hit.as_ref().map(|e| e.body.as_slice()),
        Some(b"response-a".as_slice())
    );
    let Ok((_, other_scope)) = store
        .lookup(&space_b, br#"{"q":"hello"}"#, &Controls::default())
        .await
    else {
        panic!("lookup other scope failed");
    };
    assert!(other_scope.is_none());
}

#[tokio::test]
async fn exact_kv_enforces_ttl_clamping_max_age_and_no_cache() {
    let now = test_clock();
    let client = FakeCacheCommander::new();
    let store = build_store(client, &now);
    let policy = Policy {
        mode: "exact".to_owned(),
        ttl_seconds: 60,
        max_entry_bytes: 1024,
        ..Policy::default()
    };
    let space = Space {
        project: "proj-1".to_owned(),
        route: "route-1".to_owned(),
        named_route: String::new(),
        scope: "key-a".to_owned(),
        fingerprint: "fp-1".to_owned(),
    };
    let Ok(ticket) = store.begin(&space, br#"{"q":"hello"}"#).await else {
        panic!("begin failed");
    };
    let Ok(entry) = Entry::with_body(b"response-a".to_vec(), "{}") else {
        panic!("entry failed");
    };
    let ttl_ctrl = Controls {
        ttl: Some(30),
        ..Controls::default()
    };
    assert!(
        store
            .put(&ticket, entry, &policy, &ttl_ctrl, None)
            .await
            .is_ok()
    );

    let no_cache_ctrl = Controls {
        no_cache: true,
        ..Controls::default()
    };
    let Ok(no_cache_outcome) =
        exact_lookup(&store, &space, br#"{"q":"hello"}"#, &no_cache_ctrl).await
    else {
        panic!("exact_lookup no_cache failed");
    };
    assert!(no_cache_outcome.entry.is_none());

    *now.lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) += ChronoDuration::seconds(15);
    let max_age_ctrl = Controls {
        max_age: Some(10),
        ..Controls::default()
    };
    let Ok((_, max_age_miss)) = store
        .lookup(&space, br#"{"q":"hello"}"#, &max_age_ctrl)
        .await
    else {
        panic!("max-age lookup failed");
    };
    assert!(max_age_miss.is_none());

    *now.lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner) += ChronoDuration::seconds(20);
    let Ok((_, expired)) = store
        .lookup(&space, br#"{"q":"hello"}"#, &Controls::default())
        .await
    else {
        panic!("expired lookup failed");
    };
    assert!(expired.is_none());
}

fn semantic_setup() -> (Arc<FakeCacheCommander>, Store, Space, Policy) {
    let now = test_clock();
    let client = FakeCacheCommander::new();
    let store = build_store(Arc::clone(&client), &now);
    let space = Space {
        project: "project".to_owned(),
        route: "route".to_owned(),
        named_route: "named".to_owned(),
        scope: "key".to_owned(),
        fingerprint: "caller".to_owned(),
    };
    let policy = Policy {
        mode: "semantic".to_owned(),
        embedding_route: "embeddings".to_owned(),
        allow_unsealed_vectors: true,
        ttl_seconds: 60,
        similarity_threshold: 0.95,
        ..Policy::default()
    };
    (client, store, space, policy)
}

#[tokio::test]
async fn semantic_nearest_caches_index_and_recovers_missing_index() {
    let (client, store, space, policy) = semantic_setup();
    let vector = [1.0_f32, 0.0_f32];
    let Ok(mut stored) = CacheService::begin(&store, &space, b"first").await else {
        panic!("begin failed");
    };
    stored.vector_space = "embed".to_owned();
    let Ok(entry) = Entry::with_body(b"answer".to_vec(), "{}") else {
        panic!("entry failed");
    };
    assert!(
        CacheService::put(
            &store,
            &stored,
            entry,
            &policy,
            &Controls::default(),
            Some(&vector)
        )
        .await
        .is_ok()
    );
    {
        let st = client
            .state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        assert_eq!(st.eval_calls, 2);
        assert_eq!(st.evalsha_calls, 2);
        assert_eq!(st.ft_create_calls, 1);
    }

    let Ok(mut ticket) = store.begin(&space, b"similar").await else {
        panic!("begin similar failed");
    };
    ticket.vector_space = "embed".to_owned();
    let Ok(hit) = store
        .nearest(&ticket, &vector, &policy, &Controls::default())
        .await
    else {
        panic!("nearest failed");
    };
    assert_eq!(
        hit.as_ref().map(|(e, _)| e.body.as_slice()),
        Some(b"answer".as_slice())
    );

    client
        .state
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .search_err_once = Some(CommandError::from_redis(RedisError::from((
        ErrorKind::Extension,
        "ERR",
        "Index with name 'olp:installation:cache:vectors:2' not found in database 0".to_owned(),
    ))));
    let Ok(recovered) = store
        .nearest(&ticket, &vector, &policy, &Controls::default())
        .await
    else {
        panic!("missing index recovery failed");
    };
    assert_eq!(
        recovered.as_ref().map(|(e, _)| e.body.as_slice()),
        Some(b"answer".as_slice())
    );
    assert_eq!(
        client
            .state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .ft_create_calls,
        2
    );
}

#[tokio::test]
async fn semantic_nearest_rejects_timeouts_bare_tickets_and_purged_generations() {
    let (client, store, space, policy) = semantic_setup();
    let vector = [1.0_f32, 0.0_f32];
    let Ok(mut stored) = store.begin(&space, b"first").await else {
        panic!("begin failed");
    };
    stored.vector_space = "embed".to_owned();
    let Ok(entry) = Entry::with_body(b"answer".to_vec(), "{}") else {
        panic!("entry failed");
    };
    assert!(
        store
            .put(&stored, entry, &policy, &Controls::default(), Some(&vector))
            .await
            .is_ok()
    );
    let Ok(mut ticket) = store.begin(&space, b"similar").await else {
        panic!("begin similar failed");
    };
    ticket.vector_space = "embed".to_owned();

    client
        .state
        .lock()
        .unwrap_or_else(std::sync::PoisonError::into_inner)
        .search_err_once = Some(CommandError::timeout());
    assert_eq!(
        store
            .nearest(&ticket, &vector, &policy, &Controls::default())
            .await,
        Err(CacheError::Unavailable)
    );
    assert_eq!(
        client
            .state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
            .ft_create_calls,
        1
    );

    let bare = Ticket {
        key: ticket.key.clone(),
        bucket: ticket.bucket.clone(),
        vector_space: ticket.vector_space.clone(),
        generation_keys: Vec::new(),
        generation_values: Vec::new(),
    };
    assert_eq!(
        store
            .nearest(&bare, &vector, &policy, &Controls::default())
            .await,
        Ok(None)
    );
    assert_eq!(
        store.purge("invalid", "x").await,
        Err(CacheError::InvalidPurgeScope)
    );
    assert!(store.purge("project", &space.project).await.is_ok());
    assert_eq!(
        store
            .nearest(&ticket, &vector, &policy, &Controls::default())
            .await,
        Ok(None)
    );
}

#[tokio::test]
async fn remote_run_id_parser_and_close_rejection() {
    assert_eq!(
        parse_server_run_id("# Server\r\nredis_version:7.2\r\nrun_id:abc123def\r\n"),
        Some("abc123def")
    );
    assert_eq!(parse_server_run_id("# Server\r\nrun_id:\r\n"), None);

    let remote = match Remote::new("redis://127.0.0.1:6379", None, None) {
        Ok(r) => r,
        Err(err) => panic!("Remote::new failed: {err}"),
    };
    remote.close().await;
    let res = remote.execute_args(&[CmdArg::from("PING")]).await;
    assert!(res.is_err());
}
