use std::collections::{BTreeMap, HashMap};
use std::sync::Arc;
use std::time::Duration;

use olp_domain::authority::Authority;
use olp_platform::coordination::{Client as CoordinationClient, LuaScript};
use rand::Rng;
use sha2::{Digest, Sha256};
use thiserror::Error;

use crate::auth::BoxFuture;

pub const IDLE_TIMEOUT: Duration = Duration::from_mins(15);
pub const MAX_PER_KEY: usize = 64;
const SESSION_ID_RANDOM_SIZE: usize = 32;

const SESSION_CREATE_LUA: &str = include_str!("scripts/session_create.lua");
const SESSION_TOUCH_LUA: &str = include_str!("scripts/session_touch.lua");
const SESSION_INITIALIZE_LUA: &str = include_str!("scripts/session_initialize.lua");
const SESSION_DELETE_LUA: &str = include_str!("scripts/session_delete.lua");
const SESSION_CERTIFY_LUA: &str = include_str!("scripts/session_certify.lua");

#[derive(Debug, Error)]
pub enum SessionError {
    #[error("session namespace must be 1-128 ASCII letters, digits, ':', '_' or '-'")]
    InvalidNamespace,
    #[error("malformed session state in the shared store")]
    MalformedState,
    #[error("session store unavailable: {0}")]
    Unavailable(String),
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct PrincipalIdentity {
    pub id: String,
    pub issuer: String,
    pub lookup_id: String,
    pub workload_digest: String,
    pub end_user_digest: String,
    pub delegation_agent: String,
    pub delegation_token: String,
    pub task_capability: String,
}

impl PrincipalIdentity {
    pub fn of(authority: &Authority) -> Self {
        let capability = authority
            .task_capability
            .as_ref()
            .map(|c| c.digest.clone())
            .unwrap_or_default();
        Self {
            id: authority.id.clone(),
            issuer: authority.issuer.clone(),
            lookup_id: authority.lookup_id.clone(),
            workload_digest: authority.workload_digest.clone(),
            end_user_digest: verified_end_user(authority).to_owned(),
            delegation_agent: authority.delegation_agent_id.clone(),
            delegation_token: authority.delegation_token_digest.clone(),
            task_capability: capability,
        }
    }

    pub fn capacity_scope(&self) -> String {
        principal_scope(&[
            &self.id,
            &self.issuer,
            &self.lookup_id,
            &self.workload_digest,
        ])
    }

    pub fn scope(&self) -> String {
        if !self.task_capability.is_empty() {
            return principal_scope(&[
                &self.id,
                &self.issuer,
                &self.lookup_id,
                &self.workload_digest,
                &self.end_user_digest,
                &self.delegation_agent,
                &self.delegation_token,
                &self.task_capability,
            ]);
        }
        if self.end_user_digest.is_empty() && self.delegation_token.is_empty() {
            return self.capacity_scope();
        }
        if self.delegation_token.is_empty() {
            return principal_scope(&[
                &self.id,
                &self.issuer,
                &self.lookup_id,
                &self.workload_digest,
                &self.end_user_digest,
            ]);
        }
        principal_scope(&[
            &self.id,
            &self.issuer,
            &self.lookup_id,
            &self.workload_digest,
            &self.end_user_digest,
            &self.delegation_agent,
            &self.delegation_token,
        ])
    }
}

pub fn verified_end_user(authority: &Authority) -> &str {
    if authority.workload_issuer_id.is_none() && authority.task_capability.is_none() {
        return "";
    }
    &authority.end_user_digest
}

fn principal_scope(parts: &[&str]) -> String {
    let mut hasher = Sha256::new();
    for part in parts {
        let mut len = part.len() as u64;
        let mut buf = [0_u8; 10];
        let mut idx = 0;
        while len >= 0x80 {
            let low = u8::try_from(len & 0x7f).unwrap_or(0);
            buf[idx] = low | 0x80;
            len >>= 7;
            idx += 1;
        }
        buf[idx] = u8::try_from(len).unwrap_or(0);
        hasher.update(&buf[..=idx]);
        hasher.update(part.as_bytes());
    }
    hex::encode(hasher.finalize())
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SessionBinding {
    pub installation_id: String,
    pub project_id: String,
    pub principal: PrincipalIdentity,
}

impl SessionBinding {
    pub fn of(authority: &Authority) -> Self {
        Self {
            installation_id: authority.installation_id.clone(),
            project_id: authority.project_id.clone().unwrap_or_default(),
            principal: PrincipalIdentity::of(authority),
        }
    }

    pub fn scope(&self) -> String {
        self.principal.scope()
    }

    pub fn member(&self, id: &str) -> String {
        if self.principal.end_user_digest.is_empty()
            && self.principal.delegation_token.is_empty()
            && self.principal.task_capability.is_empty()
        {
            return id.to_owned();
        }
        format!("{}:{id}", self.scope())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Certification {
    Certified,
    Drifted,
    Invalid,
}

impl Certification {
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::Certified => "certified",
            Self::Drifted => "drifted",
            Self::Invalid => "invalid",
        }
    }

    pub fn parse(raw: &str) -> Option<Self> {
        match raw {
            "certified" => Some(Self::Certified),
            "drifted" => Some(Self::Drifted),
            "invalid" => Some(Self::Invalid),
            _ => None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SessionRecord {
    pub id: String,
    pub binding: SessionBinding,
    pub protocol: String,
    pub toolset_id: String,
    pub toolset_revision_id: String,
    pub release_id: String,
    pub certifications: BTreeMap<String, Certification>,
    pub initialized: bool,
}

impl SessionRecord {
    pub fn certification(&self, server_id: &str) -> Certification {
        self.certifications
            .get(server_id)
            .copied()
            .unwrap_or(Certification::Invalid)
    }
}

pub fn new_session_id() -> String {
    let mut raw = [0_u8; SESSION_ID_RANDOM_SIZE];
    rand::rng().fill_bytes(&mut raw);
    hex::encode(raw)
}

pub trait SessionStore: Send + Sync {
    fn create<'a>(&'a self, record: &'a SessionRecord)
    -> BoxFuture<'a, Result<bool, SessionError>>;

    fn access<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<Option<SessionRecord>, SessionError>>;

    fn initialize<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<(), SessionError>>;

    fn certify<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
        server_id: &'a str,
        state: Certification,
    ) -> BoxFuture<'a, Result<bool, SessionError>>;

    fn delete<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<bool, SessionError>>;
}

pub struct ValkeySessionStore {
    client: Arc<CoordinationClient>,
    namespace: String,
    create_script: LuaScript,
    touch_script: LuaScript,
    initialize_script: LuaScript,
    delete_script: LuaScript,
    certify_script: LuaScript,
}

impl ValkeySessionStore {
    pub fn new(
        client: Arc<CoordinationClient>,
        namespace: impl Into<String>,
    ) -> Result<Self, SessionError> {
        let namespace = namespace.into();
        if namespace.is_empty()
            || namespace.len() > 128
            || !namespace
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || matches!(b, b':' | b'_' | b'-'))
        {
            return Err(SessionError::InvalidNamespace);
        }
        Ok(Self {
            client,
            namespace,
            create_script: LuaScript::new(SESSION_CREATE_LUA),
            touch_script: LuaScript::new(SESSION_TOUCH_LUA),
            initialize_script: LuaScript::new(SESSION_INITIALIZE_LUA),
            delete_script: LuaScript::new(SESSION_DELETE_LUA),
            certify_script: LuaScript::new(SESSION_CERTIFY_LUA),
        })
    }

    fn session_key(&self, binding: &SessionBinding, id: &str) -> String {
        format!(
            "{}:{{{}}}:session:{}",
            self.namespace,
            binding.principal.capacity_scope(),
            binding.member(id)
        )
    }

    fn index_key(&self, binding: &SessionBinding) -> String {
        format!(
            "{}:{{{}}}:sessions",
            self.namespace,
            binding.principal.capacity_scope()
        )
    }
}

impl SessionStore for ValkeySessionStore {
    fn create<'a>(
        &'a self,
        record: &'a SessionRecord,
    ) -> BoxFuture<'a, Result<bool, SessionError>> {
        Box::pin(async move {
            let mut args = vec![
                record.binding.member(&record.id),
                IDLE_TIMEOUT.as_millis().to_string(),
                MAX_PER_KEY.to_string(),
                record.binding.installation_id.clone(),
                record.binding.project_id.clone(),
                record.binding.scope(),
                record.protocol.clone(),
                record.toolset_id.clone(),
                record.toolset_revision_id.clone(),
                record.release_id.clone(),
            ];
            for (server_id, state) in &record.certifications {
                args.push(server_id.clone());
                args.push(state.as_str().to_owned());
            }
            let keys = [
                self.session_key(&record.binding, &record.id),
                self.index_key(&record.binding),
            ];
            let created: i64 = self
                .create_script
                .invoke(&self.client, &keys, &args)
                .await
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            match created {
                0 => Ok(false),
                1 => Ok(true),
                _ => Err(SessionError::MalformedState),
            }
        })
    }

    fn access<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<Option<SessionRecord>, SessionError>> {
        Box::pin(async move {
            let keys = [self.session_key(binding, id), self.index_key(binding)];
            let args = [binding.member(id), IDLE_TIMEOUT.as_millis().to_string()];
            let flat: Vec<String> = self
                .touch_script
                .invoke(&self.client, &keys, &args)
                .await
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            if flat.is_empty() {
                return Ok(None);
            }
            if !flat.len().is_multiple_of(2) {
                return Err(SessionError::MalformedState);
            }
            let fields: HashMap<String, String> = flat
                .as_chunks::<2>()
                .0
                .iter()
                .map(|[k, v]| (k.clone(), v.clone()))
                .collect();
            let record = record_from_fields(id, binding, &fields)?;
            if record.binding != *binding {
                return Ok(None);
            }
            Ok(Some(record))
        })
    }

    fn initialize<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<(), SessionError>> {
        Box::pin(async move {
            let keys = [self.session_key(binding, id)];
            let marked: i64 = self
                .initialize_script
                .invoke(&self.client, &keys, &[] as &[&str])
                .await
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            if (0..=1).contains(&marked) {
                Ok(())
            } else {
                Err(SessionError::MalformedState)
            }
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
            let keys = [self.session_key(binding, id)];
            let args = [server_id, state.as_str()];
            let updated: i64 = self
                .certify_script
                .invoke(&self.client, &keys, &args)
                .await
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            match updated {
                0 => Ok(false),
                1 => Ok(true),
                _ => Err(SessionError::MalformedState),
            }
        })
    }

    fn delete<'a>(
        &'a self,
        id: &'a str,
        binding: &'a SessionBinding,
    ) -> BoxFuture<'a, Result<bool, SessionError>> {
        Box::pin(async move {
            let keys = [self.session_key(binding, id), self.index_key(binding)];
            let args = [binding.member(id)];
            let removed: i64 = self
                .delete_script
                .invoke(&self.client, &keys, &args)
                .await
                .map_err(|e| SessionError::Unavailable(e.to_string()))?;
            match removed {
                0 => Ok(false),
                1 => Ok(true),
                _ => Err(SessionError::MalformedState),
            }
        })
    }
}

pub fn record_from_fields<S: std::hash::BuildHasher>(
    id: &str,
    binding: &SessionBinding,
    fields: &HashMap<String, String, S>,
) -> Result<SessionRecord, SessionError> {
    let initialized = match fields.get("initialized").map(String::as_str) {
        Some("0") => false,
        Some("1") => true,
        _ => return Err(SessionError::MalformedState),
    };
    let req = |k: &str| {
        fields
            .get(k)
            .filter(|v| !v.is_empty())
            .cloned()
            .ok_or(SessionError::MalformedState)
    };
    let installation_id = req("installation_id")?;
    let project_id = req("project_id")?;
    let principal_digest = req("principal_digest")?;
    let protocol = req("protocol")?;
    let toolset_id = req("toolset_id")?;
    let toolset_revision_id = req("toolset_revision_id")?;
    let release_id = req("release_id")?;

    let mut certifications = BTreeMap::new();
    for (name, value) in fields {
        let Some(server_id) = name.strip_prefix("cert:") else {
            continue;
        };
        let Some(state) = Certification::parse(value) else {
            return Err(SessionError::MalformedState);
        };
        if server_id.is_empty() {
            return Err(SessionError::MalformedState);
        }
        certifications.insert(server_id.to_owned(), state);
    }
    let stored_binding = SessionBinding {
        installation_id,
        project_id,
        principal: if principal_digest == binding.scope() {
            binding.principal.clone()
        } else {
            PrincipalIdentity::default()
        },
    };
    Ok(SessionRecord {
        id: id.to_owned(),
        binding: stored_binding,
        protocol,
        toolset_id,
        toolset_revision_id,
        release_id,
        certifications,
        initialized,
    })
}
