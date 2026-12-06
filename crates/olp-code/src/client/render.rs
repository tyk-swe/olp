use std::collections::BTreeMap;
use std::fmt::Write as _;

use olp_domain::code::{Adapter, ResearchTools, Route};
use olp_domain::problem::Problem;
use serde::Serialize;

use crate::adapter::{self, CLIENT_CLAUDE_CODE, CLIENT_CODEX, CLIENT_OPENCODE};
use crate::contract::{ClientConfiguration, ConfigurationFile};

const CLAUDE_CREDENTIAL_VARS: &str = "ANTHROPIC_API_KEY ANTHROPIC_SMALL_FAST_MODEL CLAUDE_CODE_USE_BEDROCK CLAUDE_CODE_USE_VERTEX CLAUDE_CODE_USE_FOUNDRY";

pub fn codex_configuration(base_url: &str, model: &str, websockets: bool) -> String {
    let q_model = toml_quote(model);
    let q_url = toml_quote(base_url);
    format!(
        "model_provider = \"olp\"\nmodel = {q_model}\n\n[model_providers.olp]\nname = \"OpenAI\"\nbase_url = {q_url}\nenv_key = \"OLP_API_KEY\"\nwire_api = \"responses\"\nrequires_openai_auth = false\nsupports_websockets = {websockets}\nhttp_headers = {{ \"X-OLP-Code-Model\" = {q_model} }}\n"
    )
}

pub fn claude_shell_configuration(base_url: &str, model: &str, plan: &str, small: &str) -> String {
    let settings: Vec<String> = claude_settings(base_url, model, plan, small)
        .into_iter()
        .map(|(k, v)| format!("export {k}={}", shell_quote(&v)))
        .collect();
    format!(
        ": \"${{OLP_API_KEY:?Set OLP_API_KEY to your OLP inference key}}\"\nunset {CLAUDE_CREDENTIAL_VARS}\nexport ANTHROPIC_AUTH_TOKEN=\"${{OLP_API_KEY:?Set OLP_API_KEY to your OLP inference key}}\"\n{}\n",
        settings.join("\n")
    )
}

pub fn claude_powershell_configuration(
    base_url: &str,
    model: &str,
    plan: &str,
    small: &str,
) -> String {
    let settings: Vec<String> = claude_settings(base_url, model, plan, small)
        .into_iter()
        .map(|(k, v)| format!("$env:{k} = {}", powershell_quote(&v)))
        .collect();
    let remove_vars = CLAUDE_CREDENTIAL_VARS.replace(' ', ", Env:");
    format!(
        "if ([string]::IsNullOrWhiteSpace($env:OLP_API_KEY)) {{\n    Write-Error 'Set OLP_API_KEY to your OLP inference key'\n    return\n}}\nRemove-Item Env:{remove_vars} -ErrorAction SilentlyContinue\n$env:ANTHROPIC_AUTH_TOKEN = $env:OLP_API_KEY\n{}\n",
        settings.join("\n")
    )
}

fn claude_settings(
    base_url: &str,
    model: &str,
    plan: &str,
    small: &str,
) -> Vec<(&'static str, String)> {
    let main_model = if plan == model {
        model.to_owned()
    } else {
        "opusplan".to_owned()
    };
    vec![
        ("ANTHROPIC_BASE_URL", base_url.to_owned()),
        ("ANTHROPIC_MODEL", main_model),
        ("ANTHROPIC_DEFAULT_OPUS_MODEL", plan.to_owned()),
        ("ANTHROPIC_DEFAULT_SONNET_MODEL", model.to_owned()),
        ("ANTHROPIC_DEFAULT_HAIKU_MODEL", small.to_owned()),
        ("CLAUDE_CODE_SUBAGENT_MODEL", model.to_owned()),
        ("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1".to_owned()),
    ]
}

fn shell_quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', r"'\''"))
}

fn powershell_quote(s: &str) -> String {
    format!("'{}'", s.replace('\'', "''"))
}

fn toml_quote(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| "\"\"".to_owned())
}

pub fn platform_instructions(client: &str, platform: &str) -> (Option<&'static str>, String) {
    const POSIX_KEY: &str = "Export OLP_API_KEY in the shell that starts the client. ";
    const WINDOWS_KEY: &str =
        "Set $env:OLP_API_KEY in the PowerShell session that starts the client. ";
    match client {
        CLIENT_CODEX => {
            const MERGE: &str = ", update model and model_provider at the top level and replace only the model_providers.olp table. Merge the generated mcp_servers tables by name, preserving all other settings and servers. Do not append duplicate TOML keys or tables. Run codex. Regenerate this setup when changing models so the WebSocket model header stays in sync.";
            if platform == "windows" {
                (
                    Some(r"$env:CODEX_HOME\config.toml"),
                    format!(
                        "{WINDOWS_KEY}In $env:CODEX_HOME\\config.toml, or $HOME\\.codex\\config.toml when CODEX_HOME is unset{MERGE}"
                    ),
                )
            } else {
                (
                    Some("$CODEX_HOME/config.toml"),
                    format!(
                        "{POSIX_KEY}In $CODEX_HOME/config.toml, or $HOME/.codex/config.toml when CODEX_HOME is unset{MERGE}"
                    ),
                )
            }
        }
        CLIENT_CLAUDE_CODE => {
            const MERGE: &str = "This setup does not write your settings.json files. Merge companion mcpServers entries by name into .mcp.json in the project root, preserving other servers. Keep the ${OLP_API_KEY} reference unchanged and approve the project servers in Claude Code. Regenerate this setup to change the main, planning or background models.";
            if platform == "windows" {
                (
                    Some("olp-claude.ps1"),
                    format!(
                        "{WINDOWS_KEY}Save the PowerShell setup as olp-claude.ps1. Run . .\\olp-claude.ps1, then run claude in the same PowerShell session. {MERGE}"
                    ),
                )
            } else {
                (
                    Some("olp-claude.sh"),
                    format!(
                        "{POSIX_KEY}Save the shell setup as olp-claude.sh. Run . ./olp-claude.sh in bash or zsh, then run claude in the same shell. {MERGE}"
                    ),
                )
            }
        }
        CLIENT_OPENCODE => {
            const MERGE: &str = "In opencode.json at the project root, update the generated model, small_model, enabled_providers and agent.plan.model fields, including when planning uses the main model. Merge provider entries by name, preserving other plan-agent settings, agents, tools and settings. Merge mcp entries by name and keep {env:OLP_API_KEY} references unchanged. If the project uses opencode.jsonc, merge there instead of creating a competing file. Run opencode from that project. Regenerate this setup to change models.";
            if platform == "windows" {
                (Some("opencode.json"), format!("{WINDOWS_KEY}{MERGE}"))
            } else {
                (Some("opencode.json"), format!("{POSIX_KEY}{MERGE}"))
            }
        }
        _ => (None, String::new()),
    }
}

pub fn route_instructions(route: &Route, client: &str, adapters: &[Adapter]) -> String {
    let mut out = String::new();
    if route.chat_to_antigravity && adapters.contains(&Adapter::Antigravity) {
        out.push_str(" This published route enables the controlled Antigravity Gemini target for Chat text and function tools over HTTP/SSE. Signed thought state, reasoning controls, media and server tools are refused. Client identity and prompt compatibility remain disabled. Current-model tool acceptance and live subscription qualification remain pending.");
    }
    if client == CLIENT_OPENCODE && route.chat_to_codex && adapters.contains(&Adapter::Codex) {
        out.push_str(" This published route explicitly translates Chat text and function tool workflows through Codex Responses. Reasoning effort values none, minimal, low, medium, high, xhigh and max map to Responses. Signed reasoning, media, server-owned state and unsupported required semantics are refused. Identity compatibility requires its independent opt-in. Current OpenCode client and live subscription acceptance remain unqualified.");
    } else if client == CLIENT_CLAUDE_CODE
        && route.messages_to_codex
        && adapters.contains(&Adapter::Codex)
    {
        out.push_str(" This published route enables Messages text and tool use through Codex accounts. Explicit low, medium, high, xhigh and max reasoning effort is supported. Numeric reasoning budgets have no exact Responses representation. Signed thinking, beta features and other unsupported required semantics are refused. Prompt text is preserved, and identity and prompt compatibility remain disabled.");
    }
    if route.model_rewriting {
        out.push_str(" Outside configured model pools, published aliases rewrite only model identifiers to their exact native targets. Existing conversations retain their pinned targets while authorized.");
    }
    if !route.model_pools.is_empty() {
        out.push_str(" Published model pools permit ordered alternate native models only after proven nonexecution and portable state. Exact selection remains the default outside these pools. Model and account availability, current authorization and budgets still apply. Existing conversations retain the recovered exact target while published and authorized.");
    }
    out
}

pub fn qualification_gaps(adapters: &[Adapter], client: &str) -> Vec<String> {
    let mut gaps = Vec::new();
    for &a in adapters {
        if let Some(vendor) = adapter::lookup(a) {
            for &note in vendor.enrollment_notes() {
                if !gaps.iter().any(|existing| existing == note) {
                    gaps.push(note.to_owned());
                }
            }
        }
    }
    for &a in adapters {
        if let Some(vendor) = adapter::lookup(a) {
            for &note in vendor.notes() {
                gaps.push(note.to_owned());
            }
        }
    }
    if adapters.len() > 1 {
        gaps.push("Each request carries the conversation so far, so every subscription a conversation mixes receives the turns the others produced.".to_owned());
        gaps.push("No live vendor is qualified to accept another vendor's reasoning and tool calls in that history; mixed conversations are qualified against scripted vendors only.".to_owned());
    }
    match client {
        CLIENT_CLAUDE_CODE => {
            gaps.push("Token counting and the connectivity probe are not served; Claude Code falls back to local estimates.".to_owned());
            gaps.push("Server tools such as web search and web fetch, and claude.ai login features, are outside code mode.".to_owned());
            gaps.push("Each generation is limited to ten minutes; raising API_TIMEOUT_MS cannot extend it.".to_owned());
        }
        CLIENT_OPENCODE => {
            gaps.push("Native Chat Completions usage settles only from the final usage chunk; a stream without it leaves consumption uncertain.".to_owned());
        }
        _ => {}
    }
    for &a in adapters {
        if let Some(vendor) = adapter::lookup(a) {
            for &note in vendor.client_notes(client) {
                gaps.push(note.to_owned());
            }
        }
    }
    gaps
}

#[derive(Serialize)]
struct ResearchServer {
    #[serde(rename = "type")]
    kind: &'static str,
    url: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    oauth: Option<bool>,
    headers: BTreeMap<&'static str, &'static str>,
}

pub fn add_research_configuration(
    out: &mut ClientConfiguration,
    tools: &ResearchTools,
) -> Result<(), Problem> {
    tools
        .validate()
        .map_err(|msg| Problem::invalid("tools", msg))?;
    let mut servers = BTreeMap::new();
    for service in &tools.services {
        let name = format!("olp_{}_{service}", out.route_slug);
        let endpoint = format!("{}/mcp/{service}", out.base_url);
        match out.client.as_str() {
            CLIENT_CODEX => {
                let _ = write!(
                    out.configuration,
                    "\n[mcp_servers.{}]\nurl = {}\nbearer_token_env_var = \"OLP_API_KEY\"\n",
                    toml_quote(&name),
                    toml_quote(&endpoint)
                );
            }
            CLIENT_CLAUDE_CODE => {
                servers.insert(
                    name,
                    ResearchServer {
                        kind: "http",
                        url: endpoint,
                        oauth: None,
                        headers: BTreeMap::from([("Authorization", "Bearer ${OLP_API_KEY}")]),
                    },
                );
            }
            CLIENT_OPENCODE => {
                servers.insert(
                    name,
                    ResearchServer {
                        kind: "remote",
                        url: endpoint,
                        oauth: Some(false),
                        headers: BTreeMap::from([("Authorization", "Bearer {env:OLP_API_KEY}")]),
                    },
                );
            }
            _ => {}
        }
    }
    match out.client.as_str() {
        CLIENT_CLAUDE_CODE => {
            #[derive(Serialize)]
            struct McpFile {
                #[serde(rename = "mcpServers")]
                mcp_servers: BTreeMap<String, ResearchServer>,
            }
            let mut text = serde_json::to_string_pretty(&McpFile {
                mcp_servers: servers,
            })
            .map_err(|_| Problem::fail(500, "internal_error", "Failed to render MCP setup."))?;
            text.push('\n');
            out.additional_files = vec![ConfigurationFile {
                file: ".mcp.json".to_owned(),
                format: "json".to_owned(),
                configuration: text,
            }];
        }
        CLIENT_OPENCODE => {
            let mut doc: serde_json::Map<String, serde_json::Value> =
                serde_json::from_str(&out.configuration).map_err(|_| {
                    Problem::fail(500, "internal_error", "Failed to parse OpenCode setup.")
                })?;
            let encoded = serde_json::to_value(&servers).map_err(|_| {
                Problem::fail(
                    500,
                    "internal_error",
                    "Failed to render OpenCode MCP setup.",
                )
            })?;
            doc.insert("mcp".to_owned(), encoded);
            let mut text = serde_json::to_string_pretty(&doc).map_err(|_| {
                Problem::fail(500, "internal_error", "Failed to render OpenCode setup.")
            })?;
            text.push('\n');
            out.configuration = text;
        }
        _ => {}
    }
    Ok(())
}
