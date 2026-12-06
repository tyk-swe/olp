use std::collections::VecDeque;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use sha2::{Digest, Sha256};

use super::client::{ConnectionOptions, EgressClient, FingerprintConfig};
use super::policy::{EgressError, Policy};

struct PoolEntry {
    key: [u8; 32],
    scope_key: String,
    client: Arc<EgressClient>,
}

pub struct ScopedTransportPool {
    policy: Policy,
    capacity: usize,
    entries: Mutex<VecDeque<PoolEntry>>,
}

impl ScopedTransportPool {
    pub fn new(policy: Policy, capacity: usize) -> Result<Self, EgressError> {
        if !(1..=4096).contains(&capacity) {
            return Err(EgressError::ConnectionConfig(
                "scoped transport pool capacity must be between 1 and 4096".to_owned(),
            ));
        }
        Ok(Self {
            policy,
            capacity,
            entries: Mutex::new(VecDeque::with_capacity(capacity)),
        })
    }

    pub fn client(
        &self,
        scope_key: &str,
        cfg: &FingerprintConfig,
        options: Option<&ConnectionOptions>,
        secret: &[u8],
        response_timeout: Option<Duration>,
    ) -> Result<Arc<EgressClient>, EgressError> {
        validate_scope_key(scope_key)?;
        let cache_key = compute_scope_cache_key(
            scope_key,
            &self.policy,
            cfg,
            options,
            secret,
            response_timeout,
        );

        {
            let mut guard = self.lock_entries();
            if let Some(pos) = guard.iter().position(|e| e.key == cache_key)
                && let Some(entry) = guard.remove(pos)
            {
                let client = Arc::clone(&entry.client);
                guard.push_front(entry);
                return Ok(client);
            }
        }

        let built = Arc::new(
            self.policy
                .build_client(cfg, options, secret, response_timeout)?,
        );

        let mut guard = self.lock_entries();
        if let Some(pos) = guard.iter().position(|e| e.key == cache_key)
            && let Some(entry) = guard.remove(pos)
        {
            let client = Arc::clone(&entry.client);
            guard.push_front(entry);
            return Ok(client);
        }
        if guard.len() >= self.capacity {
            guard.pop_back();
        }
        guard.push_front(PoolEntry {
            key: cache_key,
            scope_key: scope_key.to_owned(),
            client: Arc::clone(&built),
        });
        drop(guard);
        Ok(built)
    }

    pub fn evict_scope(&self, scope_key: &str) {
        if scope_key.is_empty() {
            return;
        }
        let mut guard = self.lock_entries();
        guard.retain(|entry| entry.scope_key != scope_key);
    }

    pub fn close_idle_connections(&self) {
        let mut guard = self.lock_entries();
        guard.clear();
    }

    pub fn len(&self) -> usize {
        self.lock_entries().len()
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    fn lock_entries(&self) -> std::sync::MutexGuard<'_, VecDeque<PoolEntry>> {
        self.entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

pub fn validate_scope_key(scope_key: &str) -> Result<(), EgressError> {
    if scope_key.is_empty()
        || scope_key.len() > 1024
        || scope_key.trim() != scope_key
        || scope_key.contains(['\r', '\n', '\0'])
    {
        return Err(EgressError::ConnectionConfig(
            "transport scope key must be a nonempty opaque identity of at most 1024 bytes"
                .to_owned(),
        ));
    }
    Ok(())
}

fn compute_scope_cache_key(
    scope_key: &str,
    policy: &Policy,
    cfg: &FingerprintConfig,
    options: Option<&ConnectionOptions>,
    secret: &[u8],
    response_timeout: Option<Duration>,
) -> [u8; 32] {
    let mut hasher = Sha256::new();
    hash_str(&mut hasher, scope_key);
    for net in &policy.allowed_networks {
        hash_str(&mut hasher, &net.to_string());
    }
    hasher.update([0xff]);
    for host in &policy.plain_http_hosts {
        hash_str(&mut hasher, &host.to_ascii_lowercase());
    }
    hasher.update([0xfe]);
    hash_str(&mut hasher, cfg.profile.as_str());
    hash_str(&mut hasher, &cfg.header_order_key);
    let order_ptr = cfg
        .header_order
        .as_ref()
        .map_or(0usize, |order| Arc::as_ptr(order).cast::<()>() as usize);
    if cfg.header_order_key.is_empty() {
        hasher.update((order_ptr as u64).to_be_bytes());
    }
    hasher.update([
        u8::from(cfg.disable_compression),
        u8::from(cfg.raw_redirects),
    ]);
    if let Some(opts) = options
        && let Ok(serialized) = serde_json::to_vec(opts)
    {
        hasher.update((serialized.len() as u64).to_be_bytes());
        hasher.update(&serialized);
    }
    let secret_digest = Sha256::digest(secret);
    hasher.update(secret_digest);
    let timeout_nanos = response_timeout.map_or(0u128, |d| d.as_nanos());
    hasher.update(timeout_nanos.to_be_bytes());
    hasher.finalize().into()
}

fn hash_str(hasher: &mut Sha256, value: &str) {
    hasher.update((value.len() as u64).to_be_bytes());
    hasher.update(value.as_bytes());
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn isolates_scopes_evicts_lru_and_distinguishes_config_dimensions() {
        let Ok(pool) = ScopedTransportPool::new(Policy::default(), 2) else {
            panic!("pool creation");
        };
        let cfg = FingerprintConfig::default();

        let Ok(first) = pool.client("scope-a", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-a");
        };
        let Ok(second) = pool.client("scope-b", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-b");
        };
        assert!(!Arc::ptr_eq(&first, &second));

        let Ok(first_again) = pool.client("scope-a", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-a cached");
        };
        assert!(Arc::ptr_eq(&first, &first_again));

        let Ok(_third) = pool.client("scope-c", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-c");
        };
        assert_eq!(pool.len(), 2);

        let Ok(first_still_hot) =
            pool.client("scope-a", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-a still hot");
        };
        assert!(Arc::ptr_eq(&first, &first_still_hot));

        let Ok(second_rebuilt) =
            pool.client("scope-b", &cfg, None, &[], Some(Duration::from_secs(1)))
        else {
            panic!("scope-b rebuilt");
        };
        assert!(!Arc::ptr_eq(&second, &second_rebuilt));

        pool.evict_scope("scope-a");
        assert_eq!(pool.len(), 1);
        assert!(validate_scope_key("").is_err());
        assert!(validate_scope_key("bad\nscope").is_err());
    }
}
