use std::collections::{BTreeMap, HashMap};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use chrono::{DateTime, Utc};
use http::{HeaderValue, Method, StatusCode, header};
use olp_platform::egress::IdentityHttpClient;
use tokio::sync::Mutex as AsyncMutex;
use url::Url;

use super::config::WorkloadError;
use super::jwk::{ParsedJwk, parse_keys};

const FRESH_TTL: Duration = Duration::from_secs(60);
const RETRY_BACKOFF: Duration = Duration::from_secs(15);
const STALE_MAX_AGE: Duration = Duration::from_secs(300);

pub async fn fetch(
    client: &IdentityHttpClient,
    raw_url: &str,
) -> Result<BTreeMap<String, ParsedJwk>, WorkloadError> {
    let url = Url::parse(raw_url).map_err(|_| WorkloadError::Keys)?;
    let mut request = reqwest::Request::new(Method::GET, url);
    request
        .headers_mut()
        .insert(header::ACCEPT, HeaderValue::from_static("application/json"));
    let (status, body) = client
        .execute_bounded(request)
        .await
        .map_err(|_| WorkloadError::Keys)?;
    if status != StatusCode::OK {
        return Err(WorkloadError::Keys);
    }
    parse_keys(&body)
}

#[derive(Default)]
struct KeyCacheState {
    url: String,
    keys: Option<BTreeMap<String, ParsedJwk>>,
    fetched: Option<DateTime<Utc>>,
    attempted: Option<DateTime<Utc>>,
}

struct KeyCacheEntry {
    state: Mutex<KeyCacheState>,
    fetching: Arc<AsyncMutex<()>>,
}

impl KeyCacheEntry {
    fn new() -> Self {
        Self {
            state: Mutex::new(KeyCacheState::default()),
            fetching: Arc::new(AsyncMutex::new(())),
        }
    }

    async fn refresh(&self, client: &IdentityHttpClient, url: &str, now: DateTime<Utc>) {
        {
            let Ok(mut state) = self.state.lock() else {
                return;
            };
            let within_backoff = state
                .attempted
                .is_some_and(|at| elapsed(now, at) < RETRY_BACKOFF);
            if state.url != url || within_backoff {
                return;
            }
            state.attempted = Some(now);
        }
        let Ok(keys) = fetch(client, url).await else {
            return;
        };
        if let Ok(mut state) = self.state.lock()
            && state.url == url
        {
            state.keys = Some(keys);
            state.fetched = Some(now);
        }
    }
}

pub struct JwksCache {
    client: IdentityHttpClient,
    issuers: Mutex<HashMap<String, Arc<KeyCacheEntry>>>,
}

impl JwksCache {
    pub fn new(client: IdentityHttpClient) -> Self {
        Self {
            client,
            issuers: Mutex::new(HashMap::new()),
        }
    }

    pub async fn keys(
        &self,
        id: &str,
        url: &str,
        kid: &str,
        now: DateTime<Utc>,
    ) -> Result<BTreeMap<String, ParsedJwk>, WorkloadError> {
        let entry = self.get_or_insert_and_evict(id, now);
        let (keys, fetched, attempted) = {
            let mut state = entry.state.lock().map_err(|_| WorkloadError::Keys)?;
            if state.url != url {
                url.clone_into(&mut state.url);
                state.keys = None;
                state.fetched = None;
                state.attempted = None;
            }
            (state.keys.clone(), state.fetched, state.attempted)
        };
        let known = keys.as_ref().is_some_and(|map| map.contains_key(kid));
        if known
            && let Some(fetched_at) = fetched
            && elapsed(now, fetched_at) < FRESH_TTL
            && let Some(map) = keys
        {
            return Ok(map);
        }
        let retry_ready = attempted.is_none_or(|at| elapsed(now, at) >= RETRY_BACKOFF);
        if retry_ready {
            if known
                && let Some(fetched_at) = fetched
                && elapsed(now, fetched_at) < STALE_MAX_AGE
                && let Some(map) = keys
            {
                if let Ok(permit) = Arc::clone(&entry.fetching).try_lock_owned() {
                    let entry_bg = Arc::clone(&entry);
                    let client_bg = self.client.clone();
                    let url_bg = url.to_owned();
                    tokio::spawn(async move {
                        let _guard = permit;
                        entry_bg.refresh(&client_bg, &url_bg, now).await;
                    });
                }
                return Ok(map);
            }
            let _guard = entry.fetching.lock().await;
            entry.refresh(&self.client, url, now).await;
        }
        let state = entry.state.lock().map_err(|_| WorkloadError::Keys)?;
        if state.url != url {
            return Err(WorkloadError::Keys);
        }
        let Some(fetched_at) = state.fetched else {
            return Err(WorkloadError::Keys);
        };
        if elapsed(now, fetched_at) >= STALE_MAX_AGE {
            return Err(WorkloadError::Keys);
        }
        state.keys.clone().ok_or(WorkloadError::Keys)
    }

    fn get_or_insert_and_evict(&self, id: &str, now: DateTime<Utc>) -> Arc<KeyCacheEntry> {
        let Ok(mut map) = self.issuers.lock() else {
            return Arc::new(KeyCacheEntry::new());
        };
        map.retain(|issuer, candidate| {
            if issuer == id {
                return true;
            }
            let Ok(state) = candidate.state.try_lock() else {
                return true;
            };
            let is_expired = if state.keys.is_some() {
                state
                    .fetched
                    .is_some_and(|at| elapsed(now, at) >= STALE_MAX_AGE)
            } else {
                state
                    .attempted
                    .is_some_and(|at| elapsed(now, at) >= STALE_MAX_AGE)
            };
            if is_expired && candidate.fetching.try_lock().is_ok() {
                return false;
            }
            true
        });
        Arc::clone(
            map.entry(id.to_owned())
                .or_insert_with(|| Arc::new(KeyCacheEntry::new())),
        )
    }
}

fn elapsed(now: DateTime<Utc>, since: DateTime<Utc>) -> Duration {
    (now - since).to_std().unwrap_or(Duration::ZERO)
}
