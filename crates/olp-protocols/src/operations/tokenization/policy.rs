use olp_domain::oif::{Kind, Limits, OifResult, Request, Value, parse_json, pointer};

use crate::operations::value::{error, member, optional, string_val};
use crate::operations::{OperationError, Text};

use super::counts::count_request;
use super::policy_shapes::policy_shapes;
use super::tokenize::tokenize_request;

pub(crate) fn policy_conflict(path: &str) -> OperationError {
    error(
        "policy_conflict",
        path,
        "native_text_coverage",
        "The policy cannot inspect this native input scope.",
    )
}

pub(crate) fn known(root: &Value, names: &[&str]) -> Result<(), OperationError> {
    for m in root.members() {
        if !names.contains(&m.name.as_str()) {
            return Err(policy_conflict(&pointer("", &m.name)));
        }
    }
    Ok(())
}

fn collect(value: &Value, path: &str, schema: bool) -> Result<Vec<Text>, OperationError> {
    const SCHEMA_KEYS: &[&str] = &["schema", "input_schema", "parameters", "args", "json"];
    const OPAQUE_KEYS: &[&str] = &[
        "data",
        "bytes",
        "body",
        "image_url",
        "imageUrl",
        "url",
        "file_data",
        "fileData",
        "inline_data",
        "inlineData",
        "encrypted_content",
        "encryptedContent",
        "file_id",
        "cachedContent",
    ];
    let mut out = Vec::new();
    match value.kind() {
        Kind::String => out.push(Text {
            pointer: path.to_owned(),
            value: string_val(value),
        }),
        Kind::Array => {
            for (i, item) in value.elements().iter().enumerate() {
                out.extend(collect(item, &format!("{path}/{i}"), schema)?);
            }
        }
        Kind::Object => {
            let obj_type = string_val(&member(value, "type"));
            for m in value.members() {
                let p = pointer(path, &m.name);
                let child_schema = schema
                    || SCHEMA_KEYS.contains(&m.name.as_str())
                    || (m.name == "input"
                        && (obj_type == "tool_use" || path.ends_with("/toolUse")))
                    || (m.name == "response" && path.ends_with("/functionResponse"));
                if m.name == "arguments" && obj_type == "function_call" {
                    let arg_str = string_val(&m.value);
                    let parsed = parse_json(arg_str.as_bytes(), Limits::default())
                        .map_err(|_| policy_conflict(&p))?;
                    out.extend(collect(&parsed.root(), &p, true)?);
                }
                if !schema && OPAQUE_KEYS.contains(&m.name.as_str()) && !optional(&m.value) {
                    return Err(policy_conflict(&p));
                }
                if schema {
                    out.push(Text {
                        pointer: p.clone(),
                        value: m.name.clone(),
                    });
                }
                out.extend(collect(&m.value, &p, child_schema)?);
            }
        }
        _ => {}
    }
    Ok(out)
}

pub(crate) fn count_text(request: &Request, id: &str) -> Result<Vec<Text>, OperationError> {
    let view = count_request(request, id)?;
    let root = request.document().root();
    match id {
        "openai-input-tokens" => known(
            &root,
            &[
                "model",
                "input",
                "instructions",
                "parallel_tool_calls",
                "personality",
                "previous_response_id",
                "conversation",
                "reasoning",
                "text",
                "tool_choice",
                "tools",
                "truncation",
            ],
        )?,
        "anthropic-count-tokens" => known(
            &root,
            &[
                "model",
                "messages",
                "system",
                "tools",
                "thinking",
                "tool_choice",
                "cache_control",
                "output_config",
            ],
        )?,
        "gemini-count-tokens" => {
            known(&root, &["contents", "generateContentRequest"])?;
            let full = member(&root, "generateContentRequest");
            if full.kind() == Kind::Object {
                known(
                    &full,
                    &[
                        "model",
                        "contents",
                        "systemInstruction",
                        "tools",
                        "toolConfig",
                        "safetySettings",
                        "generationConfig",
                        "cachedContent",
                    ],
                )?;
            }
        }
        "bedrock-count-tokens" => {
            if view.scope == "invoke-model-body" {
                return Err(policy_conflict("/input/invokeModel/body"));
            }
            known(&root, &["input"])?;
            let converse = member(&member(&root, "input"), "converse");
            known(
                &converse,
                &[
                    "messages",
                    "system",
                    "toolConfig",
                    "additionalModelRequestFields",
                ],
            )?;
            if let Some(value) = converse.lookup("additionalModelRequestFields")
                && !optional(&value)
            {
                return Err(policy_conflict(
                    "/input/converse/additionalModelRequestFields",
                ));
            }
        }
        _ => {}
    }
    policy_shapes(&root, id)?;
    collect(&root, "", false)
}

pub(crate) fn tokenize_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let _ = tokenize_request(request)?;
    let root = request.document().root();
    known(&root, &["inputs", "add_special_tokens", "prompt_name"])?;
    if let Some(prompt) = root.lookup("prompt_name")
        && prompt.kind() != Kind::Null
    {
        return Err(policy_conflict("/prompt_name"));
    }
    collect(&member(&root, "inputs"), "/inputs", false)
}

pub(crate) fn output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    let root = result.source().root();
    let mut texts = collect(&root, "", false)?;
    collect_keys(&root, "", &mut texts);
    Ok(texts)
}

fn collect_keys(value: &Value, path: &str, out: &mut Vec<Text>) {
    match value.kind() {
        Kind::Object => {
            for m in value.members() {
                let p = pointer(path, &m.name);
                out.push(Text {
                    pointer: p.clone(),
                    value: m.name,
                });
                collect_keys(&m.value, &p, out);
            }
        }
        Kind::Array => {
            for (i, item) in value.elements().iter().enumerate() {
                collect_keys(item, &format!("{path}/{i}"), out);
            }
        }
        _ => {}
    }
}
