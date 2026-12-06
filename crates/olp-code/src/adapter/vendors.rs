use std::collections::BTreeMap;

use olp_domain::code::{Adapter, Protocol, Route};

use crate::adapter::classify::{classify_claude, classify_codex, codex_initial_rejection};
use crate::adapter::classify_antigravity::classify_antigravity;
use crate::adapter::classify_plans::classify_glm;
use crate::adapter::classify_plans_more::classify_opencode_go;
use crate::adapter::vendors_plans::{
    antigravity_credential, claude_credential, codex_credential, key_credential, kimi_code_vendor,
    minimax_plan_vendor, qwen_token_plan_vendor,
};
use crate::adapter::{
    AllowanceSignal, AllowanceSignalInfo, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE,
    ClientSpec, Endpoint, IdentityPolicy, ObservationPolicy, Target, Translation, Transport,
    Vendor,
};
use crate::auth::{antigravity, claude, codex};
use crate::plans;

const OPENCODE_INFERENCE_GO_OPENAI: &str = "https://opencode.ai/inference/go/openai/v1";
const OPENCODE_INFERENCE_GO_ANTHROPIC: &str = "https://opencode.ai/inference/go/anthropic";

pub(crate) const KEY_ENROLLMENT_NOTES: &[&str] = &[
    "Enrollment stores the pasted coding-plan key and identifies it by fingerprint; it qualifies no inference, entitlement or allowance.",
    "Hard token budgets require a separately proven operation/model bound; this adapter supplies none.",
];

pub fn all_vendors() -> Vec<Vendor> {
    vec![
        codex_vendor(),
        claude_vendor(),
        antigravity_vendor(),
        opencode_go_vendor(),
        zai_coding_vendor(),
        minimax_plan_vendor(),
        kimi_code_vendor(),
        qwen_token_plan_vendor(),
    ]
}

fn codex_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::Codex,
        name: "Codex",
        key_grant: false,
        profiles: &[codex::PROFILE_ID],
        manifest_fn: codex::manifest,
        compatibility_originator_fn: Some(|route: &Route| {
            if route.codex_cli_identity {
                "codex_cli_rs"
            } else {
                ""
            }
        }),
        allowance_signals: BTreeMap::from([(
            codex::PROFILE_ID,
            AllowanceSignalInfo {
                signal: AllowanceSignal::Proven,
                reason: "",
                active_qualified: false,
            },
        )]),
        endpoints: vec![
            Endpoint {
                target: Target::None,
                client_path: "responses",
                upstream_path: "responses",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Responses,
                operation: "responses",
                identity: IdentityPolicy::Codex,
                credential_header: "Authorization",
                observation: ObservationPolicy::CodexAllowance,
                transports: Transport::HTTP_AND_WS,
            },
            Endpoint {
                target: Target::None,
                client_path: "responses/compact",
                upstream_path: "responses/compact",
                stream_upstream_path: "",
                alternate_base_url: "",
                alternate_upstream_path: "",
                protocol: Protocol::Responses,
                operation: "responses/compact",
                identity: IdentityPolicy::Codex,
                credential_header: "Authorization",
                observation: ObservationPolicy::CodexAllowance,
                transports: Transport::HTTP,
            },
        ],
        translations: vec![
            Translation {
                client_path: "v1/messages",
                upstream_endpoint: "responses",
                protocol: Protocol::Messages,
                client: ClientSpec {
                    id: CLIENT_CLAUDE_CODE,
                    provider: "",
                    url_suffix: "",
                    protocol: None,
                },
                enabled: |route| route.messages_to_codex,
            },
            Translation {
                client_path: "v1/chat/completions",
                upstream_endpoint: "responses",
                protocol: Protocol::Chat,
                client: ClientSpec {
                    id: CLIENT_OPENCODE,
                    provider: "olp-codex",
                    url_suffix: "/v1",
                    protocol: Some(Protocol::Chat),
                },
                enabled: |route| route.chat_to_codex,
            },
        ],
        model_protocol: None,
        credential_fn: codex_credential,
        classify_fn: Some(classify_codex),
        initial_rejection_fn: Some(codex_initial_rejection),
        extra_headers: &["Chatgpt-Account-Id"],
        clients: vec![ClientSpec {
            id: CLIENT_CODEX,
            provider: "",
            url_suffix: "",
            protocol: None,
        }],
        enrollment_notes: &[
            "Enrollment validates authorization only; live subscription inference and client workflow qualification must be established separately.",
            "Hard token budgets require a separately proven operation/model bound; this authentication adapter supplies none.",
            "ChatGPT cloud tasks, standalone web search, account management and FedRAMP accounts are outside this local code-mode configuration.",
        ],
        notes: &[],
        client_notes: BTreeMap::new(),
    }
}

fn claude_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::Claude,
        name: "Claude",
        key_grant: false,
        profiles: &[claude::PROFILE_ID],
        manifest_fn: claude::manifest,
        credential_fn: claude_credential,
        extra_headers: &["Anthropic-Beta"],
        endpoints: vec![Endpoint {
            target: Target::None,
            client_path: "v1/messages",
            upstream_path: "v1/messages",
            stream_upstream_path: "",
            alternate_base_url: "",
            alternate_upstream_path: "",
            protocol: Protocol::Messages,
            operation: "messages",
            identity: IdentityPolicy::Client,
            credential_header: "Authorization",
            observation: ObservationPolicy::Usage,
            transports: Transport::HTTP,
        }],
        translations: Vec::new(),
        model_protocol: None,
        clients: vec![ClientSpec {
            id: CLIENT_CLAUDE_CODE,
            provider: "",
            url_suffix: "",
            protocol: None,
        }],
        classify_fn: Some(classify_claude),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: &[
            "Enrollment verifies the account and organization through the OAuth profile endpoint. It does not qualify inference, entitlement or allowance.",
            "Claude subscription forwarding and native tool workflows are fixture-tested only. Live subscription inference is not qualified.",
            "Hard token budgets require a separately proven operation/model bound; this authentication adapter supplies none.",
        ],
        notes: &[],
        client_notes: BTreeMap::new(),
    }
}

fn antigravity_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::Antigravity,
        name: "Antigravity",
        key_grant: false,
        profiles: &[antigravity::PROFILE_ID],
        manifest_fn: antigravity::manifest,
        credential_fn: antigravity_credential,
        model_protocol: Some(|model| model.starts_with("gemini-").then_some(Protocol::Chat)),
        endpoints: vec![Endpoint {
            target: Target::Antigravity,
            client_path: "v1/chat/completions",
            upstream_path: "v1internal:generateContent",
            stream_upstream_path: "v1internal:streamGenerateContent",
            alternate_base_url: "",
            alternate_upstream_path: "",
            protocol: Protocol::Chat,
            operation: "chat/completions",
            identity: IdentityPolicy::Client,
            credential_header: "Authorization",
            observation: ObservationPolicy::Usage,
            transports: Transport::HTTP,
        }],
        translations: Vec::new(),
        extra_headers: &[],
        clients: vec![ClientSpec {
            id: CLIENT_OPENCODE,
            provider: "olp-antigravity",
            url_suffix: "/v1",
            protocol: Some(Protocol::Chat),
        }],
        classify_fn: Some(classify_antigravity),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: &[
            "Supply an authorized Google desktop OAuth client ID as the provider option. Complete masked enrollment with callback_url and client_secret JSON. Client secrets and refresh tokens remain encrypted.",
            "Enrollment verifies the Google subject and an existing cloudcode project. It does not onboard accounts or establish live inference, entitlement, allowance or hard token bounds.",
        ],
        notes: &[
            "Explicit chat_to_antigravity policy enables controlled Gemini text and function tools over HTTP or SSE. Signed reasoning, media and server tools are unsupported. Client identity and prompt compatibility remain disabled. Live subscription and OpenCode workflow qualification remain pending.",
        ],
        client_notes: BTreeMap::new(),
    }
}

fn opencode_go_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::OpenCodeGo,
        name: "OpenCode Go",
        key_grant: true,
        profiles: &[plans::OPENCODE_GO_PROFILE],
        manifest_fn: plans::opencode_go_manifest,
        credential_fn: key_credential,
        model_protocol: Some(|model| Some(opencode_go_model_protocol(model))),
        endpoints: vec![
            Endpoint {
                target: Target::None,
                client_path: "v1/chat/completions",
                upstream_path: "chat/completions",
                stream_upstream_path: "",
                alternate_base_url: OPENCODE_INFERENCE_GO_OPENAI,
                alternate_upstream_path: "chat/completions",
                protocol: Protocol::Chat,
                operation: "chat/completions",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
            Endpoint {
                target: Target::None,
                client_path: "v1/messages",
                upstream_path: "messages",
                stream_upstream_path: "",
                alternate_base_url: OPENCODE_INFERENCE_GO_ANTHROPIC,
                alternate_upstream_path: "v1/messages",
                protocol: Protocol::Messages,
                operation: "messages",
                identity: IdentityPolicy::Client,
                credential_header: "X-Api-Key",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
            Endpoint {
                target: Target::None,
                client_path: "v1/responses",
                upstream_path: "responses",
                stream_upstream_path: "",
                alternate_base_url: OPENCODE_INFERENCE_GO_OPENAI,
                alternate_upstream_path: "responses",
                protocol: Protocol::Responses,
                operation: "responses",
                identity: IdentityPolicy::Client,
                credential_header: "Authorization",
                observation: ObservationPolicy::Usage,
                transports: Transport::HTTP,
            },
        ],
        translations: Vec::new(),
        extra_headers: &[],
        clients: vec![
            ClientSpec {
                id: CLIENT_OPENCODE,
                provider: "opencode-go",
                url_suffix: "/v1",
                protocol: None,
            },
            ClientSpec {
                id: CLIENT_CLAUDE_CODE,
                provider: "",
                url_suffix: "",
                protocol: None,
            },
        ],
        classify_fn: Some(classify_opencode_go),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: KEY_ENROLLMENT_NOTES,
        notes: &[
            "OpenCode Go's terms govern its use; OLP forwards this client's requests unmodified but cannot guarantee that OpenCode accepts pooled use.",
        ],
        client_notes: BTreeMap::from([(
            CLIENT_CLAUDE_CODE,
            &[
                "OpenCode Go serves Anthropic Messages only for some models, such as MiniMax and Qwen, so Claude Code is offered only those.",
            ][..],
        )]),
    }
}

fn opencode_go_model_protocol(model: &str) -> Protocol {
    let lower = model.to_ascii_lowercase();
    if lower.starts_with("minimax") || lower.starts_with("qwen") {
        Protocol::Messages
    } else if lower.starts_with("gpt") || lower.starts_with("grok") {
        Protocol::Responses
    } else {
        Protocol::Chat
    }
}

fn zai_coding_vendor() -> Vendor {
    Vendor {
        adapter: Adapter::ZaiCoding,
        name: "GLM Coding Plan",
        key_grant: true,
        profiles: &[plans::ZAI_PROFILE, plans::BIGMODEL_PROFILE],
        manifest_fn: plans::zai_manifest,
        credential_fn: key_credential,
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
                upstream_path: "coding/paas/v4/chat/completions",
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
                provider: "zai-coding-plan",
                url_suffix: "/v1",
                protocol: None,
            },
        ],
        classify_fn: Some(classify_glm),
        initial_rejection_fn: None,
        compatibility_originator_fn: None,
        allowance_signals: BTreeMap::new(),
        enrollment_notes: KEY_ENROLLMENT_NOTES,
        notes: &[
            "Z.ai restricts the GLM Coding Plan to its officially supported coding tools; OLP forwards this client's requests unmodified but cannot guarantee that Z.ai accepts pooled use.",
            "Ordering runs on weights plus cooldown; this adapter has no qualified allowance signal.",
        ],
        client_notes: BTreeMap::from([(
            CLIENT_OPENCODE,
            &[
                "Research services require an explicit route research binding to a Z.ai global account. Vision is not supported.",
            ][..],
        )]),
    }
}
