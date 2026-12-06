use std::collections::BTreeMap;

use olp_domain::oif::{self, Document, Kind, Limits};
use olp_plugins::HttpTransport;
use olp_plugins::abi::{
    AbiError, CODE_HTTP_FAILED, CODE_INVALID_GRANT, CODE_STATE_MISMATCH, GRANT_INPUT_SECRET, Grant,
    GrantAuthentication, GrantAuthorization, GrantExchange, GrantRefresh, GrantStart, Hosting,
    HttpRequest, Manifest, Profile, ProfileOption, SignRequest, SignResult,
};
use serde::{Deserialize, Serialize};

use crate::crypto::{form_urlencode, generate_pkce_verifier, pkce_s256_challenge, url_path_escape};

pub const PROFILE_ID: &str = "antigravity-subscription";
pub const ISSUER: &str = "https://accounts.google.com";
pub const TOKEN_ENDPOINT: &str = "https://oauth2.googleapis.com/token";
pub const USER_INFO_ENDPOINT: &str = "https://openidconnect.googleapis.com/v1/userinfo";
pub const UPSTREAM: &str = "https://daily-cloudcode-pa.googleapis.com";
pub const PROJECT_ENDPOINT: &str =
    "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist";
pub const REDIRECT_URI: &str = "http://127.0.0.1:51121/oauth-callback";
pub const ANTIGRAVITY_AUTH_USER_AGENT: &str =
    "antigravity/hub/2.35.2 (aidev_client; os_type=darwin; arch=arm64; cl=1029311855)";
pub const ANTIGRAVITY_API_CLIENT: &str = "gl-node/22.21.1";
const LOAD_CODE_ASSIST_BODY: &str = r#"{"metadata":{"ideType":"ANTIGRAVITY","platform":"PLATFORM_UNSPECIFIED","pluginType":"GEMINI"}}"#;

const MAX_TOKEN_LEN: usize = 16 << 10;
const MAX_CREDENTIAL_LEN: usize = 8 << 10;
const MAX_RESPONSE_BYTES: usize = 64 << 10;

pub fn manifest() -> Manifest {
    Manifest {
        name: "antigravity".to_owned(),
        version: "0.1.0".to_owned(),
        description: "Headless Antigravity enrollment. Controlled protocol support does not qualify live subscription inference.".to_owned(),
        origins: vec![
            ISSUER.to_owned(),
            "https://oauth2.googleapis.com".to_owned(),
            "https://openidconnect.googleapis.com".to_owned(),
            UPSTREAM.to_owned(),
        ],
        profiles: vec![Profile {
            id: PROFILE_ID.to_owned(),
            label: "Antigravity subscription (code-mode only)".to_owned(),
            dialect: "gemini-generate-content".to_owned(),
            signing: true,
            options: vec![ProfileOption {
                name: "client_id".to_owned(),
                label: "OAuth client ID".to_owned(),
                description: "The operator supplies an authorized Google desktop OAuth client. Paste its secret only when completing enrollment.".to_owned(),
                pattern: r"^[a-zA-Z0-9._-]+\.apps\.googleusercontent\.com$".to_owned(),
                ..ProfileOption::default()
            }],
            grant: Some(GrantAuthentication {
                input: GRANT_INPUT_SECRET.to_owned(),
                facts: vec!["subject".to_owned(), "project_id".to_owned()],
            }),
            hosting: Hosting {
                address: UPSTREAM.to_owned(),
                headers: BTreeMap::from([(
                    "Authorization".to_owned(),
                    "Bearer {credential}".to_owned(),
                )]),
                ..Hosting::default()
            },
        }],
        ..Manifest::default()
    }
}

pub fn principal(subject: &str, project: &str) -> String {
    if !is_identifier(subject) || !is_identifier(project) {
        return String::new();
    }
    format!(
        "{ISSUER}/{}/{}",
        url_path_escape(subject),
        url_path_escape(project)
    )
}

fn is_identifier(value: &str) -> bool {
    (1..=256).contains(&value.len())
        && !value.contains(['\r', '\n', '\0', '/', '\\'])
        && value.trim() == value
}

fn valid_client_id(value: &str) -> bool {
    is_identifier(value) && value.ends_with(".apps.googleusercontent.com")
}

fn valid_credential(value: &str) -> bool {
    !value.is_empty() && value.len() <= MAX_CREDENTIAL_LEN && !value.contains(['\r', '\n', '\0'])
}

#[derive(Serialize, Deserialize)]
struct Session {
    client_id: String,
    verifier: String,
    state: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
struct RefreshAuthorization {
    client_id: String,
    client_secret: String,
    #[serde(rename = "refresh_token")]
    token: String,
}

#[derive(Deserialize)]
struct OAuthTokenResponse {
    #[serde(default)]
    access_token: String,
    #[serde(default)]
    refresh_token: String,
    #[serde(default)]
    token_type: String,
    #[serde(default)]
    expires_in: i64,
}

struct VerifiedIdentity {
    principal: String,
    facts: BTreeMap<String, String>,
}

pub struct AntigravityAuthAdapter<T> {
    transport: T,
}

impl<T> AntigravityAuthAdapter<T> {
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
        let cid = start
            .options
            .get("client_id")
            .map(String::as_str)
            .unwrap_or_default();
        if start.profile != PROFILE_ID || !valid_client_id(cid) {
            return Err(invalid());
        }
        let state = Session {
            client_id: cid.to_owned(),
            verifier: generate_pkce_verifier(),
            state: generate_pkce_verifier(),
        };
        let encoded = serde_json::to_string(&state).map_err(|_| invalid())?;
        let challenge = pkce_s256_challenge(&state.verifier);
        let scope = [
            "openid",
            "https://www.googleapis.com/auth/userinfo.email",
            "https://www.googleapis.com/auth/userinfo.profile",
            "https://www.googleapis.com/auth/cloud-platform",
            "https://www.googleapis.com/auth/cclog",
            "https://www.googleapis.com/auth/experimentsandconfigs",
        ]
        .join(" ");
        let query = form_urlencode(&[
            ("access_type", "offline"),
            ("client_id", &state.client_id),
            ("code_challenge", &challenge),
            ("code_challenge_method", "S256"),
            ("prompt", "consent"),
            ("redirect_uri", REDIRECT_URI),
            ("response_type", "code"),
            ("scope", &scope),
            ("state", &state.state),
        ]);
        Ok(GrantAuthorization {
            session: encoded,
            url: format!("{ISSUER}/o/oauth2/v2/auth?{query}"),
            device: None,
        })
    }
}

impl<T: HttpTransport> AntigravityAuthAdapter<T> {
    pub async fn exchange_grant(&self, exchange: &GrantExchange) -> Result<Grant, AbiError> {
        #[derive(Deserialize)]
        struct ExchangeInput {
            #[serde(default)]
            callback_url: String,
            #[serde(default)]
            client_secret: String,
        }
        let cid = exchange
            .options
            .get("client_id")
            .map(String::as_str)
            .unwrap_or_default();
        if exchange.profile != PROFILE_ID
            || exchange.session.len() > MAX_TOKEN_LEN
            || exchange.input.len() > MAX_TOKEN_LEN
        {
            return Err(invalid());
        }
        let state: Session = serde_json::from_str(&exchange.session).map_err(|_| invalid())?;
        let input: ExchangeInput = serde_json::from_str(&exchange.input).map_err(|_| invalid())?;
        if state.client_id != cid
            || !valid_client_id(&state.client_id)
            || state.verifier.len() < 43
            || state.state.len() < 43
            || !valid_credential(&input.client_secret)
        {
            return Err(invalid());
        }
        let code = parse_google_callback(&input.callback_url, &state.state)?;
        let form = form_urlencode(&[
            ("client_id", &state.client_id),
            ("client_secret", &input.client_secret),
            ("code", &code),
            ("code_verifier", &state.verifier),
            ("grant_type", "authorization_code"),
            ("redirect_uri", REDIRECT_URI),
        ]);
        let token = self.token_call(form).await?;
        self.build_grant(
            &token,
            RefreshAuthorization {
                client_id: state.client_id,
                client_secret: input.client_secret,
                token: token.refresh_token.clone(),
            },
        )
        .await
    }

    pub async fn refresh_grant(&self, refresh: &GrantRefresh) -> Result<Grant, AbiError> {
        let cid = refresh
            .options
            .get("client_id")
            .map(String::as_str)
            .unwrap_or_default();
        if refresh.profile != PROFILE_ID || refresh.refresh_token.len() > MAX_TOKEN_LEN {
            return Err(invalid());
        }
        let authorization: RefreshAuthorization =
            serde_json::from_str(&refresh.refresh_token).map_err(|_| invalid())?;
        let subject = refresh
            .facts
            .get("subject")
            .map(String::as_str)
            .unwrap_or_default();
        let project = refresh
            .facts
            .get("project_id")
            .map(String::as_str)
            .unwrap_or_default();
        if authorization.client_id != cid
            || !valid_client_id(&authorization.client_id)
            || !valid_credential(&authorization.client_secret)
            || !valid_credential(&authorization.token)
            || principal(subject, project).is_empty()
        {
            return Err(invalid());
        }
        let form = form_urlencode(&[
            ("client_id", &authorization.client_id),
            ("client_secret", &authorization.client_secret),
            ("grant_type", "refresh_token"),
            ("refresh_token", &authorization.token),
        ]);
        let token = self.token_call(form).await?;
        let next_refresh = if token.refresh_token.is_empty() {
            authorization.token.clone()
        } else {
            token.refresh_token.clone()
        };
        let grant = self
            .build_grant(
                &token,
                RefreshAuthorization {
                    client_id: authorization.client_id,
                    client_secret: authorization.client_secret,
                    token: next_refresh,
                },
            )
            .await?;
        if grant.facts != refresh.facts {
            return Err(AbiError::new(
                CODE_INVALID_GRANT,
                "The refreshed authorization names a different subject or project. Enroll again.",
            ));
        }
        Ok(grant)
    }

    async fn token_call(&self, form: String) -> Result<OAuthTokenResponse, AbiError> {
        let response = self
            .transport
            .send(HttpRequest {
                method: "POST".to_owned(),
                url: TOKEN_ENDPOINT.to_owned(),
                header: BTreeMap::from([
                    (
                        "Content-Type".to_owned(),
                        vec!["application/x-www-form-urlencoded".to_owned()],
                    ),
                    (
                        "User-Agent".to_owned(),
                        vec![ANTIGRAVITY_AUTH_USER_AGENT.to_owned()],
                    ),
                ]),
                body: form.into_bytes(),
            })
            .await
            .map_err(|_| {
                AbiError::new(
                    CODE_HTTP_FAILED,
                    "The authorization request did not complete.",
                )
            })?;
        if response.status != 200 {
            #[derive(Deserialize)]
            struct ErrBody {
                #[serde(default)]
                error: String,
            }
            if serde_json::from_slice::<ErrBody>(&response.body)
                .is_ok_and(|e| e.error == "invalid_grant")
            {
                return Err(AbiError::new(
                    CODE_INVALID_GRANT,
                    "The authorization server refused the grant. Enroll again.",
                ));
            }
            return Err(AbiError::new(
                CODE_HTTP_FAILED,
                "The authorization request did not complete.",
            ));
        }
        serde_json::from_slice(&response.body).map_err(|_| invalid())
    }

    async fn build_grant(
        &self,
        token: &OAuthTokenResponse,
        authorization: RefreshAuthorization,
    ) -> Result<Grant, AbiError> {
        if !valid_credential(&token.access_token)
            || !token.token_type.eq_ignore_ascii_case("Bearer")
            || !valid_credential(&authorization.token)
            || token.expires_in <= 0
        {
            return Err(invalid());
        }
        let identity = self.identity(&token.access_token).await?;
        let encoded = serde_json::to_string(&authorization).map_err(|_| invalid())?;
        if encoded.len() > MAX_TOKEN_LEN {
            return Err(invalid());
        }
        Ok(Grant {
            access_token: token.access_token.clone(),
            refresh_token: encoded,
            expires_in: token.expires_in,
            principal: identity.principal,
            facts: identity.facts,
        })
    }

    async fn identity(&self, access_token: &str) -> Result<VerifiedIdentity, AbiError> {
        let profile = self
            .fetch_json(HttpRequest {
                method: "GET".to_owned(),
                url: USER_INFO_ENDPOINT.to_owned(),
                header: BTreeMap::from([
                    (
                        "Authorization".to_owned(),
                        vec![format!("Bearer {access_token}")],
                    ),
                    (
                        "User-Agent".to_owned(),
                        vec![ANTIGRAVITY_AUTH_USER_AGENT.to_owned()],
                    ),
                ]),
                body: Vec::new(),
            })
            .await?;
        let subject = profile
            .root()
            .lookup("sub")
            .and_then(|v| v.text())
            .unwrap_or_default();

        let project = self
            .fetch_json(HttpRequest {
                method: "POST".to_owned(),
                url: PROJECT_ENDPOINT.to_owned(),
                header: BTreeMap::from([
                    (
                        "Authorization".to_owned(),
                        vec![format!("Bearer {access_token}")],
                    ),
                    (
                        "Content-Type".to_owned(),
                        vec!["application/json".to_owned()],
                    ),
                    (
                        "User-Agent".to_owned(),
                        vec![ANTIGRAVITY_AUTH_USER_AGENT.to_owned()],
                    ),
                    (
                        "X-Goog-Api-Client".to_owned(),
                        vec![ANTIGRAVITY_API_CLIENT.to_owned()],
                    ),
                ]),
                body: LOAD_CODE_ASSIST_BODY.as_bytes().to_vec(),
            })
            .await?;
        let project_id = project
            .root()
            .lookup("cloudaicompanionProject")
            .map(|v| extract_project_identifier(&v))
            .unwrap_or_default();
        let princ = principal(&subject, &project_id);
        if princ.is_empty() {
            return Err(invalid());
        }
        Ok(VerifiedIdentity {
            principal: princ,
            facts: BTreeMap::from([
                ("subject".to_owned(), subject),
                ("project_id".to_owned(), project_id),
            ]),
        })
    }

    async fn fetch_json(&self, request: HttpRequest) -> Result<Document, AbiError> {
        let response = self.transport.send(request).await.map_err(|_| invalid())?;
        if response.status != 200 || response.body.len() > MAX_RESPONSE_BYTES {
            return Err(invalid());
        }
        let doc = oif::parse_json(&response.body, Limits::default()).map_err(|_| invalid())?;
        if doc.root().kind() != Kind::Object {
            return Err(invalid());
        }
        Ok(doc)
    }
}

#[path = "antigravity_import.rs"]
mod import;
pub use import::CredentialImport;
use import::parse_google_callback;

fn extract_project_identifier(value: &oif::Value) -> String {
    if let Some(text) = value.text() {
        return text;
    }
    value
        .lookup("id")
        .and_then(|v| v.text())
        .unwrap_or_default()
}

fn invalid() -> AbiError {
    AbiError::new(
        "antigravity_authorization_invalid",
        "Antigravity authorization or verified subject/project evidence is unsupported. Enroll again.",
    )
}
