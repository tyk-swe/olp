use std::collections::HashMap;
use std::sync::Mutex;
use std::time::Instant;

use crate::auth::BoxFuture;
use crate::mcp::sessions::{
    Certification, IDLE_TIMEOUT, MAX_PER_KEY, SessionBinding, SessionError, SessionRecord,
    SessionStore,
};

#[derive(Debug)]
struct MemorySessionEntry {
    record: SessionRecord,
    expires_at: Instant,
}

#[derive(Debug, Default)]
pub struct MemorySessionStore {
    inner: Mutex<HashMap<String, MemorySessionEntry>>,
}

impl MemorySessionStore {
    pub fn new() -> Self {
        Self::default()
    }

    fn key(binding: &SessionBinding, id: &str) -> String {
        format!(
            "{}:{}",
            binding.principal.capacity_scope(),
            binding.member(id)
        )
    }
}

impl SessionStore for MemorySessionStore {
    fn create<'a>(
        &'a self,
        record: &'a SessionRecord,
    ) -> BoxFuture<'a, Result<bool, SessionError>> {
        Box::pin(async move {
            let now = Instant::now();
            let mut guard = self
                .inner
                .lock()
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            guard.retain(|_, entry| entry.expires_at > now);
            let cap_scope = record.binding.principal.capacity_scope();
            let live_count = guard
                .values()
                .filter(|entry| entry.record.binding.principal.capacity_scope() == cap_scope)
                .count();
            if live_count >= MAX_PER_KEY {
                return Ok(false);
            }
            let key = Self::key(&record.binding, &record.id);
            guard.insert(
                key,
                MemorySessionEntry {
                    record: record.clone(),
                    expires_at: now + IDLE_TIMEOUT,
                },
            );
            Ok(true)
        })
    }

    fn access<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<Option<SessionRecord>, SessionError>> {
        Box::pin(async move {
            let now = Instant::now();
            let mut guard = self
                .inner
                .lock()
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            let key = Self::key(binding, id);
            let Some(entry) = guard.get_mut(&key) else {
                return Ok(None);
            };
            if entry.expires_at <= now {
                guard.remove(&key);
                return Ok(None);
            }
            if entry.record.binding != *binding {
                return Ok(None);
            }
            entry.expires_at = now + IDLE_TIMEOUT;
            Ok(Some(entry.record.clone()))
        })
    }

    fn initialize<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<(), SessionError>> {
        Box::pin(async move {
            let mut guard = self
                .inner
                .lock()
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            if let Some(entry) = guard.get_mut(&Self::key(binding, id)) {
                entry.record.initialized = true;
            }
            Ok(())
        })
    }

    fn certify<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
        server_id: &'a str,
        state: Certification,
    ) -> BoxFuture<'a, Result<bool, SessionError>> {
        Box::pin(async move {
            let mut guard = self
                .inner
                .lock()
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            if let Some(entry) = guard.get_mut(&Self::key(binding, id)) {
                entry
                    .record
                    .certifications
                    .insert(server_id.to_owned(), state);
                return Ok(true);
            }
            Ok(false)
        })
    }

    fn delete<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<bool, SessionError>> {
        Box::pin(async move {
            let mut guard = self
                .inner
                .lock()
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            Ok(guard.remove(&Self::key(binding, id)).is_some())
        })
    }
}
