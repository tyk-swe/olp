use std::collections::BTreeMap;

use olp_domain::code::{Identity, Refusal};
use olp_domain::oif::{Kind, Value};
use sha2::{Digest as _, Sha256};
use uuid::Uuid;

use crate::contract::Request;
use crate::headers::Headers;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IdentityFamily {
    Session,
    Codex,
}

pub fn generic_identity(
    headers: &Headers,
    root: Option<&Value>,
    family: IdentityFamily,
) -> Result<Option<Identity>, Refusal> {
    let metadata = root.and_then(|r| r.lookup("client_metadata"));
    if family == IdentityFamily::Codex
        && let Some(ref m) = metadata
        && !matches!(m.kind(), Kind::Null | Kind::Object)
    {
        return Err(Refusal::new(400, "code_identity_invalid"));
    }
    let codex = codex_headers(headers)
        || (family == IdentityFamily::Codex
            && has_field(
                metadata.as_ref(),
                &["thread_id", "x-codex-parent-thread-id", "x-openai-subagent"],
            ));
    let claude = has_any_header(
        headers,
        &[
            "X-Claude-Code-Session-Id",
            "X-Claude-Code-Agent-Id",
            "X-Claude-Code-Parent-Agent-Id",
        ],
    );
    let opencode = has_any_header(
        headers,
        &["X-Opencode-Session-Id", "X-Opencode-Parent-Session-Id"],
    );
    let affinity = headers.values("X-Olp-Code-Affinity");
    if (codex && (claude || opencode || family != IdentityFamily::Codex))
        || (claude && opencode)
        || ((claude || opencode) && family != IdentityFamily::Session)
        || (!affinity.is_empty() && (codex || claude || opencode))
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    if codex || claude || opencode {
        return Ok(None);
    }
    if affinity.is_empty() {
        return Ok(Some(Identity {
            conversation: format!("olp:request/{}", Uuid::new_v4()),
            parent: String::new(),
        }));
    }
    if affinity.len() != 1
        || affinity[0].is_empty()
        || affinity[0].trim() != affinity[0]
        || affinity[0].len() > 256
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    let sum = Sha256::digest(affinity[0].as_bytes());
    Ok(Some(Identity {
        conversation: format!("olp:affinity/{}", hex::encode(sum)),
        parent: String::new(),
    }))
}

pub fn codex_headers(headers: &Headers) -> bool {
    has_any_header(
        headers,
        &[
            "Thread-Id",
            "Session-Id",
            "Session_id",
            "X-Codex-Parent-Thread-Id",
            "X-Openai-Subagent",
        ],
    )
}

pub fn has_any_header(headers: &Headers, names: &[&str]) -> bool {
    names.iter().any(|name| headers.has(name))
}

fn has_field(value: Option<&Value>, names: &[&str]) -> bool {
    let Some(val) = value else {
        return false;
    };
    names.iter().any(|name| val.lookup(name).is_some())
}

pub fn client_identity(headers: &Headers) -> Result<Identity, Refusal> {
    request_identity(headers, None)
}

pub fn request_identity(headers: &Headers, root: Option<&Value>) -> Result<Identity, Refusal> {
    if let Some(identity) = generic_identity(headers, root, IdentityFamily::Session)? {
        return Ok(identity);
    }
    let mut values = BTreeMap::new();
    for name in [
        "X-Opencode-Session-Id",
        "X-Opencode-Parent-Session-Id",
        "X-Claude-Code-Session-Id",
        "X-Claude-Code-Agent-Id",
        "X-Claude-Code-Parent-Agent-Id",
    ] {
        let v = headers.values(name);
        if v.len() == 1 && v[0].trim() == v[0] && !v[0].is_empty() {
            values.insert(name, v[0].clone());
        } else if !v.is_empty() {
            return Err(Refusal::new(400, "code_identity_ambiguous"));
        }
    }
    let get = |k: &str| values.get(k).map_or("", String::as_str);
    let session = get("X-Opencode-Session-Id");
    let parent = get("X-Opencode-Parent-Session-Id");
    let claude = get("X-Claude-Code-Session-Id");
    let agent = get("X-Claude-Code-Agent-Id");
    let parent_agent = get("X-Claude-Code-Parent-Agent-Id");
    let opencode = !session.is_empty() || !parent.is_empty();
    let claude_code = !claude.is_empty() || !agent.is_empty() || !parent_agent.is_empty();

    if (opencode && claude_code) || (!parent_agent.is_empty() && agent.is_empty()) {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    let mut identity = Identity {
        conversation: String::new(),
        parent: String::new(),
    };
    if opencode && !session.is_empty() {
        identity.conversation = encode_component(session);
        if !parent.is_empty() {
            identity.parent = encode_component(parent);
        }
    } else if !claude.is_empty() {
        identity.conversation = encode_component(claude);
        if !agent.is_empty() {
            identity.parent.clone_from(&identity.conversation);
            if !parent_agent.is_empty() {
                identity.parent.push('/');
                identity.parent.push_str(&encode_component(parent_agent));
            }
            identity.conversation.push('/');
            identity.conversation.push_str(&encode_component(agent));
        }
    }
    identity.validate()?;
    Ok(identity)
}

fn encode_component(id: &str) -> String {
    let mut out = String::new();
    for (i, &c) in id.as_bytes().iter().enumerate() {
        if c.is_ascii_alphanumeric() || (i > 0 && matches!(c, b'.' | b'-')) {
            out.push(c as char);
        } else if i == 0 {
            break;
        } else {
            out.push(':');
            out.push_str(&hex::encode([c]));
        }
    }
    if out.is_empty() || out.len() > 100 {
        let sum = Sha256::digest(id.as_bytes());
        return format!("h-{}", hex::encode(&sum[..16]));
    }
    out
}

pub fn validate_generic_request(
    root: &Value,
    headers: &Headers,
    request: &Request,
) -> Result<(), Refusal> {
    if !request.operation.identity.is_generic() {
        return Ok(());
    }
    if headers.has("X-Codex-Turn-State")
        || (!request.previous_response.is_empty()
            && !request
                .operation
                .identity
                .conversation
                .starts_with("olp:affinity/"))
    {
        return Err(Refusal::new(409, "code_parent_unresolved"));
    }
    if state_field(root, &["conversation", "container", "context_management"])
        || (request.operation.name != "responses" && state_field(root, &["previous_response_id"]))
    {
        return Err(Refusal::new(409, "code_parent_unresolved"));
    }
    match request.operation.name.as_str() {
        "responses" => {
            if state_field(root, &["prompt"])
                || root.lookup("input").as_ref().is_some_and(state_content)
                || root
                    .lookup("instructions")
                    .as_ref()
                    .is_some_and(state_content)
            {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            }
        }
        "messages" => {
            if root.lookup("messages").as_ref().is_some_and(state_content)
                || root.lookup("system").as_ref().is_some_and(state_content)
            {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            }
        }
        "chat" => {
            if root.lookup("messages").as_ref().is_some_and(state_content) {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            }
        }
        _ => return Err(Refusal::new(409, "code_parent_unresolved")),
    }
    if let Some(tools) = root.lookup("tools") {
        for tool in tools.elements() {
            let kind = tool
                .lookup("type")
                .and_then(|v| v.text())
                .unwrap_or_default();
            let has_name_str = tool
                .lookup("name")
                .is_some_and(|v| v.kind() == Kind::String);
            if kind != "function" && (!kind.is_empty() || !has_name_str) {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            }
        }
    }
    Ok(())
}

fn state_content(value: &Value) -> bool {
    match value.kind() {
        Kind::Array => value.elements().iter().any(state_content),
        Kind::Object => {
            let kind = value
                .lookup("type")
                .and_then(|v| v.text())
                .unwrap_or_default();
            match kind.as_str() {
                "" | "message" | "tool_result" => {
                    value.lookup("content").as_ref().is_some_and(state_content)
                }
                "text" | "input_text" | "output_text" | "tool_use" | "function_call" => false,
                "function_call_output" => {
                    value.lookup("output").as_ref().is_some_and(state_content)
                }
                "input_image" | "input_file" => state_field(value, &["file_id"]),
                "image" | "document" => {
                    let Some(source) = value.lookup("source") else {
                        return true;
                    };
                    let t = source
                        .lookup("type")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    (t != "base64" && t != "url") || state_field(&source, &["file_id"])
                }
                _ => true,
            }
        }
        _ => false,
    }
}

fn state_field(value: &Value, names: &[&str]) -> bool {
    names
        .iter()
        .any(|name| value.lookup(name).is_some_and(|v| v.kind() != Kind::Null))
}

pub fn codex_connection_identity(headers: &Headers) -> Result<Identity, Refusal> {
    codex_identity_from(headers, None)
}

pub(crate) fn codex_identity_from(
    headers: &Headers,
    root: Option<&Value>,
) -> Result<Identity, Refusal> {
    if let Some(identity) = generic_identity(headers, root, IdentityFamily::Codex)? {
        return Ok(identity);
    }
    let metadata = root.and_then(|r| r.lookup("client_metadata"));
    if let Some(ref m) = metadata
        && !matches!(m.kind(), Kind::Null | Kind::Object)
    {
        return Err(Refusal::new(400, "code_identity_invalid"));
    }
    let mut result = Identity {
        conversation: String::new(),
        parent: String::new(),
    };
    if !read_header_into(headers, "thread-id", &mut result.conversation)
        || !read_field_into(metadata.as_ref(), "thread_id", &mut result.conversation)
        || !read_header_into(headers, "x-codex-parent-thread-id", &mut result.parent)
        || !read_field_into(
            metadata.as_ref(),
            "x-codex-parent-thread-id",
            &mut result.parent,
        )
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    if result.conversation.is_empty()
        && (!read_header_into(headers, "session-id", &mut result.conversation)
            || !read_header_into(headers, "session_id", &mut result.conversation))
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    let mut subagent = String::new();
    if !read_header_into(headers, "x-openai-subagent", &mut subagent)
        || !read_field_into(metadata.as_ref(), "x-openai-subagent", &mut subagent)
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    if !subagent.is_empty() && result.parent.is_empty() {
        return Err(Refusal::new(409, "code_parent_unresolved"));
    }
    if result.is_generic()
        || (Identity {
            conversation: result.parent.clone(),
            parent: String::new(),
        })
        .is_generic()
    {
        return Err(Refusal::new(400, "code_identity_ambiguous"));
    }
    result.validate()?;
    Ok(result)
}

fn merge_value(target: &mut String, value: &str) -> bool {
    if value.is_empty() {
        return true;
    }
    if !target.is_empty() && target != value {
        return false;
    }
    value.clone_into(target);
    true
}

fn read_header_into(headers: &Headers, name: &str, target: &mut String) -> bool {
    let values = headers.values(name);
    values.is_empty()
        || (values.len() == 1 && !values[0].is_empty() && merge_value(target, &values[0]))
}

fn read_field_into(metadata: Option<&Value>, name: &str, target: &mut String) -> bool {
    let Some(val) = metadata.and_then(|m| m.lookup(name)) else {
        return true;
    };
    let Some(text) = val.text() else {
        return false;
    };
    !text.is_empty() && merge_value(target, &text)
}
