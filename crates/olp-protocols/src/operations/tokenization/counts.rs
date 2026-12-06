use olp_domain::oif::{Kind, OifResult, Request, Value, pointer};

use crate::operations::value::{
    error, invalid, member, optional, parse_exact_uint, string_val, valid_strict_base64, violation,
};
use crate::operations::{OperationError, OperationView};

use super::defaults::{count_defaults, nullable_string, validate_defaults};
use super::{CountRequest, CountResult, strip_model_prefix};

pub(crate) fn count_request(source: &Request, id: &str) -> Result<CountRequest, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request", "Use a native token-count object."));
    }
    validate_defaults(&root, &count_defaults(id))?;
    let scope = match id {
        "openai-input-tokens" => validate_openai_count(&root)?,
        "anthropic-count-tokens" => validate_anthropic_count(&root)?,
        "gemini-count-tokens" => validate_gemini_count(&root)?,
        "bedrock-count-tokens" => validate_bedrock_count(&root)?,
        _ => String::new(),
    };
    Ok(CountRequest {
        source: source.clone(),
        dialect: id.to_owned(),
        scope,
    })
}

fn validate_openai_count(root: &Value) -> Result<String, OperationError> {
    if let Some(model) = root.lookup("model")
        && !nullable_string(&model)
    {
        return Err(invalid("model", "Use a native model string or null."));
    }
    let input = member(root, "input");
    if !optional(&input) && !matches!(input.kind(), Kind::String | Kind::Array) {
        return Err(invalid("input", "Use native text, input items, or null."));
    }
    if input.kind() == Kind::Array {
        for item in input.elements() {
            if item.kind() != Kind::Object {
                return Err(invalid("input", "Response input items must be objects."));
            }
        }
    }
    for name in ["previous_response_id", "conversation"] {
        if let Some(value) = root.lookup(name)
            && !optional(&value)
        {
            return Err(resource_error(&format!("/{name}")));
        }
    }
    resource_blocks(&input, "/input")?;
    Ok("responses-input".to_owned())
}

fn validate_anthropic_count(root: &Value) -> Result<String, OperationError> {
    if string_val(&member(root, "model")).is_empty() {
        return Err(invalid("model", "Use a native model identity."));
    }
    let msgs = member(root, "messages");
    validate_messages(&msgs, "messages", false)?;
    resource_blocks(&msgs, "/messages")?;
    Ok("messages-system-tools".to_owned())
}

fn validate_gemini_count(root: &Value) -> Result<String, OperationError> {
    let mut contents = member(root, "contents");
    let full = member(root, "generateContentRequest");
    if !optional(&contents) && !optional(&full) {
        return Err(invalid(
            "generateContentRequest",
            "Native contents and generateContentRequest are mutually exclusive.",
        ));
    }
    let mut scope = "contents";
    if !optional(&full) {
        if full.kind() != Kind::Object {
            return Err(invalid(
                "generateContentRequest",
                "Use a native generate-content object.",
            ));
        }
        scope = "generate-content-request";
        contents = member(&full, "contents");
        resource_blocks(
            &member(&full, "systemInstruction"),
            "/generateContentRequest/systemInstruction",
        )?;
        if let Some(model) = full.lookup("model")
            && !nullable_string(&model)
        {
            return Err(invalid(
                "generateContentRequest.model",
                "Use a native model string or null.",
            ));
        }
        if let Some(cached) = full.lookup("cachedContent")
            && !optional(&cached)
        {
            return Err(resource_error("/generateContentRequest/cachedContent"));
        }
    }
    if !optional(&contents) {
        validate_gemini_contents(&contents)?;
    }
    resource_blocks(&contents, "/contents")?;
    Ok(scope.to_owned())
}

fn validate_bedrock_count(root: &Value) -> Result<String, OperationError> {
    let input = member(root, "input");
    if input.kind() != Kind::Object || input.len() != 1 {
        return Err(invalid(
            "input",
            "Choose exactly one native converse or invokeModel input.",
        ));
    }
    if let Some(converse) = input.lookup("converse") {
        if converse.kind() != Kind::Object {
            return Err(invalid("input.converse", "Use a native converse object."));
        }
        validate_messages(
            &member(&converse, "messages"),
            "input.converse.messages",
            true,
        )?;
        resource_blocks(&converse, "/input/converse")?;
        return Ok("converse".to_owned());
    }
    if let Some(invoke) = input.lookup("invokeModel") {
        let body = member(&invoke, "body");
        if invoke.kind() != Kind::Object || body.kind() != Kind::String {
            return Err(invalid(
                "input.invokeModel.body",
                "Use the native base64 request body.",
            ));
        }
        if !valid_strict_base64(&string_val(&body)) {
            return Err(invalid(
                "input.invokeModel.body",
                "The native body is not valid base64.",
            ));
        }
        return Ok("invoke-model-body".to_owned());
    }
    Err(invalid(
        "input",
        "This count input variant has no native contract.",
    ))
}

fn validate_messages(value: &Value, path: &str, bedrock: bool) -> Result<(), OperationError> {
    if value.kind() != Kind::Array {
        return Err(invalid(path, "Use a native message array."));
    }
    for message in value.elements() {
        let role = string_val(&member(&message, "role"));
        let content = member(&message, "content");
        let valid_role = role == "user" || role == "assistant" || (!bedrock && role == "system");
        let valid_content =
            content.kind() == Kind::Array || (!bedrock && content.kind() == Kind::String);
        if message.kind() != Kind::Object || !valid_role || !valid_content {
            return Err(invalid(
                path,
                "Messages require a native role and content representation.",
            ));
        }
        if content.kind() == Kind::Array {
            for block in content.elements() {
                if block.kind() != Kind::Object {
                    return Err(invalid(path, "Content blocks must be native objects."));
                }
            }
        }
    }
    Ok(())
}

fn validate_gemini_contents(value: &Value) -> Result<(), OperationError> {
    if value.kind() != Kind::Array {
        return Err(invalid("contents", "Use a native content array."));
    }
    for content in value.elements() {
        let parts = member(&content, "parts");
        if content.kind() != Kind::Object || parts.kind() != Kind::Array {
            return Err(invalid(
                "contents.parts",
                "Native contents require a parts array.",
            ));
        }
        for part in parts.elements() {
            if part.kind() != Kind::Object {
                return Err(invalid("contents.parts", "Native parts must be objects."));
            }
        }
    }
    Ok(())
}

fn resource_error(path: &str) -> OperationError {
    error(
        "resource_affinity",
        path,
        "resource_authority",
        "This native resource reference requires an authorized serving-bound resolver.",
    )
}

fn resource_blocks(value: &Value, path: &str) -> Result<(), OperationError> {
    if value.kind() == Kind::Array {
        for (i, item) in value.elements().iter().enumerate() {
            resource_blocks(item, &format!("{path}/{i}"))?;
        }
        return Ok(());
    }
    if value.kind() != Kind::Object {
        return Ok(());
    }
    let kind = string_val(&member(value, "type"));
    if kind == "item_reference" {
        return Err(resource_error(path));
    }
    if matches!(kind.as_str(), "input_file" | "input_image")
        && let Some(v) = value.lookup("file_id")
        && !optional(&v)
    {
        return Err(resource_error(&format!("{path}/file_id")));
    }
    if let Some(source) = value.lookup("source")
        && source.kind() == Kind::Object
        && string_val(&member(&source, "type")) == "file"
    {
        return Err(resource_error(&format!("{path}/source")));
    }
    for name in ["fileData", "file_data"] {
        if let Some(v) = value.lookup(name)
            && !optional(&v)
        {
            return Err(resource_error(&pointer(path, name)));
        }
    }
    for name in [
        "messages", "content", "parts", "source", "image", "document",
    ] {
        if let Some(nested) = value.lookup(name) {
            resource_blocks(&nested, &pointer(path, name))?;
        }
    }
    Ok(())
}

pub(crate) fn count_field(id: &str) -> &'static str {
    match id {
        "gemini-count-tokens" => "totalTokens",
        "bedrock-count-tokens" => "inputTokens",
        _ => "input_tokens",
    }
}

pub(crate) fn count_result(
    request: &Request,
    source: &OifResult,
    id: &str,
) -> Result<OperationView, OperationError> {
    let _ = count_request(request, id)?;
    let root = source.source().root();
    if root.kind() != Kind::Object {
        return Err(violation("result", "native_token_count"));
    }
    let name = count_field(id);
    if parse_exact_uint(&member(&root, name), 64).is_none() {
        return Err(violation(name, "native_token_count"));
    }
    if id == "openai-input-tokens"
        && string_val(&member(&root, "object")) != "response.input_tokens"
    {
        return Err(violation("object", "native_count_identity"));
    }
    if id == "gemini-count-tokens" {
        if let Some(cached) = root.lookup("cachedContentTokenCount")
            && parse_exact_uint(&cached, 64).is_none()
        {
            return Err(violation("cachedContentTokenCount", "native_cached_count"));
        }
        for field in ["promptTokensDetails", "cacheTokensDetails"] {
            let Some(details) = root.lookup(field) else {
                continue;
            };
            if details.kind() != Kind::Array {
                return Err(violation(field, "native_modality_counts"));
            }
            for item in details.elements() {
                if item.kind() != Kind::Object
                    || member(&item, "modality").kind() != Kind::String
                    || parse_exact_uint(&member(&item, "tokenCount"), 64).is_none()
                {
                    return Err(violation(field, "native_modality_counts"));
                }
            }
        }
    }
    Ok(OperationView::TokenCountResult(CountResult {
        source: source.clone(),
    }))
}

pub fn validate_route(request: &Request, route: &str) -> Result<(), OperationError> {
    if request.descriptor().dialect.id != "gemini-count-tokens" {
        return Ok(());
    }
    let full = member(&request.document().root(), "generateContentRequest");
    let Some(model) = full.lookup("model") else {
        return Ok(());
    };
    if model.kind() == Kind::Null {
        return Ok(());
    }
    if model.kind() != Kind::String || strip_model_prefix(&string_val(&model)) != route {
        return Err(error(
            "resource_affinity",
            "/generateContentRequest/model",
            "model_binding",
            "The embedded model does not name the selected route.",
        ));
    }
    Ok(())
}
