use std::collections::BTreeMap;

use base64::Engine;
use base64::engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD};
use chrono::{DateTime, Utc};
use jsonwebtoken::jwk::{Jwk, JwkSet, PublicKeyUse};
use jsonwebtoken::{Algorithm, DecodingKey, Validation, decode, decode_header};
use olp_access::AccessError;
use olp_domain::problem::Problem;
use olp_platform::secrets::SealPurpose;
use rand::Rng;
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};
use subtle::ConstantTimeEq;
use url::Url;
use uuid::Uuid;

use crate::federated::encode_query_component;
use crate::oidc::config::{DiscoveredOidc, OidcAuthStyle, OidcConfiguration, OidcRoleClaims};
use crate::state::IdentityState;
use crate::validation::normalize_email;

const MAX_ID_TOKEN_BYTES: usize = 65_536;
const SUPPORTED_ALGS: [Algorithm; 3] = [Algorithm::RS256, Algorithm::ES256, Algorithm::EdDSA];

#[derive(Debug, Clone)]
pub struct VerifiedOidcIdentity {
    pub subject: String,
    pub email: String,
    pub groups: Vec<String>,
    pub claims: BTreeMap<String, Value>,
    pub role_claims: OidcRoleClaims,
}

#[derive(Debug, Clone, Copy)]
pub struct AuthorizationUrlParams<'a> {
    pub auth_endpoint: &'a str,
    pub client_id: &'a str,
    pub redirect_uri: &'a str,
    pub scopes: &'a [String],
    pub state: &'a str,
    pub nonce: &'a str,
    pub verifier: &'a str,
    pub reauthenticate: bool,
}

#[derive(Deserialize)]
struct TokenEndpointResponse {
    id_token: Option<String>,
}

pub fn generate_pkce_verifier() -> String {
    let mut bytes = [0_u8; 32];
    rand::rng().fill_bytes(&mut bytes);
    URL_SAFE_NO_PAD.encode(bytes)
}

pub fn pkce_s256_challenge(verifier: &str) -> String {
    let digest = Sha256::digest(verifier.as_bytes());
    URL_SAFE_NO_PAD.encode(digest)
}

pub fn build_authorization_url(params: &AuthorizationUrlParams<'_>) -> Result<String, AccessError> {
    let mut url = Url::parse(params.auth_endpoint)
        .map_err(|_| AccessError::Unexpected("invalid_oidc_auth_url"))?;
    {
        let mut pairs = url.query_pairs_mut();
        pairs.append_pair("client_id", params.client_id);
        pairs.append_pair("code_challenge", &pkce_s256_challenge(params.verifier));
        pairs.append_pair("code_challenge_method", "S256");
        if params.reauthenticate {
            pairs.append_pair("max_age", "0");
        }
        pairs.append_pair("nonce", params.nonce);
        if params.reauthenticate {
            pairs.append_pair("prompt", "login");
        }
        pairs.append_pair("redirect_uri", params.redirect_uri);
        pairs.append_pair("response_type", "code");
        pairs.append_pair("scope", &params.scopes.join(" "));
        pairs.append_pair("state", params.state);
    }
    Ok(url.to_string())
}

pub async fn exchange_oidc_identity(
    state: &IdentityState,
    discovered: &DiscoveredOidc,
    cfg: &OidcConfiguration,
    code: &str,
    verifier: &str,
    expected_nonce: &str,
    kind: &str,
) -> Result<VerifiedOidcIdentity, AccessError> {
    let mut client_secret = if cfg.has_client_secret {
        let cfg_uuid = Uuid::parse_str(&cfg.id).map_err(|_| Problem::not_found())?;
        let data = state
            .access()
            .key_ring()
            .read(
                state.access().pool(),
                state.access().installation(),
                cfg_uuid,
                SealPurpose::OidcClientSecret,
            )
            .await?;
        String::from_utf8(data).map_err(|_| AccessError::Unexpected("invalid_oidc_secret"))?
    } else {
        String::new()
    };

    let raw_id_token = exchange_authorization_code(
        state,
        discovered,
        &cfg.client_id,
        &client_secret,
        code,
        verifier,
    )
    .await;
    client_secret.clear();
    client_secret.shrink_to_fit();
    let raw_id_token = raw_id_token?;

    let jwks = fetch_jwks(state, &discovered.metadata.jwks_uri).await?;
    let claims = verify_id_token_with_jwks(
        &raw_id_token,
        &jwks,
        &cfg.issuer,
        &cfg.client_id,
        expected_nonce,
    )?;
    let subject = claims
        .get("sub")
        .and_then(Value::as_str)
        .unwrap_or_default();
    decode_oidc_verified_claims(&claims, subject, kind, cfg, Utc::now()).map_err(Into::into)
}

fn build_token_request(
    discovered: &DiscoveredOidc,
    client_id: &str,
    client_secret: &str,
    code: &str,
    verifier: &str,
) -> Result<reqwest::Request, Problem> {
    let token_url = Url::parse(&discovered.metadata.token_endpoint).map_err(|_| {
        Problem::fail(
            403,
            "oidc_token_invalid",
            "The identity provider token could not be verified.",
        )
    })?;
    let mut form_pairs: Vec<(&str, &str)> = vec![
        ("grant_type", "authorization_code"),
        ("code", code),
        ("redirect_uri", &discovered.redirect_uri),
        ("code_verifier", verifier),
    ];
    let mut req = reqwest::Request::new(http::Method::POST, token_url);
    req.headers_mut().insert(
        http::header::CONTENT_TYPE,
        http::HeaderValue::from_static("application/x-www-form-urlencoded"),
    );
    req.headers_mut().insert(
        http::header::ACCEPT,
        http::HeaderValue::from_static("application/json"),
    );
    match discovered.auth_style {
        OidcAuthStyle::InHeader => {
            let credentials = format!(
                "{}:{}",
                encode_query_component(client_id),
                encode_query_component(client_secret)
            );
            let header_val = format!("Basic {}", STANDARD.encode(credentials.as_bytes()));
            let value = http::HeaderValue::from_str(&header_val).map_err(|_| {
                Problem::fail(
                    403,
                    "oidc_token_invalid",
                    "The identity provider token could not be verified.",
                )
            })?;
            req.headers_mut().insert(http::header::AUTHORIZATION, value);
        }
        OidcAuthStyle::InParams => {
            form_pairs.push(("client_id", client_id));
            if !client_secret.is_empty() {
                form_pairs.push(("client_secret", client_secret));
            }
        }
    }
    let body = url::form_urlencoded::Serializer::new(String::new())
        .extend_pairs(form_pairs)
        .finish();
    *req.body_mut() = Some(reqwest::Body::from(body));
    Ok(req)
}

async fn exchange_authorization_code(
    state: &IdentityState,
    discovered: &DiscoveredOidc,
    client_id: &str,
    client_secret: &str,
    code: &str,
    verifier: &str,
) -> Result<String, AccessError> {
    let req = build_token_request(discovered, client_id, client_secret, code, verifier)?;
    let (status, resp_body) = state
        .identity_http()
        .execute_bounded(req)
        .await
        .map_err(|_| {
            Problem::fail(
                403,
                "oidc_token_invalid",
                "The identity provider token could not be verified.",
            )
        })?;
    if !status.is_success() {
        return Err(Problem::fail(
            403,
            "oidc_token_invalid",
            "The identity provider token could not be verified.",
        )
        .into());
    }
    let parsed: TokenEndpointResponse = serde_json::from_slice(&resp_body).map_err(|_| {
        Problem::fail(
            403,
            "oidc_token_invalid",
            "The identity provider did not supply a valid identity token.",
        )
    })?;
    let Some(raw) = parsed
        .id_token
        .filter(|t| !t.is_empty() && t.len() <= MAX_ID_TOKEN_BYTES)
    else {
        return Err(Problem::fail(
            403,
            "oidc_token_invalid",
            "The identity provider did not supply a valid identity token.",
        )
        .into());
    };
    Ok(raw)
}

async fn fetch_jwks(state: &IdentityState, jwks_uri: &str) -> Result<JwkSet, AccessError> {
    let (status, body) = state
        .identity_http()
        .get_bounded(jwks_uri)
        .await
        .map_err(|_| invalid_id_token_problem())?;
    if status != http::StatusCode::OK {
        return Err(invalid_id_token_problem().into());
    }
    serde_json::from_slice(&body).map_err(|_| invalid_id_token_problem().into())
}

pub fn verify_id_token_with_jwks(
    raw_token: &str,
    jwks: &JwkSet,
    expected_issuer: &str,
    expected_client_id: &str,
    expected_nonce: &str,
) -> Result<BTreeMap<String, Value>, Problem> {
    if raw_token.len() > MAX_ID_TOKEN_BYTES {
        return Err(invalid_id_token_problem());
    }
    let header = decode_header(raw_token).map_err(|_| invalid_id_token_problem())?;
    if !SUPPORTED_ALGS.contains(&header.alg) {
        return Err(invalid_id_token_problem());
    }
    let candidates = matching_jwks(jwks, header.kid.as_deref());
    if candidates.is_empty() {
        return Err(invalid_id_token_problem());
    }
    let mut validation = Validation::new(header.alg);
    validation.set_issuer(&[expected_issuer]);
    validation.set_audience(&[expected_client_id]);
    validation.set_required_spec_claims(&["exp", "iss", "aud", "sub"]);
    validation.validate_exp = true;

    let mut verified_claims = None;
    for jwk in candidates {
        let Ok(decoding_key) = DecodingKey::from_jwk(jwk) else {
            continue;
        };
        if let Ok(token_data) =
            decode::<BTreeMap<String, Value>>(raw_token, &decoding_key, &validation)
        {
            verified_claims = Some(token_data.claims);
            break;
        }
    }
    let Some(claims) = verified_claims else {
        return Err(invalid_id_token_problem());
    };
    if let Some(Value::Array(audiences)) = claims.get("aud")
        && audiences.len() > 1
        && claims.get("azp").and_then(Value::as_str) != Some(expected_client_id)
    {
        return Err(invalid_id_token_problem());
    }
    let token_nonce = claims
        .get("nonce")
        .and_then(Value::as_str)
        .unwrap_or_default();
    if !bool::from(token_nonce.as_bytes().ct_eq(expected_nonce.as_bytes())) {
        return Err(invalid_id_token_problem());
    }
    Ok(claims)
}

fn matching_jwks<'a>(jwks: &'a JwkSet, kid: Option<&str>) -> Vec<&'a Jwk> {
    jwks.keys
        .iter()
        .filter(|jwk| {
            let sig_use = matches!(
                jwk.common.public_key_use,
                None | Some(PublicKeyUse::Signature)
            );
            let kid_match = match kid {
                Some(expected) => jwk.common.key_id.as_deref() == Some(expected),
                None => true,
            };
            sig_use && kid_match
        })
        .collect()
}

pub fn decode_oidc_verified_claims(
    claims: &BTreeMap<String, Value>,
    subject: &str,
    kind: &str,
    cfg: &OidcConfiguration,
    now: DateTime<Utc>,
) -> Result<VerifiedOidcIdentity, Problem> {
    if subject.is_empty() || subject.len() > 255 {
        return Err(Problem::fail(
            403,
            "oidc_claims_invalid",
            "A bounded identity subject is required.",
        ));
    }
    let Some(address) = claims.get(&cfg.email_claim).and_then(Value::as_str) else {
        return Err(Problem::fail(
            403,
            "oidc_email_unverified",
            "A verified email address is required.",
        ));
    };
    let Some(email_verified) = claims.get("email_verified").and_then(Value::as_bool) else {
        return Err(Problem::fail(
            403,
            "oidc_email_unverified",
            "A verified email address is required.",
        ));
    };
    let Ok(normalized_email) = normalize_email(address) else {
        return Err(Problem::fail(
            403,
            "oidc_email_unverified",
            "A verified email address is required.",
        ));
    };
    if !email_verified {
        return Err(Problem::fail(
            403,
            "oidc_email_unverified",
            "A verified email address is required.",
        ));
    }
    let groups = parse_groups_claim(claims.get(&cfg.groups_claim))?;
    if kind == "reauthenticate" {
        verify_oidc_auth_time(claims, now)?;
    }
    let role_claims = OidcRoleClaims {
        client_id: cfg.client_id.clone(),
        scopes: cfg.scopes.clone(),
        email_claim: cfg.email_claim.clone(),
        groups_claim: cfg.groups_claim.clone(),
        email: normalized_email.clone(),
        groups: groups.clone(),
    };
    Ok(VerifiedOidcIdentity {
        subject: subject.to_owned(),
        email: normalized_email,
        groups,
        claims: claims.clone(),
        role_claims,
    })
}

fn parse_groups_claim(raw: Option<&Value>) -> Result<Vec<String>, Problem> {
    let Some(value) = raw else {
        return Ok(Vec::new());
    };
    if value.is_null() {
        return Ok(Vec::new());
    }
    let Some(items) = value.as_array() else {
        return Err(Problem::fail(
            403,
            "oidc_claims_invalid",
            "The groups claim must be an array of strings.",
        ));
    };
    if items.len() > 500 {
        return Err(Problem::fail(
            403,
            "oidc_claims_invalid",
            "The groups claim is too large.",
        ));
    }
    let mut groups = Vec::with_capacity(items.len());
    for item in items {
        let Some(text) = item.as_str() else {
            return Err(Problem::fail(
                403,
                "oidc_claims_invalid",
                "The groups claim must be an array of strings.",
            ));
        };
        groups.push(text.to_owned());
    }
    Ok(groups)
}

pub fn verify_oidc_auth_time(
    claims: &BTreeMap<String, Value>,
    now: DateTime<Utc>,
) -> Result<(), Problem> {
    let Some(auth_time) = claims.get("auth_time").and_then(Value::as_i64) else {
        return Err(Problem::fail(
            403,
            "oidc_recent_auth_required",
            "The provider must confirm a recent authentication.",
        ));
    };
    let min_time = (now - chrono::Duration::minutes(5)).timestamp();
    let max_time = (now + chrono::Duration::minutes(1)).timestamp();
    if auth_time < min_time || auth_time > max_time {
        return Err(Problem::fail(
            403,
            "oidc_recent_auth_required",
            "The provider must confirm a recent authentication.",
        ));
    }
    Ok(())
}

fn invalid_id_token_problem() -> Problem {
    Problem::fail(
        403,
        "oidc_token_invalid",
        "The identity token signature, issuer, audience, expiry, or nonce is invalid.",
    )
}
