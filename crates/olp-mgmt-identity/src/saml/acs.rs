use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::RawQuery;
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Duration, Utc};
use http::{StatusCode, header};
use olp_access::{AccessError, Reply, RequestMeta};
use olp_domain::problem::{Problem, validate_text};
use olp_platform::secrets::{DigestPurpose, SealPurpose};
use uuid::Uuid;

use super::config::{load_saml, load_saml_provider};
use super::flow::{SAML_FLOW_TTL, read_saml_flow_pool};
use super::protocol::{extract_attributes, verify_response};
use super::types::{SKEW_SECS, SamlConfiguration, SamlFacts, SamlFlow, VerifiedAssertion};
use crate::federated::{EXPIRED_CLEANUP_LIMIT, encode_query_component};
use crate::shared::admit_auth;
use crate::state::IdentityState;
use crate::validation::normalize_email;

pub async fn saml_acs(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    RawQuery(raw_query): RawQuery,
    body: Bytes,
) -> Result<Reply<()>, AccessError> {
    admit_auth(state.access(), &meta, "saml_callback", "").await?;
    let (saml_response_b64, relay_state) =
        parse_acs_form(&meta.headers, raw_query.as_deref(), &body)?;
    let (flow, _, received) = read_saml_flow_pool(&state, &relay_state).await?;
    if received.is_some() {
        return Err(Problem::fail(
            403,
            "saml_flow_invalid",
            "This SAML response was already received.",
        )
        .into());
    }
    let cfg = load_saml(state.access().pool()).await?;
    if !cfg.enabled || cfg.etag != flow.configuration_etag {
        return Err(
            Problem::fail(403, "saml_flow_invalid", "The SAML configuration changed.").into(),
        );
    }
    let (assertion, verified_flow) =
        verify_saml_response(&state, &cfg, flow, &saml_response_b64).await?;
    record_saml_assertion(&state, &cfg, verified_flow, &assertion, &relay_state).await
}

async fn verify_saml_response(
    state: &IdentityState,
    cfg: &SamlConfiguration,
    flow: SamlFlow,
    saml_response_b64: &str,
) -> Result<(VerifiedAssertion, SamlFlow), AccessError> {
    let loaded = load_saml_provider(state, cfg).await?;
    let compact: String = saml_response_b64
        .chars()
        .filter(|&c| c != '\r' && c != '\n')
        .collect();
    let mut raw = STANDARD.decode(compact.as_bytes()).map_err(|_| {
        Problem::fail(
            403,
            "saml_assertion_invalid",
            "The SAML response could not be verified.",
        )
    })?;
    let now = Utc::now();
    let verified = verify_response(&loaded.sp, &loaded.metadata, &raw, &flow.request_id, now);
    raw.fill(0);
    let assertion = verified.map_err(|_| {
        Problem::fail(
            403,
            "saml_assertion_invalid",
            "The SAML response could not be verified.",
        )
    })?;

    let skew = Duration::seconds(SKEW_SECS);
    let flow_started = flow.expires_at - Duration::seconds(SAML_FLOW_TTL.as_secs().cast_signed());
    if flow.kind != "login"
        && (assertion.authn_instant < flow_started - skew
            || assertion.authn_instant > Utc::now() + skew)
    {
        return Err(Problem::fail(
            403,
            "saml_authentication_not_recent",
            "Authenticate again at the identity provider.",
        )
        .into());
    }

    let attrs = extract_attributes(&assertion).map_err(|_| {
        Problem::fail(
            403,
            "saml_claims_invalid",
            "The SAML identity lacks the configured email attribute.",
        )
    })?;
    let Some(email_values) = attrs.get(&cfg.email_attribute).filter(|v| v.len() == 1) else {
        return Err(Problem::fail(
            403,
            "saml_claims_invalid",
            "The SAML identity lacks the configured email attribute.",
        )
        .into());
    };
    let address = normalize_email(&email_values[0]).map_err(|_| {
        Problem::fail(
            403,
            "saml_claims_invalid",
            "The SAML email attribute is invalid.",
        )
    })?;
    let groups = attrs
        .get(&cfg.groups_attribute)
        .cloned()
        .unwrap_or_default();
    let name = attrs
        .get(&cfg.name_attribute)
        .filter(|v| v.len() == 1 && validate_text("display_name", &v[0], 100).is_ok())
        .map_or_else(|| address.clone(), |v| v[0].clone());

    let mut verified_flow = flow;
    verified_flow.facts = Some(SamlFacts {
        email: address,
        groups,
        email_attribute: cfg.email_attribute.clone(),
        groups_attribute: cfg.groups_attribute.clone(),
    });
    verified_flow.subject.clone_from(&assertion.name_id.value);
    verified_flow.name = name;
    Ok((assertion, verified_flow))
}

async fn record_saml_assertion(
    state: &Arc<IdentityState>,
    cfg: &SamlConfiguration,
    flow: SamlFlow,
    assertion: &VerifiedAssertion,
    state_param: &str,
) -> Result<Reply<()>, AccessError> {
    let state_clone = Arc::clone(state);
    let entity_id = cfg.idp_entity_id.clone();
    let assertion_id = assertion.id.clone();
    let assertion_expiry = assertion.conditions.not_on_or_after + Duration::seconds(SKEW_SECS);
    let clamped_expiry = clamp_saml_expiry(flow.expires_at, assertion);
    let location = format!(
        "/api/v1/saml/complete?state={}",
        encode_query_component(state_param)
    );

    state
        .access()
        .serialize(move |tx| {
            Box::pin(async move {
                persist_saml_assertion_tx(
                    &state_clone,
                    tx,
                    flow,
                    &entity_id,
                    &assertion_id,
                    assertion_expiry,
                    clamped_expiry,
                )
                .await?;
                Ok((
                    Reply::empty(StatusCode::SEE_OTHER).with_location(location),
                    true,
                ))
            })
        })
        .await
}

async fn persist_saml_assertion_tx(
    state: &IdentityState,
    tx: &mut sqlx::Transaction<'_, sqlx::Postgres>,
    mut flow: SamlFlow,
    entity_id: &str,
    assertion_id: &str,
    assertion_expiry: DateTime<Utc>,
    clamped_expiry: DateTime<Utc>,
) -> Result<(), AccessError> {
    let current = load_saml(&mut **tx).await?;
    if !current.enabled || current.etag != flow.configuration_etag {
        return Err(
            Problem::fail(403, "saml_flow_invalid", "The SAML configuration changed.").into(),
        );
    }
    sqlx::query(
        "DELETE FROM olp.saml_assertion_replays \
         WHERE digest IN ( \
             SELECT digest FROM olp.saml_assertion_replays \
             WHERE expires_at <= now() LIMIT $1 \
         )",
    )
    .bind(EXPIRED_CLEANUP_LIMIT)
    .execute(&mut **tx)
    .await?;

    let replay_input = encode_go_json_pair(entity_id, assertion_id);
    let replay_digest = state
        .access()
        .auth_key()
        .digest(DigestPurpose::SamlAssertion, &replay_input);
    let inserted = sqlx::query(
        "INSERT INTO olp.saml_assertion_replays(digest, expires_at) \
         VALUES($1, $2) ON CONFLICT DO NOTHING",
    )
    .bind(replay_digest.as_slice())
    .bind(assertion_expiry)
    .execute(&mut **tx)
    .await?;
    if inserted.rows_affected() != 1 {
        return Err(
            Problem::fail(403, "saml_assertion_replayed", "Start SAML sign-in again.").into(),
        );
    }

    flow.expires_at = clamped_expiry;
    let flow_uuid =
        Uuid::parse_str(&flow.id).map_err(|_| AccessError::Unexpected("invalid_flow_uuid"))?;
    let flow_update = sqlx::query(
        "UPDATE olp.saml_flows SET received_at = now(), expires_at = $2 \
         WHERE id = $1 AND received_at IS NULL AND expires_at > clock_timestamp()",
    )
    .bind(flow_uuid)
    .bind(flow.expires_at)
    .execute(&mut **tx)
    .await?;
    if flow_update.rows_affected() != 1 {
        return Err(Problem::fail(403, "saml_flow_invalid", "Start SAML sign-in again.").into());
    }

    let mut data =
        serde_json::to_vec(&flow).map_err(|_| AccessError::Unexpected("flow_marshal_failed"))?;
    let store_res = state
        .access()
        .key_ring()
        .store(
            tx,
            state.access().installation(),
            flow_uuid,
            SealPurpose::SamlFlow,
            &data,
            Some(flow.expires_at),
        )
        .await;
    data.fill(0);
    store_res?;
    Ok(())
}

fn clamp_saml_expiry(initial: DateTime<Utc>, assertion: &VerifiedAssertion) -> DateTime<Utc> {
    let skew = Duration::seconds(SKEW_SECS);
    let mut expires = initial;
    for end in [
        assertion.conditions.not_on_or_after,
        assertion.subject_confirmation_not_on_or_after,
    ] {
        let deadline = end + skew;
        if deadline < expires {
            expires = deadline;
        }
    }
    if let Some(end) = assertion.session_not_on_or_after {
        let deadline = end + skew;
        if deadline < expires {
            expires = deadline;
        }
    }
    expires
}

fn parse_acs_form(
    headers: &http::HeaderMap,
    raw_query: Option<&str>,
    body: &Bytes,
) -> Result<(String, String), Problem> {
    let invalid = || {
        Problem::fail(
            400,
            "saml_response_invalid",
            "Use the configured SAML POST response binding.",
        )
    };
    if raw_query.is_some_and(|q| !q.is_empty()) {
        return Err(invalid());
    }
    let content_type = headers
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    if !content_type.starts_with("application/x-www-form-urlencoded") {
        return Err(invalid());
    }
    let body_str = std::str::from_utf8(body).map_err(|_| invalid())?;
    let mut saml_response: Option<String> = None;
    let mut relay_state: Option<String> = None;
    let mut field_count = 0_usize;

    for pair in body_str.split('&') {
        if pair.is_empty() {
            continue;
        }
        field_count += 1;
        let (raw_key, raw_val) = pair.split_once('=').unwrap_or((pair, ""));
        let key = strict_form_decode(raw_key).ok_or_else(invalid)?;
        let val = strict_form_decode(raw_val).ok_or_else(invalid)?;
        match key.as_str() {
            "SAMLResponse" if saml_response.is_none() => saml_response = Some(val),
            "RelayState" if relay_state.is_none() => relay_state = Some(val),
            _ => return Err(invalid()),
        }
    }
    if field_count != 2 {
        return Err(invalid());
    }
    match (saml_response, relay_state) {
        (Some(resp), Some(state)) => Ok((resp, state)),
        _ => Err(invalid()),
    }
}

pub(crate) fn strict_form_decode(input: &str) -> Option<String> {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        match bytes[i] {
            b'+' => {
                out.push(b' ');
                i += 1;
            }
            b'%' => {
                if i + 2 >= bytes.len() {
                    return None;
                }
                let hi = hex_nibble(bytes[i + 1])?;
                let lo = hex_nibble(bytes[i + 2])?;
                out.push((hi << 4) | lo);
                i += 3;
            }
            b => {
                out.push(b);
                i += 1;
            }
        }
    }
    String::from_utf8(out).ok()
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn encode_go_json_pair(a: &str, b: &str) -> String {
    let mut out = Vec::with_capacity(a.len() + b.len() + 8);
    out.push(b'[');
    append_go_json_str(&mut out, a);
    out.push(b',');
    append_go_json_str(&mut out, b);
    out.push(b']');
    String::from_utf8(out).unwrap_or_default()
}

fn append_go_json_str(out: &mut Vec<u8>, value: &str) {
    out.push(b'"');
    for ch in value.chars() {
        match ch {
            '"' => out.extend_from_slice(br#"\""#),
            '\\' => out.extend_from_slice(br"\\"),
            '\u{0008}' => out.extend_from_slice(br"\b"),
            '\t' => out.extend_from_slice(br"\t"),
            '\n' => out.extend_from_slice(br"\n"),
            '\u{000c}' => out.extend_from_slice(br"\f"),
            '\r' => out.extend_from_slice(br"\r"),
            '<' => out.extend_from_slice(br"\u003c"),
            '>' => out.extend_from_slice(br"\u003e"),
            '&' => out.extend_from_slice(br"\u0026"),
            '\u{2028}' => out.extend_from_slice(br"\u2028"),
            '\u{2029}' => out.extend_from_slice(br"\u2029"),
            c if (c as u32) < 0x20 => {
                let byte = c as u8;
                let hex_digits = b"0123456789abcdef";
                out.extend_from_slice(br"\u00");
                out.push(hex_digits[usize::from(byte >> 4)]);
                out.push(hex_digits[usize::from(byte & 0x0f)]);
            }
            c => {
                let mut buf = [0_u8; 4];
                out.extend_from_slice(c.encode_utf8(&mut buf).as_bytes());
            }
        }
    }
    out.push(b'"');
}
