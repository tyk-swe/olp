use olp_domain::oif::{Kind, Value};

use crate::operations::OperationError;
use crate::operations::value::{member, optional, string_val};

use super::policy::{known, policy_conflict};

pub(crate) fn policy_shapes(root: &Value, id: &str) -> Result<(), OperationError> {
    match id {
        "openai-input-tokens" => openai_policy_shapes(root),
        "anthropic-count-tokens" => anthropic_policy_shapes(root),
        "gemini-count-tokens" => gemini_policy_shapes(root),
        "bedrock-count-tokens" => bedrock_policy_shapes(root),
        _ => Ok(()),
    }
}

fn openai_policy_shapes(root: &Value) -> Result<(), OperationError> {
    openai_items(&member(root, "input"), "/input")?;
    if let Some(tools) = root.lookup("tools")
        && tools.kind() == Kind::Array
    {
        for (i, tool) in tools.elements().iter().enumerate() {
            if string_val(&member(tool, "type")) != "function" {
                return Err(policy_conflict(&format!("/tools/{i}")));
            }
            known(
                tool,
                &["type", "name", "description", "parameters", "strict"],
            )?;
        }
    }
    if let Some(reasoning) = root.lookup("reasoning")
        && reasoning.kind() == Kind::Object
    {
        known(&reasoning, &["effort", "summary", "generate_summary"])?;
    }
    Ok(())
}

fn anthropic_policy_shapes(root: &Value) -> Result<(), OperationError> {
    for (i, message) in member(root, "messages").elements().iter().enumerate() {
        known(message, &["role", "content"])?;
        anthropic_content(
            &member(message, "content"),
            &format!("/messages/{i}/content"),
        )?;
    }
    anthropic_content(&member(root, "system"), "/system")?;
    for (i, tool) in member(root, "tools").elements().iter().enumerate() {
        let kind = member(tool, "type");
        if kind.kind() != Kind::Absent && string_val(&kind) != "custom" {
            return Err(policy_conflict(&format!("/tools/{i}")));
        }
        known(
            tool,
            &[
                "type",
                "name",
                "description",
                "input_schema",
                "cache_control",
                "strict",
                "defer_loading",
            ],
        )?;
    }
    Ok(())
}

fn gemini_policy_shapes(root: &Value) -> Result<(), OperationError> {
    let full = member(root, "generateContentRequest");
    let content_root = if full.kind() == Kind::Object {
        full
    } else {
        root.clone()
    };
    for (i, content) in member(&content_root, "contents")
        .elements()
        .iter()
        .enumerate()
    {
        gemini_policy_content(content, &format!("/contents/{i}"))?;
    }
    if let Some(system) = content_root.lookup("systemInstruction")
        && !optional(&system)
    {
        gemini_policy_content(&system, "/systemInstruction")?;
    }
    for (i, tool) in member(&content_root, "tools").elements().iter().enumerate() {
        known(tool, &["functionDeclarations"])?;
        if tool.lookup("functionDeclarations").is_none() {
            return Err(policy_conflict(&format!("/tools/{i}")));
        }
    }
    Ok(())
}

fn bedrock_policy_shapes(root: &Value) -> Result<(), OperationError> {
    let converse = member(&member(root, "input"), "converse");
    for (i, message) in member(&converse, "messages").elements().iter().enumerate() {
        known(message, &["role", "content"])?;
        bedrock_content(
            &member(message, "content"),
            &format!("/input/converse/messages/{i}/content"),
        )?;
    }
    if let Some(system) = converse.lookup("system") {
        bedrock_content(&system, "/input/converse/system")?;
    }
    Ok(())
}

fn openai_items(input: &Value, path: &str) -> Result<(), OperationError> {
    if input.kind() == Kind::String || optional(input) {
        return Ok(());
    }
    for (i, item) in input.elements().iter().enumerate() {
        let p = format!("{path}/{i}");
        let kind = string_val(&member(item, "type"));
        match kind.as_str() {
            "" | "message" => {
                known(item, &["type", "role", "content", "id", "status", "phase"])?;
                let content = member(item, "content");
                if content.kind() == Kind::String {
                    continue;
                }
                for (j, block) in content.elements().iter().enumerate() {
                    if !matches!(
                        string_val(&member(block, "type")).as_str(),
                        "input_text" | "output_text" | "text" | "refusal"
                    ) {
                        return Err(policy_conflict(&format!("{p}/content/{j}")));
                    }
                    known(block, &["type", "text", "refusal", "annotations"])?;
                }
            }
            "function_call" => {
                known(
                    item,
                    &["type", "name", "call_id", "arguments", "id", "status"],
                )?;
            }
            "function_call_output" => {
                known(item, &["type", "call_id", "output", "id", "status"])?;
                if member(item, "output").kind() != Kind::String {
                    return Err(policy_conflict(&format!("{p}/output")));
                }
            }
            "reasoning" => {
                known(item, &["type", "id", "summary", "status"])?;
                for summary in member(item, "summary").elements() {
                    if string_val(&member(&summary, "type")) != "summary_text" {
                        return Err(policy_conflict(&format!("{p}/summary")));
                    }
                    known(&summary, &["type", "text"])?;
                }
            }
            _ => return Err(policy_conflict(&p)),
        }
    }
    Ok(())
}

fn anthropic_content(content: &Value, path: &str) -> Result<(), OperationError> {
    if matches!(content.kind(), Kind::String | Kind::Absent) {
        return Ok(());
    }
    for (i, block) in content.elements().iter().enumerate() {
        let p = format!("{path}/{i}");
        match string_val(&member(block, "type")).as_str() {
            "text" => known(block, &["type", "text", "cache_control", "citations"])?,
            "thinking" => known(block, &["type", "thinking", "signature"])?,
            "tool_use" => known(block, &["type", "id", "name", "input", "cache_control"])?,
            "tool_result" => {
                known(
                    block,
                    &[
                        "type",
                        "tool_use_id",
                        "content",
                        "is_error",
                        "cache_control",
                    ],
                )?;
                anthropic_content(&member(block, "content"), &format!("{p}/content"))?;
            }
            _ => return Err(policy_conflict(&p)),
        }
    }
    Ok(())
}

fn gemini_policy_content(content: &Value, path: &str) -> Result<(), OperationError> {
    known(content, &["role", "parts"])?;
    for (i, part) in member(content, "parts").elements().iter().enumerate() {
        let p = format!("{path}/parts/{i}");
        known(
            part,
            &["text", "thought", "functionCall", "functionResponse"],
        )?;
        if let Some(call) = part.lookup("functionCall") {
            known(&call, &["name", "args", "id"])?;
        }
        if let Some(response) = part.lookup("functionResponse") {
            known(&response, &["name", "response", "id"])?;
        }
        if part.lookup("text").is_none()
            && part.lookup("functionCall").is_none()
            && part.lookup("functionResponse").is_none()
        {
            return Err(policy_conflict(&p));
        }
    }
    Ok(())
}

fn bedrock_content(content: &Value, path: &str) -> Result<(), OperationError> {
    for (i, block) in content.elements().iter().enumerate() {
        let p = format!("{path}/{i}");
        let members = block.members();
        if members.len() != 1 {
            return Err(policy_conflict(&p));
        }
        let m = &members[0];
        match m.name.as_str() {
            "text" => {
                if m.value.kind() != Kind::String {
                    return Err(policy_conflict(&p));
                }
            }
            "cachePoint" => known(&m.value, &["type", "ttl"])?,
            "toolUse" => known(&m.value, &["toolUseId", "name", "input", "type"])?,
            "toolResult" => {
                known(&m.value, &["toolUseId", "content", "status", "type"])?;
                for item in member(&m.value, "content").elements() {
                    known(&item, &["text", "json"])?;
                }
            }
            _ => return Err(policy_conflict(&p)),
        }
    }
    Ok(())
}
