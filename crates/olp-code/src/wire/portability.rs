use olp_domain::code::{Protocol, Refusal};
use olp_domain::oif::{self, Document, Kind, Limits, Member, Value};

use crate::cloak::RawSseFrame;
use crate::contract::Request;
use crate::headers::Headers;
use crate::wire::{MAX_BODY, is_response_lifecycle_event};

pub fn portable_initial_request(body: &[u8], headers: &Headers, request: &Request) -> bool {
    if !matches!(
        request.operation.name.as_str(),
        "responses" | "messages" | "chat"
    ) || !request.operation.identity.parent.is_empty()
        || !request.previous_response.is_empty()
        || headers.has("X-Codex-Turn-State")
    {
        return false;
    }
    let Ok(doc) = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    ) else {
        return false;
    };
    let root = doc.root();
    if request.operation.name == "chat" {
        return portable_initial_chat(&root);
    }
    if request.operation.name == "messages" {
        if !portable_fields(
            &root,
            &[
                "model",
                "messages",
                "system",
                "max_tokens",
                "stream",
                "temperature",
                "top_p",
                "top_k",
                "stop_sequences",
                "metadata",
                "tools",
                "tool_choice",
            ],
        ) {
            return false;
        }
        return root.members().iter().all(portable_messages_field);
    }
    if !portable_fields(
        &root,
        &[
            "model",
            "input",
            "instructions",
            "stream",
            "store",
            "background",
            "max_output_tokens",
            "temperature",
            "top_p",
            "parallel_tool_calls",
            "service_tier",
            "truncation",
            "max_tool_calls",
            "safety_identifier",
            "user",
            "prompt_cache_key",
            "prompt_cache_retention",
            "metadata",
            "reasoning",
            "text",
            "include",
            "stream_options",
            "tools",
            "tool_choice",
            "conversation",
            "previous_response_id",
            "compaction_trigger",
        ],
    ) {
        return false;
    }
    root.members().iter().all(portable_initial_field)
}

fn portable_messages_field(member: &Member) -> bool {
    if member.value.kind() == Kind::Null {
        return portable_initial_field(member);
    }
    match member.name.as_str() {
        "tools" => {
            member.value.kind() == Kind::Array
                && member.value.elements().iter().all(|tool| {
                    let name = tool
                        .lookup("name")
                        .and_then(|v| v.text())
                        .unwrap_or_default();
                    let schema_ok = tool
                        .lookup("input_schema")
                        .is_some_and(|v| v.kind() == Kind::Object);
                    !name.is_empty()
                        && schema_ok
                        && portable_fields(
                            tool,
                            &[
                                "name",
                                "description",
                                "input_schema",
                                "eager_input_streaming",
                            ],
                        )
                        && tool
                            .members()
                            .iter()
                            .all(|field| match field.name.as_str() {
                                "input_schema" => field.value.kind() == Kind::Object,
                                "eager_input_streaming" => field.value.kind() == Kind::Boolean,
                                _ => field.value.kind() == Kind::String,
                            })
                })
        }
        "tool_choice" => {
            let kind = member
                .value
                .lookup("type")
                .and_then(|v| v.text())
                .unwrap_or_default();
            let name_node = member.value.lookup("name");
            let name = name_node.as_ref().and_then(Value::text).unwrap_or_default();
            matches!(kind.as_str(), "auto" | "any" | "none" | "tool")
                && (kind != "tool" || !name.is_empty())
                && (name_node.is_none() || kind == "tool")
                && portable_fields(
                    &member.value,
                    &["type", "name", "disable_parallel_tool_use"],
                )
                && member.value.members().iter().all(|field| {
                    if field.name == "disable_parallel_tool_use" {
                        field.value.kind() == Kind::Boolean
                    } else {
                        field.value.kind() == Kind::String
                    }
                })
        }
        _ => portable_initial_field(member),
    }
}

fn portable_initial_field(member: &Member) -> bool {
    let value = &member.value;
    if value.kind() == Kind::Null && !matches!(member.name.as_str(), "input" | "messages") {
        return true;
    }
    match member.name.as_str() {
        "input" | "messages" => portable_initial_input(value),
        "system" => portable_text_content(value),
        "model"
        | "instructions"
        | "service_tier"
        | "truncation"
        | "safety_identifier"
        | "user"
        | "prompt_cache_key"
        | "prompt_cache_retention" => value.kind() == Kind::String,
        "stream" | "store" | "background" | "parallel_tool_calls" => value.kind() == Kind::Boolean,
        "max_output_tokens" | "max_tokens" | "max_tool_calls" | "temperature" | "top_p"
        | "top_k" => value.kind() == Kind::Number,
        "metadata" => portable_object_values(value, Kind::String),
        "reasoning" => {
            portable_fields(value, &["effort", "summary"])
                && portable_object_values(value, Kind::String)
        }
        "text" => {
            portable_fields(value, &["verbosity"]) && portable_object_values(value, Kind::String)
        }
        "stream_options" => {
            portable_fields(value, &["include_usage", "include_obfuscation"])
                && portable_object_values(value, Kind::Boolean)
        }
        "include" | "stop_sequences" => {
            value.kind() == Kind::Array && value.elements().iter().all(|e| e.kind() == Kind::String)
        }
        "tools" => {
            value.kind() == Kind::Array
                && value.elements().iter().all(|tool| {
                    tool.lookup("type").and_then(|v| v.text()).as_deref() == Some("function")
                        && portable_function(tool)
                })
        }
        "tool_choice" => {
            if value.kind() == Kind::String {
                return matches!(value.text().as_deref(), Some("auto" | "none" | "required"));
            }
            value.lookup("type").and_then(|v| v.text()).as_deref() == Some("function")
                && portable_fields(value, &["type", "name"])
                && portable_object_values(value, Kind::String)
        }
        _ => false,
    }
}

fn portable_object_values(value: &Value, kind: Kind) -> bool {
    value.kind() == Kind::Object && value.members().iter().all(|m| m.value.kind() == kind)
}

fn portable_initial_input(input: &Value) -> bool {
    if input.kind() == Kind::String {
        return true;
    }
    if input.kind() != Kind::Array {
        return false;
    }
    for item in input.elements() {
        let type_name = item
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        let role_name = item
            .lookup("role")
            .and_then(|v| v.text())
            .unwrap_or_default();
        if item.kind() != Kind::Object
            || (!type_name.is_empty() && type_name != "message")
            || !matches!(role_name.as_str(), "user" | "system" | "developer")
            || !portable_fields(&item, &["role", "content", "type"])
        {
            return false;
        }
        let Some(content) = item.lookup("content") else {
            return false;
        };
        if !portable_text_content(&content) {
            return false;
        }
    }
    true
}

fn portable_text_content(content: &Value) -> bool {
    if content.kind() == Kind::String {
        return true;
    }
    if content.kind() != Kind::Array {
        return false;
    }
    content.elements().iter().all(|part| {
        let type_name = part
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        matches!(type_name.as_str(), "input_text" | "text")
            && part
                .lookup("text")
                .is_some_and(|v| v.kind() == Kind::String)
            && portable_fields(part, &["type", "text"])
    })
}

fn portable_fields(value: &Value, allowed: &[&str]) -> bool {
    value.kind() == Kind::Object
        && value
            .members()
            .iter()
            .all(|m| allowed.contains(&m.name.as_str()))
}

fn portable_initial_chat(root: &Value) -> bool {
    if !portable_fields(
        root,
        &[
            "model",
            "messages",
            "stream",
            "stream_options",
            "max_tokens",
            "max_completion_tokens",
            "temperature",
            "top_p",
            "parallel_tool_calls",
            "tools",
            "tool_choice",
            "reasoning_effort",
        ],
    ) {
        return false;
    }
    root.members()
        .iter()
        .all(|member| match member.name.as_str() {
            "reasoning_effort" => matches!(
                member.value.text().as_deref(),
                Some("low" | "medium" | "high")
            ),
            "max_completion_tokens" => member.value.kind() == Kind::Number,
            "tools" => {
                member.value.kind() == Kind::Array
                    && member.value.elements().iter().all(|tool| {
                        let kind = tool.lookup("type").and_then(|v| v.text());
                        let func = tool.lookup("function");
                        kind.as_deref() == Some("function")
                            && portable_fields(tool, &["type", "function"])
                            && func.as_ref().is_some_and(portable_function)
                    })
            }
            "tool_choice" => {
                if matches!(member.value.kind(), Kind::String | Kind::Null) {
                    return portable_initial_field(member);
                }
                let kind = member.value.lookup("type").and_then(|v| v.text());
                let func = member.value.lookup("function");
                kind.as_deref() == Some("function")
                    && portable_fields(&member.value, &["type", "function"])
                    && func.as_ref().is_some_and(|f| {
                        portable_fields(f, &["name"]) && portable_object_values(f, Kind::String)
                    })
            }
            "stream_options" => {
                portable_fields(&member.value, &["include_usage"])
                    && portable_object_values(&member.value, Kind::Boolean)
            }
            _ => portable_initial_field(member),
        })
}

fn portable_function(function: &Value) -> bool {
    portable_fields(
        function,
        &["type", "name", "description", "parameters", "strict"],
    ) && function
        .members()
        .iter()
        .all(|field| match field.name.as_str() {
            "parameters" => field.value.kind() == Kind::Object,
            "strict" => matches!(field.value.kind(), Kind::Boolean | Kind::Null),
            _ => field.value.kind() == Kind::String,
        })
}

pub fn rewrite_request_model(body: &[u8], from: &str, to: &str) -> Result<Vec<u8>, Refusal> {
    rewrite_model(body, from, to, |_| "/model")
}

pub fn rewrite_response_model(body: &[u8], from: &str, to: &str) -> Result<Vec<u8>, Refusal> {
    rewrite_model(body, from, to, |_| "/model")
}

pub fn rewrite_event_model(
    body: &[u8],
    protocol: Protocol,
    from: &str,
    to: &str,
) -> Result<Vec<u8>, Refusal> {
    rewrite_model(body, from, to, |doc| event_model_pointer(doc, protocol))
}

pub fn rewrite_event_frame(
    frame: &RawSseFrame,
    protocol: Protocol,
    from: &str,
    to: &str,
) -> Result<Vec<u8>, Refusal> {
    if !frame.has_data {
        return Ok(frame.bytes.clone());
    }
    let Some((start, end, replacement)) = model_change(&frame.data, from, to, |doc| {
        event_model_pointer(doc, protocol)
    })?
    else {
        return Ok(frame.bytes.clone());
    };
    frame
        .replace_data(start, end, &replacement)
        .map_err(|_| Refusal::new(400, "code_body_invalid"))
}

fn event_model_pointer(doc: &Document, protocol: Protocol) -> &'static str {
    let name = doc
        .lookup("/type")
        .and_then(|v| v.text())
        .unwrap_or_default();
    match protocol {
        Protocol::Messages if name == "message_start" => "/message/model",
        Protocol::Responses if is_response_lifecycle_event(&name) => "/response/model",
        Protocol::Chat => "/model",
        _ => "",
    }
}

fn rewrite_model<F>(body: &[u8], from: &str, to: &str, pointer: F) -> Result<Vec<u8>, Refusal>
where
    F: FnOnce(&Document) -> &'static str,
{
    let Some((start, end, replacement)) = model_change(body, from, to, pointer)? else {
        return Ok(body.to_vec());
    };
    let mut out = Vec::with_capacity(body.len() - (end - start) + replacement.len());
    out.extend_from_slice(&body[..start]);
    out.extend_from_slice(&replacement);
    out.extend_from_slice(&body[end..]);
    Ok(out)
}

fn model_change<F>(
    body: &[u8],
    from: &str,
    to: &str,
    pointer: F,
) -> Result<Option<(usize, usize, Vec<u8>)>, Refusal>
where
    F: FnOnce(&Document) -> &'static str,
{
    let doc = oif::parse_json(
        body,
        Limits {
            max_bytes: MAX_BODY,
            ..Limits::default()
        },
    )
    .map_err(|_| Refusal::new(400, "code_body_invalid"))?;
    let path = pointer(&doc);
    if path.is_empty() || from == to {
        return Ok(None);
    }
    let Some(val) = doc.lookup(path) else {
        return Ok(None);
    };
    if val.text().as_deref() != Some(from) {
        return Ok(None);
    }
    let span = val.span();
    let replacement = serde_json::to_vec(to).map_err(|_| Refusal::new(400, "code_body_invalid"))?;
    Ok(Some((span.start(), span.end(), replacement)))
}
