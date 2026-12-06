use std::collections::HashSet;
use std::error::Error as _;
use std::sync::{Arc, RwLock};

use chrono::{DateTime, Utc};
use olp_domain::cache::{Controls, MAX_TTL_SECONDS, Policy};
use olp_platform::coordination::{CommandError, namespace};
use olp_platform::secrets::{AuthKey, DigestPurpose, KeyRing, SealPurpose, random_token};
use redis::Value;
use serde::Serialize;
use sha2::{Digest, Sha256};

use crate::remote::{CacheCommander, CacheError, CmdArg};
use crate::types::{CacheScripts, SealedBlob, StoredEntry};
use crate::vector::encode_vector_le;

pub use crate::types::{
    Clock, Entry, LOOKUP_SCRIPT, MAX_SEALED_BYTES, PUT_SCRIPT, Space, Ticket, system_clock,
};

pub struct Store {
    pub(crate) client: Arc<dyn CacheCommander>,
    keys: Arc<KeyRing>,
    auth: Arc<AuthKey>,
    installation: String,
    clock: Clock,
    pub(crate) known_vector_indexes: RwLock<HashSet<String>>,
}

impl Store {
    pub fn new(
        client: Arc<dyn CacheCommander>,
        keys: Arc<KeyRing>,
        auth: Arc<AuthKey>,
        installation: impl Into<String>,
    ) -> Self {
        Self::with_clock(client, keys, auth, installation, system_clock())
    }

    pub fn with_clock(
        client: Arc<dyn CacheCommander>,
        keys: Arc<KeyRing>,
        auth: Arc<AuthKey>,
        installation: impl Into<String>,
        clock: Clock,
    ) -> Self {
        Self {
            client,
            keys,
            auth,
            installation: installation.into(),
            clock,
            known_vector_indexes: RwLock::new(HashSet::new()),
        }
    }

    pub(crate) fn now(&self) -> DateTime<Utc> {
        (self.clock)()
    }

    pub fn prefix(&self) -> String {
        format!("{}cache:", namespace(&self.installation))
    }

    pub(crate) fn digest<T: Serialize>(&self, value: &T) -> String {
        let encoded = serde_json::to_string(value).unwrap_or_default();
        hex::encode(self.auth.digest(DigestPurpose::CacheKey, &encoded))
    }

    fn generation_key(&self, kind: &str, id: &str) -> String {
        format!("{}generation:{}", self.prefix(), self.digest(&[kind, id]))
    }

    pub(crate) fn vector_bucket(&self, ticket: &Ticket) -> String {
        if ticket.vector_space.is_empty() {
            ticket.bucket.clone()
        } else {
            self.digest(&[ticket.bucket.as_str(), ticket.vector_space.as_str()])
        }
    }

    pub(crate) async fn eval_script(
        &self,
        source: &str,
        sha1: &str,
        num_keys: usize,
        args: &[CmdArg],
    ) -> Result<Value, CommandError> {
        let keys_arg = num_keys.to_string();
        let mut sha_cmd = Vec::with_capacity(3 + args.len());
        sha_cmd.push(CmdArg::from("EVALSHA"));
        sha_cmd.push(CmdArg::from(sha1));
        sha_cmd.push(CmdArg::from(keys_arg.as_str()));
        sha_cmd.extend(args.iter().cloned());
        match self.client.execute_args(&sha_cmd).await {
            Ok(v) => Ok(v),
            Err(err) if should_fallback_to_eval(&err) => {
                let mut eval_cmd = Vec::with_capacity(3 + args.len());
                eval_cmd.push(CmdArg::from("EVAL"));
                eval_cmd.push(CmdArg::from(source));
                eval_cmd.push(CmdArg::from(keys_arg));
                eval_cmd.extend(args.iter().cloned());
                self.client.execute_args(&eval_cmd).await
            }
            Err(err) => Err(err),
        }
    }

    async fn resolve(
        &self,
        space: &Space,
        encoded: &[u8],
        read: bool,
    ) -> Result<(Ticket, String), CacheError> {
        let read_flag = if read { "1" } else { "0" };
        let encoded_text = String::from_utf8_lossy(encoded);
        let base_digest = self.digest(&(space, encoded_text.as_ref()));
        let base = format!("{}entry:{base_digest}", self.prefix());

        let mut generations = vec![
            self.generation_key("project", &space.project),
            self.generation_key("route", &space.route),
        ];
        if !space.named_route.is_empty() && space.named_route != space.route {
            generations.push(self.generation_key("route", &space.named_route));
        }

        let mut args = Vec::with_capacity(generations.len() * 2 + 3);
        for key in &generations {
            args.push(CmdArg::from(key.as_str()));
        }
        for _ in &generations {
            args.push(CmdArg::from(random_hex_16()));
        }
        args.push(CmdArg::from(base));
        args.push(CmdArg::from(self.digest(space)));
        args.push(CmdArg::from(read_flag));

        let scripts = CacheScripts::global();
        let value = self
            .eval_script(
                LOOKUP_SCRIPT,
                scripts.lookup.sha1(),
                generations.len(),
                &args,
            )
            .await
            .map_err(|_| CacheError::Unavailable)?;

        let Value::Array(list) = value else {
            return Err(CacheError::Unavailable);
        };
        if list.len() != 3 + generations.len() {
            return Err(CacheError::Unavailable);
        }
        let key = reply_non_empty_string(&list[0]).ok_or(CacheError::Unavailable)?;
        let bucket = reply_non_empty_string(&list[1]).ok_or(CacheError::Unavailable)?;
        let entry = reply_string(&list[2])?;
        let mut values = Vec::with_capacity(generations.len());
        for item in &list[3..] {
            let val = reply_string(item)?;
            if val.is_empty() {
                return Err(CacheError::Unavailable);
            }
            values.push(val);
        }
        Ok((
            Ticket {
                key,
                bucket,
                vector_space: String::new(),
                generation_keys: generations,
                generation_values: values,
            },
            entry,
        ))
    }

    pub async fn begin(&self, space: &Space, encoded: &[u8]) -> Result<Ticket, CacheError> {
        let (ticket, _) = self.resolve(space, encoded, false).await?;
        Ok(ticket)
    }

    pub async fn lookup(
        &self,
        space: &Space,
        encoded: &[u8],
        controls: &Controls,
    ) -> Result<(Ticket, Option<Entry>), CacheError> {
        let (ticket, raw) = self.resolve(space, encoded, true).await?;
        let entry = self.open(&ticket, &raw, controls)?;
        Ok((ticket, entry))
    }

    pub(crate) async fn get_entry(
        &self,
        ticket: &Ticket,
        controls: &Controls,
    ) -> Result<Option<Entry>, CacheError> {
        let args = [
            CmdArg::from("HGET"),
            CmdArg::from(ticket.key.as_str()),
            CmdArg::from("sealed"),
        ];
        let value = self
            .client
            .execute_args(&args)
            .await
            .map_err(|_| CacheError::Unavailable)?;
        let raw = reply_string(&value)?;
        self.open(ticket, &raw, controls)
    }

    pub(crate) fn open(
        &self,
        ticket: &Ticket,
        raw: &str,
        controls: &Controls,
    ) -> Result<Option<Entry>, CacheError> {
        if raw.is_empty() {
            return Ok(None);
        }
        if raw.len() > MAX_SEALED_BYTES {
            return Err(CacheError::Unavailable);
        }
        let blob: SealedBlob = serde_json::from_str(raw).map_err(|_| CacheError::Unavailable)?;
        if blob.data.len() > MAX_SEALED_BYTES {
            return Err(CacheError::Unavailable);
        }
        let plain = self
            .keys
            .open(
                &self.installation,
                SealPurpose::ResponseCache,
                &ticket.key,
                blob.version,
                &blob.data,
            )
            .map_err(|_| CacheError::Unavailable)?;
        let stored: StoredEntry =
            serde_json::from_slice(&plain).map_err(|_| CacheError::Unavailable)?;
        if stored.bucket.is_empty()
            || stored.bucket != ticket.bucket
            || (!ticket.vector_space.is_empty() && stored.vector_space != ticket.vector_space)
        {
            return Err(CacheError::Unavailable);
        }
        let entry = stored.into_entry();
        if !entry.is_fresh(self.now(), controls) {
            return Ok(None);
        }
        Ok(Some(entry))
    }

    pub async fn put(
        &self,
        ticket: &Ticket,
        mut entry: Entry,
        policy: &Policy,
        controls: &Controls,
        vector: Option<&[f32]>,
    ) -> Result<(), CacheError> {
        if controls.no_store {
            return Err(CacheError::NotStored);
        }
        let effective = policy.effective();
        let ttl = match controls.ttl {
            Some(override_ttl) => effective.ttl_seconds.min(override_ttl),
            None => effective.ttl_seconds,
        };
        if ttl <= 0 {
            return Err(CacheError::NotStored);
        }
        let now = self.now();
        entry.created_at = now;
        entry.expires_at = now + chrono::Duration::seconds(ttl);

        let stored =
            StoredEntry::from_entry(ticket.bucket.clone(), ticket.vector_space.clone(), entry);
        let plain = serde_json::to_vec(&stored).map_err(|_| CacheError::NotStored)?;
        if plain.len() > effective.max_entry_bytes {
            return Err(CacheError::NotStored);
        }
        let ciphertext = self
            .keys
            .seal(
                &self.installation,
                SealPurpose::ResponseCache,
                &ticket.key,
                &plain,
            )
            .map_err(|_| CacheError::Unavailable)?;
        let blob = serde_json::to_string(&SealedBlob {
            version: self.keys.active_version(),
            data: ciphertext,
        })
        .map_err(|_| CacheError::Unavailable)?;

        let vector_arg = match vector {
            Some(v) if !v.is_empty() => {
                let _ = self.ensure_index(v.len()).await?;
                CmdArg::Bytes(encode_vector_le(v))
            }
            _ => CmdArg::Text(String::new()),
        };

        let scripts = CacheScripts::global();
        let args = [
            CmdArg::from(ticket.key.as_str()),
            CmdArg::from(blob),
            CmdArg::from(ttl.to_string()),
            CmdArg::from(self.vector_bucket(ticket)),
            vector_arg,
        ];
        self.eval_script(PUT_SCRIPT, scripts.put.sha1(), 1, &args)
            .await
            .map_err(|_| CacheError::Unavailable)?;
        Ok(())
    }

    pub async fn purge(&self, kind: &str, id: &str) -> Result<(), CacheError> {
        if kind != "project" && kind != "route" {
            return Err(CacheError::InvalidPurgeScope);
        }
        let nonce = random_hex_16();
        let args = [
            CmdArg::from("SET"),
            CmdArg::from(self.generation_key(kind, id)),
            CmdArg::from(nonce),
            CmdArg::from("EX"),
            CmdArg::from(MAX_TTL_SECONDS.to_string()),
        ];
        self.client
            .execute_args(&args)
            .await
            .map_err(|_| CacheError::Unavailable)?;
        Ok(())
    }
}

pub(crate) fn reply_string(value: &Value) -> Result<String, CacheError> {
    match value {
        Value::Nil => Ok(String::new()),
        Value::SimpleString(s) => Ok(s.clone()),
        Value::BulkString(bytes) => {
            String::from_utf8(bytes.clone()).map_err(|_| CacheError::Unavailable)
        }
        _ => Err(CacheError::Unavailable),
    }
}

fn reply_non_empty_string(value: &Value) -> Option<String> {
    reply_string(value).ok().filter(|s| !s.is_empty())
}

fn should_fallback_to_eval(err: &CommandError) -> bool {
    if err.is_ambiguous() {
        return false;
    }
    err.source().is_some_and(|cause| {
        let msg = cause.to_string();
        msg.contains("NOSCRIPT") || msg.to_ascii_lowercase().contains("unsupported")
    })
}

fn random_hex_16() -> String {
    let token = random_token();
    let digest = Sha256::digest(token.as_bytes());
    hex::encode(&digest[..16])
}
