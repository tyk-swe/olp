use std::sync::{Arc, OnceLock};

use chrono::{DateTime, Utc};
use olp_domain::cache::Controls;
use olp_platform::coordination::LuaScript;
use serde::{Deserialize, Serialize};

use crate::encode::b64;
use crate::remote::CacheError;

pub const MAX_SEALED_BYTES: usize = 24 << 20;

pub const LOOKUP_SCRIPT: &str = "
local generations = {}
for i, key in ipairs(KEYS) do
\tlocal value = redis.call('GET', key)
\tif not value then
\t\tvalue = ARGV[i]
\t\tredis.call('SET', key, value, 'EX', 604800)
\telse
\t\tredis.call('EXPIRE', key, 604800)
\tend
\tgenerations[i] = value
end
local suffix = table.concat(generations, ':')
local key = ARGV[#KEYS + 1] .. ':' .. suffix
local bucket = redis.sha1hex(ARGV[#KEYS + 2] .. ':' .. suffix)
local entry = ''
if ARGV[#KEYS + 3] == '1' then
\tentry = redis.call('HGET', key, 'sealed') or ''
end
local result = {key, bucket, entry}
for i, value in ipairs(generations) do
\tresult[#result + 1] = value
end
return result
";

pub const PUT_SCRIPT: &str = "
redis.call('HSET', KEYS[1], 'sealed', ARGV[1], 'bucket', ARGV[3])
if ARGV[4] ~= '' then
\tredis.call('HSET', KEYS[1], 'vector', ARGV[4])
end
redis.call('EXPIRE', KEYS[1], ARGV[2])
return 1
";

pub(crate) struct CacheScripts {
    pub lookup: LuaScript,
    pub put: LuaScript,
}

impl CacheScripts {
    pub fn global() -> &'static Self {
        static SCRIPTS: OnceLock<CacheScripts> = OnceLock::new();
        SCRIPTS.get_or_init(|| Self {
            lookup: LuaScript::new(LOOKUP_SCRIPT),
            put: LuaScript::new(PUT_SCRIPT),
        })
    }
}

pub type Clock = Arc<dyn Fn() -> DateTime<Utc> + Send + Sync>;

pub fn system_clock() -> Clock {
    Arc::new(Utc::now)
}

#[derive(Debug, Default, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Space {
    pub project: String,
    pub route: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub named_route: String,
    pub scope: String,
    pub fingerprint: String,
}

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Ticket {
    pub key: String,
    pub bucket: String,
    pub vector_space: String,
    pub generation_keys: Vec<String>,
    pub generation_values: Vec<String>,
}

#[derive(Debug, Default, Clone, Serialize, Deserialize)]
pub struct Entry {
    pub created_at: DateTime<Utc>,
    pub expires_at: DateTime<Utc>,
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        serialize_with = "b64::serialize_bytes",
        deserialize_with = "b64::deserialize_bytes"
    )]
    pub body: Vec<u8>,
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        serialize_with = "b64::serialize_frames",
        deserialize_with = "b64::deserialize_frames"
    )]
    pub frames: Vec<Vec<u8>>,
    #[serde(default = "default_metadata")]
    pub metadata: Box<serde_json::value::RawValue>,
}

impl PartialEq for Entry {
    fn eq(&self, other: &Self) -> bool {
        self.created_at == other.created_at
            && self.expires_at == other.expires_at
            && self.body == other.body
            && self.frames == other.frames
            && self.metadata.get() == other.metadata.get()
    }
}

impl Eq for Entry {}

fn default_metadata() -> Box<serde_json::value::RawValue> {
    serde_json::value::RawValue::from_string("null".to_owned())
        .unwrap_or_else(|_| unreachable!("static JSON literal is valid"))
}

impl Entry {
    pub fn with_body(body: Vec<u8>, metadata_json: &str) -> Result<Self, CacheError> {
        let metadata = serde_json::value::RawValue::from_string(metadata_json.to_owned())
            .map_err(|_| CacheError::NotStored)?;
        Ok(Self {
            created_at: DateTime::<Utc>::UNIX_EPOCH,
            expires_at: DateTime::<Utc>::UNIX_EPOCH,
            body,
            frames: Vec::new(),
            metadata,
        })
    }

    pub fn with_frames(frames: Vec<Vec<u8>>, metadata_json: &str) -> Result<Self, CacheError> {
        let metadata = serde_json::value::RawValue::from_string(metadata_json.to_owned())
            .map_err(|_| CacheError::NotStored)?;
        Ok(Self {
            created_at: DateTime::<Utc>::UNIX_EPOCH,
            expires_at: DateTime::<Utc>::UNIX_EPOCH,
            body: Vec::new(),
            frames,
            metadata,
        })
    }

    pub fn is_fresh(&self, now: DateTime<Utc>, controls: &Controls) -> bool {
        if self.created_at > now || self.expires_at <= now {
            return false;
        }
        match controls.max_age {
            None => true,
            Some(max_age) => (now - self.created_at) <= chrono::Duration::seconds(max_age),
        }
    }
}

#[derive(Serialize, Deserialize)]
pub(crate) struct StoredEntry {
    pub bucket: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub vector_space: String,
    pub created_at: DateTime<Utc>,
    pub expires_at: DateTime<Utc>,
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        serialize_with = "b64::serialize_bytes",
        deserialize_with = "b64::deserialize_bytes"
    )]
    pub body: Vec<u8>,
    #[serde(
        default,
        skip_serializing_if = "Vec::is_empty",
        serialize_with = "b64::serialize_frames",
        deserialize_with = "b64::deserialize_frames"
    )]
    pub frames: Vec<Vec<u8>>,
    #[serde(default = "default_metadata")]
    pub metadata: Box<serde_json::value::RawValue>,
}

impl StoredEntry {
    pub fn from_entry(bucket: String, vector_space: String, entry: Entry) -> Self {
        Self {
            bucket,
            vector_space,
            created_at: entry.created_at,
            expires_at: entry.expires_at,
            body: entry.body,
            frames: entry.frames,
            metadata: entry.metadata,
        }
    }

    pub fn into_entry(self) -> Entry {
        Entry {
            created_at: self.created_at,
            expires_at: self.expires_at,
            body: self.body,
            frames: self.frames,
            metadata: self.metadata,
        }
    }
}

#[derive(Serialize, Deserialize)]
pub(crate) struct SealedBlob {
    pub version: i32,
    #[serde(
        serialize_with = "b64::serialize_bytes",
        deserialize_with = "b64::deserialize_bytes"
    )]
    pub data: Vec<u8>,
}
