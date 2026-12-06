use std::collections::BTreeMap;

use chrono::{DateTime, Utc};
use olp_domain::code::{Adapter, Protocol, Refusal};

use crate::adapter::classify_plans::classify_kimi;
use crate::adapter::classify_plans_more::{classify_minimax, classify_qwen};
use crate::adapter::vendors::KEY_ENROLLMENT_NOTES;
use crate::adapter::{
    AllowanceSignal, AllowanceSignalInfo, CLIENT_CLAUDE_CODE, CLIENT_OPENCODE, ClientSpec,
    Endpoint, IdentityPolicy, ObservationPolicy, Target, Transport, Vendor,
};
use crate::auth::{antigravity, claude, codex};
use crate::contract::{Authorization, GrantCredential};
use crate::headers::{Headers, canonical_header_key};
use crate::plans;

const MAX_CREDENTIAL_SECRET_BYTES: usize = 64 << 10;

pub(crate) fn minimax_plan_vendor() -> Vendor {
    let unqualified = AllowanceSignalInfo {
        signal: AllowanceSignal::RemainsUnqualified,
        reason: "live-qualification-pending",
        active_qualified: false,
    };
    Vendor {
        adapter: Adapter::MiniMaxPlan,
        name: "MiniMax M Plan",
        key_grant: true,
        profiles: &[plans::MINIMAX_PROFILE, plans::MINIMAX_CN_PROFILE],
        manifest_fn: plans::minimax_manifest,
        credential_fn: key_credential,
        allowance_signals: BTreeMap::from([
            (plans::MINIMAX_PROFILE, unqualified),
            (plans::MINIMAX_CN_PROFILE, unqualified),
        ]),
        endpoints: vec![
            Endpoint {
                target: Target::None,
                client_path: "v1/messages",
                upstream_path: "anthropic/v1/messages",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Messages,
                operation: "messages",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
            Endpoint {
                target: Target::None,
                client_path: "v1/chat/completions",
                upstream_path: "v1/chat/completions",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Chat,
                operation: "chat/completions",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
        ],
        translations: Vec::new(),
        model_protocol: None,
        extra_headers: &[],
        clients: vec![
            ClientSpec {
                id: CLIENT_CLAUDE_CODE,
                provider: "",
                url_suffix: "",
                protocol: None,
            },
            ClientSpec {
                id: CLIENT_OPENCODE,
                provider: "minimax-coding-plan",
                url_suffix: "/v1",
                protocol: Some(Protocol::Messages),
            },
        ],
        classify_fn: Some(classify_minimax),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        enrollment_notes: KEY_ENROLLMENT_NOTES,
        notes: &[
            "MiniMax's terms govern M Plan use; OLP forwards this client's requests unmodified but cannot guarantee that MiniMax accepts pooled use.",
            "Active allowance reads are fixture-proven only. Their schema is pinned from the vendor client.",
        ],
        client_notes: BTreeMap::new(),
    }
}

pub(crate) fn kimi_code_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::KimiCode,
        name: "Kimi Code",
        key_grant: true,
        profiles: &[plans::KIMI_PROFILE, plans::KIMI_CN_PROFILE],
        manifest_fn: plans::kimi_manifest,
        credential_fn: key_credential,
        endpoints: vec![
            Endpoint {
                target: Target::None,
                client_path: "v1/messages",
                upstream_path: "v1/messages",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Messages,
                operation: "messages",
                identity: IdentityPolicy::Client,
                credential_header: "X-Api-Key",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
            Endpoint {
                target: Target::None,
                client_path: "v1/chat/completions",
                upstream_path: "v1/chat/completions",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Chat,
                operation: "chat/completions",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
        ],
        translations: Vec::new(),
        model_protocol: None,
        extra_headers: &[],
        clients: vec![
            ClientSpec {
                id: CLIENT_CLAUDE_CODE,
                provider: "",
                url_suffix: "",
                protocol: None,
            },
            ClientSpec {
                id: CLIENT_OPENCODE,
                provider: "kimi-code-plan-global",
                url_suffix: "/v1",
                protocol: None,
            },
        ],
        classify_fn: Some(classify_kimi),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: KEY_ENROLLMENT_NOTES,
        notes: &[
            "Kimi's terms forbid altering the client's identity; OLP forwards this client's own User-Agent and requests unmodified but cannot guarantee that Kimi accepts pooled use.",
        ],
        client_notes: BTreeMap::new(),
    }
}

pub(crate) fn qwen_token_plan_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::QwenTokenPlan,
        name: "Qwen Token Plan",
        key_grant: true,
        profiles: &[
            plans::QWEN_TOKEN_PLAN_PROFILE,
            plans::QWEN_TOKEN_PLAN_CN_PROFILE,
        ],
        manifest_fn: plans::qwen_token_plan_manifest,
        credential_fn: key_credential,
        endpoints: vec![
            Endpoint {
                target: Target::None,
                client_path: "v1/messages",
                upstream_path: "apps/anthropic/v1/messages",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Messages,
                operation: "messages",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
            Endpoint {
                target: Target::None,
                client_path: "v1/chat/completions",
                upstream_path: "compatible-mode/v1/chat/completions",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Chat,
                operation: "chat/completions",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
        ],
        translations: Vec::new(),
        model_protocol: None,
        extra_headers: &[],
        clients: vec![
            ClientSpec {
                id: CLIENT_CLAUDE_CODE,
                provider: "",
                url_suffix: "",
                protocol: None,
            },
            ClientSpec {
                id: CLIENT_OPENCODE,
                provider: "alibaba-token-plan",
                url_suffix: "/v1",
                protocol: None,
            },
        ],
        classify_fn: Some(classify_qwen),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: KEY_ENROLLMENT_NOTES,
        notes: &[
            "Alibaba's terms govern Token Plan use; OLP forwards this client's requests unmodified but cannot guarantee that Alibaba accepts pooled use.",
        ],
        client_notes: BTreeMap::new(),
    }
}

fn decode_grant_credential(secret: &[u8]) -> Result<GrantCredential, Refusal> {
    if secret.len() > MAX_CREDENTIAL_SECRET_BYTES {
        return Err(Refusal::new(503, "code_credential_unavailable"));
    }
    serde_json::from_slice(secret).map_err(|_| Refusal::new(503, "code_credential_unavailable"))
}

pub(crate) fn codex_credential(
    secret: &[u8],
    _profile_id: &str,
    principal: &str,
    _endpoint: &Endpoint,
    now: DateTime<Utc>,
) -> Result<Authorization, Refusal> {
    let credential = decode_grant_credential(secret)?;
    let identity = codex::TokenIdentity::parse(&credential.access_token, now)
        .map_err(|_| Refusal::new(503, "code_principal_mismatch"))?;
    if identity.principal() != principal || identity.facts() != credential.facts {
        return Err(Refusal::new(503, "code_principal_mismatch"));
    }
    let mut headers = Headers::new();
    headers.set(
        "Authorization",
        format!("Bearer {}", credential.access_token),
    );
    headers.set("Chatgpt-Account-Id", identity.account.clone());
    Ok(Authorization {
        principal: identity.principal(),
        headers,
        ..Authorization::default()
    })
}

pub(crate) fn key_credential(
    secret: &[u8],
    profile_id: &str,
    principal: &str,
    endpoint: &Endpoint,
    _now: DateTime<Utc>,
) -> Result<Authorization, Refusal> {
    let credential = decode_grant_credential(secret)?;
    if !credential.facts.is_empty() || !plans::valid_key(&credential.access_token) {
        return Err(Refusal::new(503, "code_credential_unavailable"));
    }
    if plans::principal(profile_id, &credential.access_token) != principal {
        return Err(Refusal::new(503, "code_principal_mismatch"));
    }
    let header_name = canonical_header_key(endpoint.credential_header);
    let value = if header_name == "Authorization" {
        format!("Bearer {}", credential.access_token)
    } else {
        credential.access_token
    };
    let mut headers = Headers::new();
    headers.set(header_name, value);
    Ok(Authorization {
        principal: principal.to_owned(),
        headers,
        ..Authorization::default()
    })
}

pub(crate) fn claude_credential(
    secret: &[u8],
    _profile_id: &str,
    principal: &str,
    _endpoint: &Endpoint,
    _now: DateTime<Utc>,
) -> Result<Authorization, Refusal> {
    let credential = decode_grant_credential(secret)?;
    if !claude::valid_access_token(&credential.access_token) {
        return Err(Refusal::new(503, "code_credential_unavailable"));
    }
    let verified = claude::principal(&credential.facts);
    if verified.is_empty() || verified != principal {
        return Err(Refusal::new(503, "code_principal_mismatch"));
    }
    let mut headers = Headers::new();
    headers.set(
        "Authorization",
        format!("Bearer {}", credential.access_token),
    );
    headers.set("Anthropic-Beta", claude::OAUTH_BETA);
    Ok(Authorization {
        principal: verified,
        headers,
        ..Authorization::default()
    })
}

pub(crate) fn antigravity_credential(
    secret: &[u8],
    _profile_id: &str,
    principal: &str,
    _endpoint: &Endpoint,
    _now: DateTime<Utc>,
) -> Result<Authorization, Refusal> {
    let credential = decode_grant_credential(secret)?;
    if credential.access_token.is_empty() || credential.access_token.contains(['\r', '\n', '\0']) {
        return Err(Refusal::new(503, "code_credential_unavailable"));
    }
    let subject = credential
        .facts
        .get("subject")
        .map(String::as_str)
        .unwrap_or_default();
    let project_id = credential
        .facts
        .get("project_id")
        .map(String::as_str)
        .unwrap_or_default();
    let observed = antigravity::principal(subject, project_id);
    if observed.is_empty() || observed != principal || credential.facts.len() != 2 {
        return Err(Refusal::new(503, "code_principal_mismatch"));
    }
    let mut headers = Headers::new();
    headers.set(
        "Authorization",
        format!("Bearer {}", credential.access_token),
    );
    Ok(Authorization {
        principal: observed,
        project_id: project_id.to_owned(),
        headers,
        ..Authorization::default()
    })
}
