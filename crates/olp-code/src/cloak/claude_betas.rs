use std::collections::BTreeSet;

use serde_json::Value;

const BETA_CLAUDE_CODE: &str = "claude-code-20250219";
const BETA_OAUTH: &str = "oauth-2025-04-20";
const BETA_CONTEXT_1M: &str = "context-1m-2025-08-07";
const BETA_INTERLEAVED_THINKING: &str = "interleaved-thinking-2025-05-14";
const BETA_REDACT_THINKING: &str = "redact-thinking-2026-02-12";
const BETA_CONTEXT_MANAGEMENT: &str = "context-management-2025-06-27";
const BETA_PROMPT_CACHING_SCOPE: &str = "prompt-caching-scope-2026-01-05";
const BETA_MID_CONV_SYSTEM: &str = "mid-conversation-system-2026-04-07";
const BETA_PER_TURN_CONTROL: &str = "per-turn-control-2026-07-01";
const BETA_PER_TURN_TIMING: &str = "timing-2026-09-09";
const BETA_MID_CONV_TOOL_CHANGES: &str = "mid-conversation-tool-changes-2026-07-01";
const BETA_INLINE_TOOLS: &str = "inline-tools-2026-09-15";
const BETA_ADVISOR_TOOL: &str = "advisor-tool-2026-03-01";
const BETA_THINKING_TOKEN_COUNT: &str = "thinking-token-count-2026-05-13";
const BETA_ADVANCED_TOOL_USE: &str = "advanced-tool-use-2025-11-20";
const BETA_MID_CONV_SYSTEM_CLEAR_AT: &str = "mid-conversation-system-clear-at-2026-08-21";
const BETA_EFFORT: &str = "effort-2025-11-24";
const BETA_DANGEROUS_TOOL_USE: &str = "dangerous-tool-use-2026-09-03";
const BETA_SERVER_SIDE_FALLBACK: &str = "server-side-fallback-2026-06-01";
const BETA_FALLBACK_CREDIT: &str = "fallback-credit-2026-06-01";
const BETA_STRUCTURED_OUTPUTS: &str = "structured-outputs-2025-12-15";
const BETA_THINKING_BINDING: &str = "thinking-binding-controls-2026-08-01";
const BETA_THINKING_DISPLAY_UPDATE: &str = "thinking-display-updates-2026-08-18";
const BETA_THINKING_RESUMPTION: &str = "thinking-resumption-2026-07-17";
const BETA_FAST_MODE: &str = "fast-mode-2026-02-01";
const BETA_AFK_MODE: &str = "afk-mode-2026-01-31";
const BETA_EXTENDED_CACHE_TTL: &str = "extended-cache-ttl-2025-04-11";
const BETA_PROMPT_CACHING_EVICT: &str = "prompt-caching-evict-2026-05-12";
const BETA_CACHE_DIAGNOSIS: &str = "cache-diagnosis-2026-04-07";
const BETA_MESSAGE_THREADS: &str = "message-threads-2026-08-12";
const BETA_TOKEN_COUNTING: &str = "token-counting-2024-11-01";

const MANAGED_CLAUDE_BETAS: &[&str] = &[
    BETA_CLAUDE_CODE,
    BETA_OAUTH,
    BETA_CONTEXT_1M,
    BETA_INTERLEAVED_THINKING,
    BETA_REDACT_THINKING,
    BETA_CONTEXT_MANAGEMENT,
    BETA_PROMPT_CACHING_SCOPE,
    BETA_MID_CONV_SYSTEM,
    BETA_PER_TURN_CONTROL,
    BETA_PER_TURN_TIMING,
    BETA_MID_CONV_TOOL_CHANGES,
    BETA_INLINE_TOOLS,
    BETA_ADVISOR_TOOL,
    BETA_THINKING_TOKEN_COUNT,
    BETA_ADVANCED_TOOL_USE,
    BETA_MID_CONV_SYSTEM_CLEAR_AT,
    BETA_EFFORT,
    BETA_DANGEROUS_TOOL_USE,
    BETA_SERVER_SIDE_FALLBACK,
    BETA_FALLBACK_CREDIT,
    BETA_STRUCTURED_OUTPUTS,
    BETA_THINKING_BINDING,
    BETA_THINKING_DISPLAY_UPDATE,
    BETA_THINKING_RESUMPTION,
    BETA_FAST_MODE,
    BETA_AFK_MODE,
    BETA_EXTENDED_CACHE_TTL,
    BETA_PROMPT_CACHING_EVICT,
    BETA_CACHE_DIAGNOSIS,
    BETA_MESSAGE_THREADS,
    BETA_TOKEN_COUNTING,
];

#[allow(
    clippy::struct_excessive_bools,
    reason = "tracks independent Claude request body feature flags for beta header assembly"
)]
#[derive(Default)]
struct ClaudeBodyFeatures {
    model: String,
    has_thinking_display: bool,
    thinking_display_updates: bool,
    thinking_active: bool,
    has_thinking_binding: bool,
    has_advisor_tool: bool,
    has_advanced_tool_use: bool,
    has_safeguards: bool,
    has_fallbacks: bool,
    has_fallback_credit: bool,
    has_structured_output: bool,
    has_speed_fast: bool,
    has_1h_ttl: bool,
    has_evict_on_complete: bool,
    has_diagnostics: bool,
    has_thread: bool,
}

pub fn build_claude_betas(
    body: &[u8],
    requested_values: &[String],
    oauth: bool,
    is_subagent: bool,
    count_tokens: bool,
    suppressed: &[String],
) -> String {
    let (requested, passthrough) = parse_requested_betas(requested_values);
    let f = inspect_claude_body(body);
    let suppressed_set: BTreeSet<&str> = suppressed.iter().map(|s| s.trim()).collect();

    let mut betas: Vec<String> = Vec::with_capacity(20);
    let mut add = |beta: &str| {
        if beta.is_empty()
            || suppressed_set.contains(beta)
            || betas.iter().any(|existing| existing == beta)
        {
            return;
        }
        betas.push(beta.to_owned());
    };

    let haiku55 = is_haiku_55_model(&f.model);
    if !haiku55 {
        add(BETA_CLAUDE_CODE);
    }
    if oauth {
        add(BETA_OAUTH);
    }
    if count_tokens {
        add(BETA_TOKEN_COUNTING);
    }
    if requested.contains(BETA_CONTEXT_1M) || f.model.to_ascii_lowercase().contains("[1m]") {
        add(BETA_CONTEXT_1M);
    }
    add(BETA_INTERLEAVED_THINKING);
    if !f.has_thinking_display {
        add(BETA_REDACT_THINKING);
    }
    add(BETA_CONTEXT_MANAGEMENT);
    add(BETA_PROMPT_CACHING_SCOPE);
    if haiku55 {
        add(BETA_CLAUDE_CODE);
    }
    append_feature_betas(&mut add, &f, &requested, oauth, is_subagent, count_tokens);
    for unknown in &passthrough {
        add(unknown);
    }
    betas.join(",")
}

fn append_feature_betas(
    add: &mut impl FnMut(&str),
    f: &ClaudeBodyFeatures,
    req: &BTreeSet<String>,
    oauth: bool,
    is_subagent: bool,
    count_tokens: bool,
) {
    let has = |name: &str| req.contains(name);
    if has(BETA_MID_CONV_SYSTEM) {
        add(BETA_MID_CONV_SYSTEM);
    }
    if has(BETA_PER_TURN_CONTROL) {
        add(BETA_PER_TURN_CONTROL);
    }
    if has(BETA_PER_TURN_TIMING) {
        add(BETA_PER_TURN_TIMING);
    }
    if !is_sonnet_5_model(&f.model) {
        add(BETA_MID_CONV_TOOL_CHANGES);
    }
    if has(BETA_INLINE_TOOLS) {
        add(BETA_INLINE_TOOLS);
    }
    if has(BETA_ADVISOR_TOOL) || f.has_advisor_tool {
        add(BETA_ADVISOR_TOOL);
    }
    add(BETA_THINKING_TOKEN_COUNT);
    if has(BETA_ADVANCED_TOOL_USE) || f.has_advanced_tool_use {
        add(BETA_ADVANCED_TOOL_USE);
    }
    if has(BETA_MID_CONV_SYSTEM_CLEAR_AT) {
        add(BETA_MID_CONV_SYSTEM_CLEAR_AT);
    }
    if has(BETA_EFFORT) || f.thinking_active {
        add(BETA_EFFORT);
    }
    if has(BETA_DANGEROUS_TOOL_USE) || f.has_safeguards {
        add(BETA_DANGEROUS_TOOL_USE);
    }
    if has(BETA_SERVER_SIDE_FALLBACK) || f.has_fallbacks {
        add(BETA_SERVER_SIDE_FALLBACK);
    }
    if has(BETA_FALLBACK_CREDIT) || f.has_fallback_credit || (oauth && f.has_fallbacks) {
        add(BETA_FALLBACK_CREDIT);
    }
    if has(BETA_STRUCTURED_OUTPUTS) || f.has_structured_output {
        add(BETA_STRUCTURED_OUTPUTS);
    }
    if has(BETA_THINKING_BINDING) || f.has_thinking_binding {
        add(BETA_THINKING_BINDING);
    }
    if has(BETA_THINKING_DISPLAY_UPDATE) || f.thinking_display_updates {
        add(BETA_THINKING_DISPLAY_UPDATE);
    }
    if has(BETA_THINKING_RESUMPTION) {
        add(BETA_THINKING_RESUMPTION);
    }
    if has(BETA_FAST_MODE) || f.has_speed_fast {
        add(BETA_FAST_MODE);
    }
    if has(BETA_AFK_MODE) {
        add(BETA_AFK_MODE);
    }
    if !count_tokens && ((oauth && !is_subagent) || has(BETA_EXTENDED_CACHE_TTL) || f.has_1h_ttl) {
        add(BETA_EXTENDED_CACHE_TTL);
    }
    if has(BETA_PROMPT_CACHING_EVICT) || f.has_evict_on_complete {
        add(BETA_PROMPT_CACHING_EVICT);
    }
    if has(BETA_CACHE_DIAGNOSIS) || f.has_diagnostics {
        add(BETA_CACHE_DIAGNOSIS);
    }
    if has(BETA_MESSAGE_THREADS) || f.has_thread {
        add(BETA_MESSAGE_THREADS);
    }
}

fn parse_requested_betas(values: &[String]) -> (BTreeSet<String>, Vec<String>) {
    let mut req = BTreeSet::new();
    let mut passthrough = Vec::new();
    for raw in values {
        for part in raw.split(',') {
            let token = part.trim();
            if token.is_empty() {
                continue;
            }
            req.insert(token.to_owned());
            if !MANAGED_CLAUDE_BETAS.contains(&token) && !passthrough.iter().any(|p| p == token) {
                passthrough.push(token.to_owned());
            }
        }
    }
    (req, passthrough)
}

fn inspect_claude_body(body: &[u8]) -> ClaudeBodyFeatures {
    let mut f = ClaudeBodyFeatures::default();
    if body.is_empty() {
        return f;
    }
    let text = String::from_utf8_lossy(body);
    f.has_evict_on_complete = text.contains("\"evict_on_complete\"");
    f.has_1h_ttl = text.contains("\"ttl\":\"1h\"") || text.contains("\"ttl\": \"1h\"");
    let Ok(Value::Object(root)) = serde_json::from_slice::<Value>(body) else {
        return f;
    };
    if let Some(model) = root.get("model").and_then(Value::as_str) {
        model.clone_into(&mut f.model);
    }
    f.has_safeguards = root.contains_key("safeguards");
    f.has_fallbacks = root.contains_key("fallbacks");
    f.has_fallback_credit = root.contains_key("fallback_credit_token");
    f.has_diagnostics = root.contains_key("diagnostics");
    f.has_thread = root.contains_key("thread");
    f.has_structured_output = root.contains_key("output_format");
    f.has_speed_fast = root.get("speed").and_then(Value::as_str) == Some("fast");
    if let Some(Value::Object(thinking)) = root.get("thinking") {
        let typ = thinking.get("type").and_then(Value::as_str).unwrap_or("");
        let display = thinking
            .get("display")
            .and_then(Value::as_str)
            .unwrap_or("");
        f.thinking_active = !typ.is_empty() && typ != "disabled";
        f.has_thinking_display = !display.is_empty();
        f.thinking_display_updates = display == "updates";
        f.has_thinking_binding = thinking.contains_key("block_binding");
    }
    if let Some(Value::Array(tools)) = root.get("tools") {
        for tool in tools {
            if let Some(obj) = tool.as_object() {
                let typ = obj.get("type").and_then(Value::as_str).unwrap_or("");
                if typ.starts_with("advisor_") {
                    f.has_advisor_tool = true;
                }
                if obj.get("defer_loading").and_then(Value::as_bool) == Some(true)
                    || typ.starts_with("tool_search_")
                {
                    f.has_advanced_tool_use = true;
                }
            }
        }
    }
    f
}

fn is_haiku_55_model(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    m == "claude-haiku-5-5"
        || m.starts_with("claude-haiku-5-5-")
        || m.starts_with("claude-haiku-5-5[")
}

fn is_sonnet_5_model(model: &str) -> bool {
    let m = model.trim().to_ascii_lowercase();
    if m.starts_with("claude-sonnet-5-5") {
        return false;
    }
    m == "claude-sonnet-5" || m.starts_with("claude-sonnet-5-") || m.starts_with("claude-sonnet-5[")
}
