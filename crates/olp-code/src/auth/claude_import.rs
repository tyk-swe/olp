use std::collections::BTreeMap;

use chrono::{DateTime, Months, Utc};
use olp_domain::oif::{self, Kind, Limits};
use olp_plugins::HttpTransport;
use olp_plugins::abi::{AbiError, GrantRefresh, HttpRequest};
use serde::Deserialize;

use super::{
    CLAUDE_API_VERSION, CLAUDE_AUTH_USER_AGENT, CLIENT_ID, MAX_RESPONSE_BYTES, OAUTH_BETA,
    PROFILE_ID, PROFILE_URL, ProfilePayload, invalid, profile_facts, valid_token,
};

#[derive(Debug, Clone)]
pub struct CredentialImport {
    access_token: String,
    refresh_token: String,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct StoredClaudeImport {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    expires_at: i64,
    refresh_token_expires_at: Option<i64>,
    #[serde(default)]
    scopes: Vec<String>,
    subscription_type_source: Option<String>,
    subscription_type_verified_at: Option<i64>,
    client_id: Option<String>,
}

impl CredentialImport {
    pub fn parse(input: &str, now: DateTime<Utc>) -> Result<Self, AbiError> {
        let doc = oif::parse_json(
            input.as_bytes(),
            Limits {
                max_bytes: MAX_RESPONSE_BYTES,
                max_depth: 4,
                max_nodes: 64,
            },
        )
        .map_err(|_| invalid())?;
        if doc.root().kind() != Kind::Object || doc.root().len() != 1 {
            return Err(invalid());
        }
        let entry = doc
            .root()
            .lookup("claudeAiOauth")
            .filter(|v| v.kind() == Kind::Object)
            .ok_or_else(invalid)?;
        validate_import_entry(&entry)?;

        let stored: StoredClaudeImport =
            serde_json::from_str(entry.raw()).map_err(|_| invalid())?;
        let ten_years = now
            .checked_add_months(Months::new(120))
            .unwrap_or(now)
            .timestamp_millis();
        if !valid_token(&stored.access_token)
            || !valid_token(&stored.refresh_token)
            || stored.expires_at <= 0
            || stored.expires_at > ten_years
            || !stored.scopes.iter().any(|s| s == "user:profile")
            || !stored.scopes.iter().any(|s| s == "user:inference")
        {
            return Err(invalid());
        }
        if stored.client_id.as_deref().is_some_and(|c| c != CLIENT_ID)
            || stored
                .subscription_type_source
                .as_deref()
                .is_some_and(|s| s != "sign_in" && s != "profile")
            || stored.refresh_token_expires_at.is_some_and(|t| t <= 0)
            || stored.subscription_type_verified_at.is_some_and(|t| t <= 0)
        {
            return Err(invalid());
        }
        Ok(Self {
            access_token: stored.access_token,
            refresh_token: stored.refresh_token,
        })
    }

    pub async fn verify<T: HttpTransport>(&self, transport: &T) -> Result<GrantRefresh, AbiError> {
        if !valid_token(&self.access_token) || !valid_token(&self.refresh_token) {
            return Err(invalid());
        }
        let response = transport
            .send(HttpRequest {
                method: "GET".to_owned(),
                url: PROFILE_URL.to_owned(),
                header: BTreeMap::from([
                    (
                        "Authorization".to_owned(),
                        vec![format!("Bearer {}", self.access_token)],
                    ),
                    (
                        "User-Agent".to_owned(),
                        vec![CLAUDE_AUTH_USER_AGENT.to_owned()],
                    ),
                    (
                        "Anthropic-Version".to_owned(),
                        vec![CLAUDE_API_VERSION.to_owned()],
                    ),
                    ("Anthropic-Beta".to_owned(), vec![OAUTH_BETA.to_owned()]),
                ]),
                body: Vec::new(),
            })
            .await
            .map_err(|_| invalid())?;
        if response.status != 200 || response.body.len() > MAX_RESPONSE_BYTES {
            return Err(invalid());
        }
        oif::parse_json(
            &response.body,
            Limits {
                max_bytes: MAX_RESPONSE_BYTES,
                max_depth: 16,
                max_nodes: 1024,
            },
        )
        .map_err(|_| invalid())?;
        let identity: ProfilePayload =
            serde_json::from_slice(&response.body).map_err(|_| invalid())?;
        let facts = profile_facts(&identity)?;
        Ok(GrantRefresh {
            profile: PROFILE_ID.to_owned(),
            options: BTreeMap::new(),
            refresh_token: self.refresh_token.clone(),
            facts,
        })
    }

    pub fn secrets(&self) -> Vec<String> {
        vec![self.access_token.clone(), self.refresh_token.clone()]
    }
}

fn validate_import_entry(entry: &oif::Value) -> Result<(), AbiError> {
    for member in entry.members() {
        let valid = match member.name.as_str() {
            "accessToken" | "refreshToken" | "subscriptionTypeSource" | "clientId" => {
                member.value.kind() == Kind::String
            }
            "expiresAt" | "refreshTokenExpiresAt" | "subscriptionTypeVerifiedAt" => {
                member.value.kind() == Kind::Number
            }
            "subscriptionType" | "rateLimitTier" => {
                matches!(member.value.kind(), Kind::String | Kind::Null)
            }
            "scopes" => {
                member.value.kind() == Kind::Array
                    && member
                        .value
                        .elements()
                        .iter()
                        .all(|scope| scope.kind() == Kind::String)
            }
            _ => false,
        };
        if !valid {
            return Err(invalid());
        }
    }
    Ok(())
}
