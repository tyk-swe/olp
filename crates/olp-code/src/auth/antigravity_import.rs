use std::collections::BTreeMap;

use chrono::{DateTime, Months, Utc};
use olp_domain::oif::{self, Kind, Limits};
use olp_plugins::abi::{AbiError, GrantRefresh, HttpRequest};
use olp_plugins::{HttpFuture, HttpTransport};
use serde::Deserialize;

use super::{
    AntigravityAuthAdapter, CODE_STATE_MISMATCH, ISSUER, MAX_RESPONSE_BYTES, MAX_TOKEN_LEN,
    PROFILE_ID, REDIRECT_URI, RefreshAuthorization, invalid, is_identifier, valid_client_id,
    valid_credential,
};
use crate::crypto::parse_query_pairs;

struct RefTransport<'a, T>(&'a T);

impl<T: HttpTransport> HttpTransport for RefTransport<'_, T> {
    fn send(&self, request: HttpRequest) -> HttpFuture<'_> {
        self.0.send(request)
    }
}

pub(super) fn parse_google_callback(raw: &str, expected_state: &str) -> Result<String, AbiError> {
    if raw.contains('#') || raw.contains('@') {
        return Err(invalid());
    }
    let (base, raw_query) = raw.split_once('?').unwrap_or((raw, ""));
    if base != REDIRECT_URI {
        return Err(invalid());
    }
    let pairs = parse_query_pairs(raw_query).ok_or_else(|| {
        AbiError::new(
            CODE_STATE_MISMATCH,
            "The callback belongs to a different enrollment.",
        )
    })?;
    let mut states = Vec::new();
    let mut codes = Vec::new();
    let mut issuers = Vec::new();
    let mut has_error = false;
    for (k, v) in pairs {
        match k.as_str() {
            "state" => states.push(v),
            "code" => codes.push(v),
            "iss" => issuers.push(v),
            "error" if !v.is_empty() => has_error = true,
            _ => {}
        }
    }
    if states.len() != 1 || states[0] != expected_state {
        return Err(AbiError::new(
            CODE_STATE_MISMATCH,
            "The callback belongs to a different enrollment.",
        ));
    }
    if codes.len() != 1
        || !valid_credential(&codes[0])
        || has_error
        || issuers.len() > 1
        || issuers
            .first()
            .is_some_and(|iss| !iss.is_empty() && iss != ISSUER)
    {
        return Err(invalid());
    }
    Ok(codes.remove(0))
}

#[derive(Deserialize)]
struct StoredAntigravityImport {
    #[serde(default, rename = "type")]
    kind: String,
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    client_id: String,
    #[serde(default)]
    client_secret: String,
    #[serde(default)]
    project_id: String,
    expires_in: Option<i64>,
    timestamp: Option<i64>,
}

#[derive(Debug, Clone)]
pub struct CredentialImport {
    access_token: String,
    authorization: RefreshAuthorization,
    project: String,
}

impl CredentialImport {
    pub fn parse(
        input: &str,
        configured_client_id: &str,
        now: DateTime<Utc>,
    ) -> Result<Self, AbiError> {
        let doc = oif::parse_json(
            input.as_bytes(),
            Limits {
                max_bytes: MAX_RESPONSE_BYTES,
                max_depth: 2,
                max_nodes: 32,
            },
        )
        .map_err(|_| invalid())?;
        if doc.root().kind() != Kind::Object {
            return Err(invalid());
        }
        let ten_years = now.checked_add_months(Months::new(120)).unwrap_or(now);
        for member in doc.root().members() {
            match member.name.as_str() {
                "type" | "access_token" | "refresh_token" | "client_id" | "client_secret"
                | "email" | "project_id" => {
                    if member.value.kind() != Kind::String {
                        return Err(invalid());
                    }
                }
                "expired" => {
                    let text = member.value.text().ok_or_else(invalid)?;
                    let expires = DateTime::parse_from_rfc3339(&text)
                        .map_err(|_| invalid())?
                        .with_timezone(&Utc);
                    if expires <= now || expires > ten_years {
                        return Err(invalid());
                    }
                }
                "expires_in" | "timestamp" => {
                    if member.value.kind() != Kind::Number {
                        return Err(invalid());
                    }
                }
                _ => return Err(invalid()),
            }
        }
        let stored: StoredAntigravityImport = serde_json::from_str(input).map_err(|_| invalid())?;
        if stored.kind != "antigravity"
            || !valid_credential(&stored.access_token)
            || !valid_credential(&stored.refresh_token)
            || !valid_credential(&stored.client_secret)
            || !valid_client_id(&stored.client_id)
            || stored.client_id != configured_client_id
            || (!stored.project_id.is_empty() && !is_identifier(&stored.project_id))
            || stored.expires_in.is_some_and(|v| v <= 0)
            || stored.timestamp.is_some_and(|v| v <= 0)
        {
            return Err(invalid());
        }
        Ok(Self {
            access_token: stored.access_token,
            authorization: RefreshAuthorization {
                client_id: stored.client_id,
                client_secret: stored.client_secret,
                token: stored.refresh_token,
            },
            project: stored.project_id,
        })
    }

    pub async fn verify<T: HttpTransport>(&self, transport: &T) -> Result<GrantRefresh, AbiError> {
        if !valid_credential(&self.access_token)
            || !valid_credential(&self.authorization.token)
            || !valid_credential(&self.authorization.client_secret)
            || !valid_client_id(&self.authorization.client_id)
        {
            return Err(invalid());
        }
        let adapter = AntigravityAuthAdapter::new(RefTransport(transport));
        let identity = adapter.identity(&self.access_token).await?;
        if !self.project.is_empty()
            && identity.facts.get("project_id").map(String::as_str) != Some(self.project.as_str())
        {
            return Err(invalid());
        }
        let encoded = serde_json::to_string(&self.authorization).map_err(|_| invalid())?;
        if encoded.len() > MAX_TOKEN_LEN {
            return Err(invalid());
        }
        Ok(GrantRefresh {
            profile: PROFILE_ID.to_owned(),
            options: BTreeMap::new(),
            refresh_token: encoded,
            facts: identity.facts,
        })
    }

    pub fn secrets(&self) -> Vec<String> {
        vec![
            self.access_token.clone(),
            self.authorization.token.clone(),
            self.authorization.client_secret.clone(),
        ]
    }
}
