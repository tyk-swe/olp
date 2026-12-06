use std::collections::BTreeMap;

use base64::Engine as _;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use chrono::{DateTime, Months, Utc};
use olp_domain::oif::{self, Limits};
use olp_plugins::HttpTransport;
use olp_plugins::abi::{
    AbiError, CODE_AUTHORIZATION_PENDING, CODE_HTTP_FAILED, CODE_INVALID_GRANT,
    CODE_INVALID_REQUEST, DeviceAuthorization, Grant, GrantAuthentication, GrantAuthorization,
    GrantExchange, GrantPoll, GrantRefresh, GrantStart, Hosting, HttpRequest, Manifest, Profile,
    SignRequest, SignResult,
};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::crypto::form_urlencode;

pub const CLIENT_VERSION: &str = "latest";
pub const PROFILE_ID: &str = "codex-subscription";
pub const UPSTREAM: &str = "https://chatgpt.com/backend-api/codex";
pub const ISSUER: &str = "https://auth.openai.com";
pub const CLIENT_ID: &str = "app_EMoamEEZ73f0CkXaXp7hrann";
pub const CODEX_AUTH_USER_AGENT: &str =
    "codex-tui/0.154.0 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.154.0)";
pub const CODEX_AUTH_ORIGINATOR: &str = "codex-tui";

const MAX_TOKEN_LEN: usize = 16 << 10;
const MAX_RESPONSE_BYTES: usize = 64 << 10;

pub fn manifest() -> Manifest {
    Manifest {
        name: "codex".to_owned(),
        version: "0.1.0".to_owned(),
        description:
            "Codex device enrollment for OLP code-mode. Enrollment does not qualify inference."
                .to_owned(),
        origins: vec![ISSUER.to_owned(), "https://chatgpt.com".to_owned()],
        profiles: vec![Profile {
            id: PROFILE_ID.to_owned(),
            label: "Codex subscription (code-mode only)".to_owned(),
            dialect: "openai-responses".to_owned(),
            signing: true,
            grant: Some(GrantAuthentication {
                facts: vec!["account_id".to_owned(), "user_id".to_owned()],
                ..GrantAuthentication::default()
            }),
            hosting: Hosting {
                address: UPSTREAM.to_owned(),
                headers: BTreeMap::from([
                    ("Authorization".to_owned(), "Bearer {credential}".to_owned()),
                    (
                        "ChatGPT-Account-ID".to_owned(),
                        "{grant.account_id}".to_owned(),
                    ),
                ]),
                ..Hosting::default()
            },
            ..Profile::default()
        }],
        ..Manifest::default()
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TokenIdentity {
    pub account: String,
    pub user: String,
    pub expires_at: DateTime<Utc>,
}

impl TokenIdentity {
    pub fn principal(&self) -> String {
        let mut hasher = Sha256::new();
        hasher.update(self.account.as_bytes());
        hasher.update([0]);
        hasher.update(self.user.as_bytes());
        format!("codex:{}", hex::encode(hasher.finalize()))
    }

    pub fn facts(&self) -> BTreeMap<String, String> {
        BTreeMap::from([
            ("account_id".to_owned(), self.account.clone()),
            ("user_id".to_owned(), self.user.clone()),
        ])
    }

    pub fn parse(token: &str, now: DateTime<Utc>) -> Result<Self, &'static str> {
        let identity = parse_unverified_token(token)?;
        let ten_years = now.checked_add_months(Months::new(120)).unwrap_or(now);
        if identity.expires_at <= now || identity.expires_at > ten_years {
            return Err("Codex authorization lacks usable account identity or expiry");
        }
        Ok(identity)
    }
}

#[derive(Deserialize)]
struct JwtClaims {
    #[serde(default)]
    exp: i64,
    #[serde(default, rename = "https://api.openai.com/auth")]
    auth: JwtAuthClaims,
}

#[derive(Default, Deserialize)]
struct JwtAuthClaims {
    #[serde(default)]
    chatgpt_account_id: String,
    #[serde(default)]
    chatgpt_user_id: String,
    #[serde(default)]
    user_id: String,
    #[serde(default)]
    chatgpt_account_is_fedramp: bool,
}

fn parse_unverified_token(token: &str) -> Result<TokenIdentity, &'static str> {
    const ERR: &str = "Codex authorization lacks usable account identity or expiry";
    if token.len() > MAX_TOKEN_LEN || token.contains(['\r', '\n', '\0']) {
        return Err(ERR);
    }
    let parts: Vec<&str> = token.split('.').collect();
    if parts.len() != 3 || parts[0].is_empty() || parts[2].is_empty() {
        return Err(ERR);
    }
    let payload = URL_SAFE_NO_PAD.decode(parts[1]).map_err(|_| ERR)?;
    oif::parse_json(
        &payload,
        Limits {
            max_bytes: MAX_TOKEN_LEN,
            max_depth: 16,
            max_nodes: 1024,
        },
    )
    .map_err(|_| ERR)?;
    let claims: JwtClaims = serde_json::from_slice(&payload).map_err(|_| ERR)?;
    let user = if claims.auth.chatgpt_user_id.is_empty() {
        claims.auth.user_id
    } else if !claims.auth.user_id.is_empty() && claims.auth.user_id != claims.auth.chatgpt_user_id
    {
        return Err(ERR);
    } else {
        claims.auth.chatgpt_user_id
    };
    if !is_identifier(&claims.auth.chatgpt_account_id)
        || !is_identifier(&user)
        || claims.auth.chatgpt_account_is_fedramp
        || claims.exp <= 0
    {
        return Err(ERR);
    }
    let expires_at = DateTime::from_timestamp(claims.exp, 0).ok_or(ERR)?;
    Ok(TokenIdentity {
        account: claims.auth.chatgpt_account_id,
        user,
        expires_at,
    })
}

pub fn is_identifier(value: &str) -> bool {
    (1..=256).contains(&value.len())
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.' | b'|'))
}

pub struct CodexAuthAdapter<T> {
    transport: T,
}

impl<T> CodexAuthAdapter<T> {
    pub const fn new(transport: T) -> Self {
        Self { transport }
    }

    pub fn manifest(&self) -> Manifest {
        manifest()
    }

    pub fn sign(&self, _req: &SignRequest) -> Result<SignResult, AbiError> {
        Err(AbiError::new(
            "code_mode_required",
            "Use a published code-mode route; ordinary inference and synthetic probes are disabled.",
        ))
    }

    pub fn exchange_grant(&self, _exchange: &GrantExchange) -> Result<Grant, AbiError> {
        Err(AbiError::new(
            CODE_INVALID_REQUEST,
            "Approve the device code upstream and poll this enrollment; no callback or token is accepted.",
        ))
    }
}

#[derive(Serialize, Deserialize)]
struct DeviceSession {
    device_auth_id: String,
    user_code: String,
}

#[derive(Deserialize)]
struct TokenResponse {
    #[serde(default, rename = "access_token")]
    access: String,
    #[serde(default, rename = "refresh_token")]
    refresh: String,
    #[serde(default, rename = "id_token")]
    id: String,
}

#[derive(Deserialize)]
struct DeviceStartIssued {
    #[serde(default)]
    device_auth_id: String,
    #[serde(default)]
    user_code: String,
    #[serde(default)]
    usercode: String,
    #[serde(default)]
    interval: String,
}

#[derive(Deserialize)]
struct DevicePollIssued {
    #[serde(default)]
    authorization_code: String,
    #[serde(default)]
    code_verifier: String,
}

impl TokenResponse {
    fn into_grant(self, now: DateTime<Utc>) -> Result<Grant, AbiError> {
        let identity = TokenIdentity::parse(&self.access, now).map_err(|_| invalid())?;
        if !self.id.is_empty() {
            let id_identity = TokenIdentity::parse(&self.id, now).map_err(|_| invalid())?;
            if id_identity.principal() != identity.principal() {
                return Err(invalid());
            }
        }
        if self.refresh.len() > MAX_TOKEN_LEN || self.refresh.contains(['\r', '\n', '\0']) {
            return Err(invalid());
        }
        Ok(Grant {
            access_token: self.access,
            refresh_token: self.refresh,
            principal: identity.principal(),
            facts: identity.facts(),
            expires_in: identity.expires_at.timestamp() - now.timestamp(),
        })
    }
}

impl<T: HttpTransport> CodexAuthAdapter<T> {
    pub async fn start_grant(&self, start: &GrantStart) -> Result<GrantAuthorization, AbiError> {
        if start.profile != PROFILE_ID {
            return Err(invalid());
        }
        let issued: DeviceStartIssued = self
            .json_call(
                "/api/accounts/deviceauth/usercode",
                &BTreeMap::from([("client_id", CLIENT_ID)]),
                false,
            )
            .await?;
        let user_code = if issued.user_code.is_empty() {
            issued.usercode
        } else {
            issued.user_code
        };
        let interval = if issued.interval.is_empty() {
            5
        } else {
            issued
                .interval
                .trim()
                .parse::<i64>()
                .map_err(|_| invalid())?
        };
        if !(1..=300).contains(&interval)
            || !is_identifier(&issued.device_auth_id)
            || !is_identifier(&user_code)
            || user_code.len() > 64
        {
            return Err(invalid());
        }
        let session = serde_json::to_string(&DeviceSession {
            device_auth_id: issued.device_auth_id,
            user_code: user_code.clone(),
        })
        .map_err(|_| invalid())?;
        Ok(GrantAuthorization {
            url: String::new(),
            session,
            device: Some(DeviceAuthorization {
                verification_url: format!("{ISSUER}/codex/device"),
                user_code,
                interval,
                expires_in: 15 * 60,
            }),
        })
    }

    pub async fn poll_grant(
        &self,
        poll: &GrantPoll,
        now: DateTime<Utc>,
    ) -> Result<Grant, AbiError> {
        if poll.profile != PROFILE_ID || poll.session.len() > MAX_TOKEN_LEN {
            return Err(invalid());
        }
        let state: DeviceSession = serde_json::from_str(&poll.session).map_err(|_| invalid())?;
        if !is_identifier(&state.device_auth_id) || !is_identifier(&state.user_code) {
            return Err(invalid());
        }
        let issued: DevicePollIssued = self
            .json_call("/api/accounts/deviceauth/token", &state, true)
            .await?;
        if issued.authorization_code.is_empty() || issued.code_verifier.is_empty() {
            return Err(invalid());
        }
        let redirect_uri = format!("{ISSUER}/deviceauth/callback");
        let form = form_urlencode(&[
            ("client_id", CLIENT_ID),
            ("code", &issued.authorization_code),
            ("code_verifier", &issued.code_verifier),
            ("grant_type", "authorization_code"),
            ("redirect_uri", &redirect_uri),
        ]);
        let tokens: TokenResponse = self
            .call(
                "/oauth/token",
                "application/x-www-form-urlencoded",
                form.into_bytes(),
                false,
            )
            .await?;
        if tokens.id.is_empty() || tokens.refresh.is_empty() {
            return Err(invalid());
        }
        tokens.into_grant(now)
    }

    pub async fn refresh_grant(
        &self,
        refresh: &GrantRefresh,
        now: DateTime<Utc>,
    ) -> Result<Grant, AbiError> {
        if refresh.profile != PROFILE_ID
            || refresh.refresh_token.is_empty()
            || refresh.refresh_token.len() > MAX_TOKEN_LEN
        {
            return Err(invalid());
        }
        let payload = BTreeMap::from([
            ("grant_type", "refresh_token"),
            ("refresh_token", refresh.refresh_token.as_str()),
            ("client_id", CLIENT_ID),
        ]);
        let tokens: TokenResponse = self.json_call("/oauth/token", &payload, false).await?;
        let grant = tokens.into_grant(now)?;
        if grant.facts != refresh.facts {
            return Err(AbiError::new(
                CODE_INVALID_GRANT,
                "Refreshed Codex authorization names a different account or user; enroll again.",
            ));
        }
        Ok(grant)
    }

    async fn json_call<I, O>(&self, path: &str, input: &I, pending: bool) -> Result<O, AbiError>
    where
        I: Serialize,
        O: for<'de> Deserialize<'de>,
    {
        let body = serde_json::to_vec(input).map_err(|_| invalid())?;
        self.call(path, "application/json", body, pending).await
    }

    async fn call<O>(
        &self,
        path: &str,
        content_type: &str,
        body: Vec<u8>,
        pending: bool,
    ) -> Result<O, AbiError>
    where
        O: for<'de> Deserialize<'de>,
    {
        let response = self
            .transport
            .send(HttpRequest {
                method: "POST".to_owned(),
                url: format!("{ISSUER}{path}"),
                header: BTreeMap::from([
                    ("Content-Type".to_owned(), vec![content_type.to_owned()]),
                    (
                        "User-Agent".to_owned(),
                        vec![CODEX_AUTH_USER_AGENT.to_owned()],
                    ),
                    (
                        "Originator".to_owned(),
                        vec![CODEX_AUTH_ORIGINATOR.to_owned()],
                    ),
                ]),
                body,
            })
            .await
            .map_err(|_| {
                AbiError::new(
                    CODE_HTTP_FAILED,
                    "Codex authorization request did not complete.",
                )
            })?;
        if pending && matches!(response.status, 403 | 404) {
            return Err(AbiError::new(
                CODE_AUTHORIZATION_PENDING,
                "Codex device authorization is pending.",
            ));
        }
        if response.status != 200 {
            let code = map_codex_error_code(response.status, &response.body);
            return Err(AbiError::new(
                code,
                "Codex authorization endpoint refused the request.",
            ));
        }
        if response.body.len() > MAX_RESPONSE_BYTES {
            return Err(invalid());
        }
        serde_json::from_slice(&response.body).map_err(|_| invalid())
    }
}

fn map_codex_error_code(status: u16, body: &[u8]) -> &'static str {
    let reported = serde_json::from_slice::<serde_json::Value>(body)
        .ok()
        .and_then(|value| {
            let err_val = value.get("error")?;
            err_val
                .as_str()
                .or_else(|| err_val.get("code").and_then(serde_json::Value::as_str))
                .map(str::to_owned)
        })
        .unwrap_or_default();
    let lower = reported.to_ascii_lowercase();
    if status == 401
        || matches!(
            lower.as_str(),
            "invalid_grant"
                | "refresh_token_expired"
                | "refresh_token_reused"
                | "refresh_token_invalidated"
        )
    {
        return CODE_INVALID_GRANT;
    }
    "codex_authorization_failed"
}

fn invalid() -> AbiError {
    AbiError::new(
        "codex_authorization_invalid",
        "Codex authorization response or identity is unsupported; enroll again.",
    )
}

#[path = "codex_import.rs"]
mod import;
pub use import::CredentialImport;
