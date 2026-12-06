use std::collections::BTreeMap;

use olp_domain::ids;
use olp_domain::oif::{self, Limits};
use olp_plugins::HttpTransport;
use olp_plugins::abi::{
    AbiError, CODE_HTTP_FAILED, CODE_INVALID_GRANT, CODE_STATE_MISMATCH, Grant,
    GrantAuthentication, GrantAuthorization, GrantExchange, GrantRefresh, GrantStart, Hosting,
    HttpRequest, Manifest, Profile, SignRequest, SignResult,
};
use serde::{Deserialize, Serialize};
use sha2::{Digest as _, Sha256};

use crate::crypto::{
    form_urlencode, generate_pkce_verifier, parse_query_pairs, pkce_s256_challenge,
};

pub const OAUTH_BETA: &str = "oauth-2025-04-20";
pub const PROFILE_ID: &str = "claude-subscription";
pub const UPSTREAM: &str = "https://api.anthropic.com";
pub const TOKEN_URL: &str = "https://platform.claude.com/v1/oauth/token";
pub const PROFILE_URL: &str = "https://api.anthropic.com/api/oauth/profile";
pub const CLIENT_ID: &str = "9d1c250a-e61b-44d9-88ed-5944d1962f5e";
pub const REDIRECT_URI: &str = "https://platform.claude.com/oauth/code/callback";
pub const AUTH_URL: &str = "https://claude.ai/oauth/authorize";
pub const CLAUDE_AUTH_USER_AGENT: &str = "claude-cli/2.1.321 (external, cli)";
pub const CLAUDE_API_VERSION: &str = "2023-06-01";

const MAX_TOKEN_LEN: usize = 16 << 10;
const MAX_RESPONSE_BYTES: usize = 64 << 10;
const MAX_EXPIRES_IN: i64 = 366 * 24 * 60 * 60;

pub fn manifest() -> Manifest {
    Manifest {
        name: "claude".to_owned(),
        version: "0.1.0".to_owned(),
        description:
            "Claude subscription enrollment for OLP code-mode. Live inference is not qualified."
                .to_owned(),
        origins: vec![
            "https://claude.ai".to_owned(),
            "https://platform.claude.com".to_owned(),
            UPSTREAM.to_owned(),
        ],
        profiles: vec![Profile {
            id: PROFILE_ID.to_owned(),
            label: "Claude subscription (live qualification pending)".to_owned(),
            dialect: "anthropic-messages".to_owned(),
            signing: true,
            grant: Some(GrantAuthentication {
                facts: vec!["account_uuid".to_owned(), "organization_uuid".to_owned()],
                ..GrantAuthentication::default()
            }),
            hosting: Hosting {
                address: UPSTREAM.to_owned(),
                headers: BTreeMap::from([(
                    "Authorization".to_owned(),
                    "Bearer {credential}".to_owned(),
                )]),
                ..Hosting::default()
            },
            ..Profile::default()
        }],
        ..Manifest::default()
    }
}

pub struct ClaudeAuthAdapter<T> {
    transport: T,
}

impl<T> ClaudeAuthAdapter<T> {
    pub const fn new(transport: T) -> Self {
        Self { transport }
    }

    pub fn manifest(&self) -> Manifest {
        manifest()
    }

    pub fn sign(&self, _req: &SignRequest) -> Result<SignResult, AbiError> {
        Err(AbiError::new(
            "code_mode_required",
            "Use a published code-mode route. Ordinary inference and synthetic probes are disabled.",
        ))
    }

    pub fn start_grant(&self, start: &GrantStart) -> Result<GrantAuthorization, AbiError> {
        if start.profile != PROFILE_ID {
            return Err(invalid());
        }
        let state = Session {
            state: generate_pkce_verifier(),
            verifier: generate_pkce_verifier(),
        };
        let encoded = serde_json::to_string(&state).map_err(|_| invalid())?;
        let challenge = pkce_s256_challenge(&state.verifier);
        let query = form_urlencode(&[
            ("client_id", CLIENT_ID),
            ("code", "true"),
            ("code_challenge", &challenge),
            ("code_challenge_method", "S256"),
            ("redirect_uri", REDIRECT_URI),
            ("response_type", "code"),
            (
                "scope",
                "user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload",
            ),
            ("state", &state.state),
        ]);
        Ok(GrantAuthorization {
            url: format!("{AUTH_URL}?{query}"),
            device: None,
            session: encoded,
        })
    }
}

impl<T: HttpTransport> ClaudeAuthAdapter<T> {
    pub async fn exchange_grant(&self, exchange: &GrantExchange) -> Result<Grant, AbiError> {
        if exchange.profile != PROFILE_ID || exchange.session.len() > MAX_TOKEN_LEN {
            return Err(invalid());
        }
        let state: Session = serde_json::from_str(&exchange.session).map_err(|_| invalid())?;
        if !valid_token(&state.state) || !valid_token(&state.verifier) {
            return Err(invalid());
        }
        let (code, returned) = parse_callback(&exchange.input);
        if returned != state.state {
            return Err(AbiError::new(
                CODE_STATE_MISMATCH,
                "Paste the code returned by this sign-in.",
            ));
        }
        if !valid_token(&code) {
            return Err(invalid());
        }
        self.issue(&TokenRequest {
            grant_type: "authorization_code".to_owned(),
            code: Some(code),
            redirect_uri: Some(REDIRECT_URI.to_owned()),
            client_id: CLIENT_ID.to_owned(),
            code_verifier: Some(state.verifier),
            state: Some(state.state),
            refresh_token: None,
        })
        .await
    }

    pub async fn refresh_grant(&self, refresh: &GrantRefresh) -> Result<Grant, AbiError> {
        if refresh.profile != PROFILE_ID || !valid_token(&refresh.refresh_token) {
            return Err(invalid());
        }
        let grant = self
            .issue(&TokenRequest {
                grant_type: "refresh_token".to_owned(),
                code: None,
                redirect_uri: None,
                client_id: CLIENT_ID.to_owned(),
                code_verifier: None,
                state: None,
                refresh_token: Some(refresh.refresh_token.clone()),
            })
            .await?;
        if grant.facts != refresh.facts {
            return Err(AbiError::new(
                CODE_INVALID_GRANT,
                "Claude authorization names a different account or organization. Enroll again.",
            ));
        }
        Ok(grant)
    }

    async fn issue(&self, request: &TokenRequest) -> Result<Grant, AbiError> {
        let body = serde_json::to_vec(request).map_err(|_| invalid())?;
        let tokens: TokenResponse = self
            .authorization_call(HttpRequest {
                method: "POST".to_owned(),
                url: TOKEN_URL.to_owned(),
                header: BTreeMap::from([
                    (
                        "Content-Type".to_owned(),
                        vec!["application/json".to_owned()],
                    ),
                    (
                        "User-Agent".to_owned(),
                        vec![CLAUDE_AUTH_USER_AGENT.to_owned()],
                    ),
                ]),
                body,
            })
            .await?;

        if !valid_token(&tokens.access_token)
            || !tokens.token_type.eq_ignore_ascii_case("bearer")
            || !(1..=MAX_EXPIRES_IN).contains(&tokens.expires_in)
            || (!tokens.refresh_token.is_empty() && !valid_token(&tokens.refresh_token))
            || (request.grant_type == "authorization_code" && tokens.refresh_token.is_empty())
        {
            return Err(invalid());
        }

        let identity: ProfilePayload = self
            .authorization_call(HttpRequest {
                method: "GET".to_owned(),
                url: PROFILE_URL.to_owned(),
                header: BTreeMap::from([
                    (
                        "Authorization".to_owned(),
                        vec![format!("Bearer {}", tokens.access_token)],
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
            .await?;

        let facts = profile_facts(&identity)?;
        Ok(Grant {
            access_token: tokens.access_token,
            refresh_token: tokens.refresh_token,
            expires_in: tokens.expires_in,
            principal: principal(&facts),
            facts,
        })
    }

    async fn authorization_call<R>(&self, request: HttpRequest) -> Result<R, AbiError>
    where
        R: for<'de> Deserialize<'de>,
    {
        let response = self.transport.send(request).await.map_err(|_| {
            AbiError::new(
                CODE_HTTP_FAILED,
                "Claude authorization request did not complete.",
            )
        })?;
        if response.status != 200 {
            let code = response_code(response.status, &response.body);
            return Err(AbiError::new(
                code,
                "Claude authorization endpoint refused the request.",
            ));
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
        serde_json::from_slice(&response.body).map_err(|_| invalid())
    }
}

#[derive(Serialize, Deserialize)]
struct Session {
    #[serde(rename = "State")]
    state: String,
    #[serde(rename = "Verifier")]
    verifier: String,
}

#[derive(Serialize)]
struct TokenRequest {
    grant_type: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    code: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    redirect_uri: Option<String>,
    client_id: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    code_verifier: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    state: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    refresh_token: Option<String>,
}

#[derive(Deserialize)]
struct TokenResponse {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    token_type: String,
    #[serde(default)]
    expires_in: i64,
}

#[derive(Deserialize)]
struct ProfilePayload {
    #[serde(default)]
    account: ProfileUuid,
    #[serde(default)]
    organization: ProfileUuid,
}

#[derive(Default, Deserialize)]
struct ProfileUuid {
    #[serde(default)]
    uuid: String,
}

pub fn principal(facts: &BTreeMap<String, String>) -> String {
    let Some(account) = facts.get("account_uuid") else {
        return String::new();
    };
    let Some(organization) = facts.get("organization_uuid") else {
        return String::new();
    };
    if facts.len() != 2 || !ids::valid(account) || !ids::valid(organization) {
        return String::new();
    }
    let mut hasher = Sha256::new();
    hasher.update(account.as_bytes());
    hasher.update([0]);
    hasher.update(organization.as_bytes());
    format!("claude:{}", hex::encode(hasher.finalize()))
}

pub fn valid_access_token(token: &str) -> bool {
    valid_token(token)
}

fn valid_token(token: &str) -> bool {
    !token.is_empty()
        && token.len() <= MAX_TOKEN_LEN
        && token.chars().all(|c| (c as u32) > 32 && (c as u32) < 127)
}

fn profile_facts(identity: &ProfilePayload) -> Result<BTreeMap<String, String>, AbiError> {
    let facts = BTreeMap::from([
        (
            "account_uuid".to_owned(),
            identity.account.uuid.to_ascii_lowercase(),
        ),
        (
            "organization_uuid".to_owned(),
            identity.organization.uuid.to_ascii_lowercase(),
        ),
    ]);
    if principal(&facts).is_empty() {
        return Err(invalid());
    }
    Ok(facts)
}

fn parse_callback(input: &str) -> (String, String) {
    let trimmed = input.trim();
    if let Some((scheme_rest, _)) = trimmed.split_once("://")
        && !scheme_rest.is_empty()
        && scheme_rest
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'+' | b'-' | b'.'))
    {
        if trimmed.contains('#') || trimmed.contains('@') {
            return (String::new(), String::new());
        }
        let (base, raw_query) = trimmed.split_once('?').unwrap_or((trimmed, ""));
        if base != REDIRECT_URI {
            return (String::new(), String::new());
        }
        let Some(pairs) = parse_query_pairs(raw_query) else {
            return (String::new(), String::new());
        };
        let mut codes = Vec::new();
        let mut states = Vec::new();
        for (k, v) in pairs {
            match k.as_str() {
                "error" if !v.is_empty() => return (String::new(), String::new()),
                "code" => codes.push(v),
                "state" => states.push(v),
                _ => {}
            }
        }
        if codes.len() != 1 || states.len() != 1 {
            return (String::new(), String::new());
        }
        return (codes.remove(0), states.remove(0));
    }
    match trimmed.split_once('#') {
        Some((code, state)) => (code.to_owned(), state.to_owned()),
        None => (trimmed.to_owned(), String::new()),
    }
}

fn response_code(status: u16, body: &[u8]) -> &'static str {
    #[derive(Deserialize)]
    struct RefusalBody {
        #[serde(default)]
        error: String,
    }
    if status == 401
        || serde_json::from_slice::<RefusalBody>(body).is_ok_and(|r| r.error == "invalid_grant")
    {
        return CODE_INVALID_GRANT;
    }
    "claude_authorization_failed"
}

fn invalid() -> AbiError {
    AbiError::new(
        "claude_authorization_invalid",
        "Claude authorization response or verified identity is unsupported. Enroll again.",
    )
}

#[path = "claude_import.rs"]
mod import;
pub use import::CredentialImport;
