use std::collections::BTreeMap;

use chrono::{DateTime, Months, Utc};
use olp_domain::oif::{self, Kind, Limits};
use olp_plugins::abi::{AbiError, Grant, GrantRefresh};
use serde::Deserialize;

use super::{
    MAX_RESPONSE_BYTES, MAX_TOKEN_LEN, PROFILE_ID, TokenIdentity, invalid, parse_unverified_token,
};

#[derive(Debug, Clone)]
pub struct CredentialImport {
    access_token: String,
    refresh_token: String,
    id_token: String,
    identity: TokenIdentity,
}

#[derive(Deserialize)]
struct RawCodexTokens {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    id_token: String,
    #[serde(default)]
    account_id: String,
}

impl CredentialImport {
    pub fn parse(input: &str, now: DateTime<Utc>) -> Result<Self, AbiError> {
        let doc = oif::parse_json(
            input.as_bytes(),
            Limits {
                max_bytes: MAX_RESPONSE_BYTES,
                max_depth: 4,
                max_nodes: 32,
            },
        )
        .map_err(|_| invalid())?;
        if doc.root().kind() != Kind::Object {
            return Err(invalid());
        }
        for member in doc.root().members() {
            match member.name.as_str() {
                "OPENAI_API_KEY" => {
                    if member.value.kind() != Kind::Null {
                        return Err(invalid());
                    }
                }
                "auth_mode" => {
                    if member.value.text().as_deref() != Some("chatgpt") {
                        return Err(invalid());
                    }
                }
                "last_refresh" => {
                    let Some(text) = member.value.text() else {
                        return Err(invalid());
                    };
                    if DateTime::parse_from_rfc3339(&text).is_err() {
                        return Err(invalid());
                    }
                }
                "tokens" => {}
                _ => return Err(invalid()),
            }
        }
        let tokens = doc
            .root()
            .lookup("tokens")
            .filter(|v| v.kind() == Kind::Object)
            .ok_or_else(invalid)?;
        for member in tokens.members() {
            if !matches!(
                member.name.as_str(),
                "access_token" | "refresh_token" | "id_token" | "account_id"
            ) || member.value.kind() != Kind::String
            {
                return Err(invalid());
            }
        }
        let raw: RawCodexTokens = serde_json::from_str(tokens.raw()).map_err(|_| invalid())?;
        if raw.refresh_token.is_empty()
            || raw.refresh_token.len() > MAX_TOKEN_LEN
            || raw.refresh_token.contains(['\r', '\n', '\0'])
        {
            return Err(invalid());
        }
        let access = parse_unverified_token(&raw.access_token).map_err(|_| invalid())?;
        let id = parse_unverified_token(&raw.id_token).map_err(|_| invalid())?;
        let ten_years = now.checked_add_months(Months::new(120)).unwrap_or(now);
        if access.principal() != id.principal()
            || raw.account_id != access.account
            || access.expires_at > ten_years
            || id.expires_at > ten_years
        {
            return Err(invalid());
        }
        Ok(Self {
            access_token: raw.access_token,
            refresh_token: raw.refresh_token,
            id_token: raw.id_token,
            identity: access,
        })
    }

    pub fn refresh_request(&self) -> GrantRefresh {
        GrantRefresh {
            profile: PROFILE_ID.to_owned(),
            options: BTreeMap::new(),
            refresh_token: self.refresh_token.clone(),
            facts: self.identity.facts(),
        }
    }

    pub fn secrets(&self) -> Vec<String> {
        vec![
            self.access_token.clone(),
            self.refresh_token.clone(),
            self.id_token.clone(),
        ]
    }

    pub fn matches(&self, grant: &Grant) -> bool {
        grant.principal == self.identity.principal()
            && grant.facts == self.identity.facts()
            && grant.expires_in > 0
    }
}
