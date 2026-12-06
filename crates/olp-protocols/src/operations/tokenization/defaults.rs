use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Value};
use serde_json::json;

use crate::operations::value::{field_schema, invalid, object_schema, raw_json, string_val};
use crate::operations::{Field, OperationError};

pub(crate) fn field<F>(schema: &serde_json::Value, valid: F) -> Field
where
    F: Fn(&Value) -> bool + Send + Sync + 'static,
{
    field_schema(schema, move |v| {
        if !valid(v) {
            return Err(invalid(
                "default",
                "The value does not match this native control's schema.",
            ));
        }
        Ok(())
    })
}

pub(crate) fn nullable_string(v: &Value) -> bool {
    matches!(v.kind(), Kind::String | Kind::Null)
}

pub(crate) fn nullable_object(v: &Value) -> bool {
    matches!(v.kind(), Kind::Object | Kind::Null)
}

pub(crate) fn nullable_array(v: &Value) -> bool {
    matches!(v.kind(), Kind::Array | Kind::Null)
}

pub(crate) fn count_defaults(id: &str) -> BTreeMap<String, Field> {
    let mut fields = BTreeMap::new();
    match id {
        "openai-input-tokens" => {
            fields.insert(
                "instructions".to_owned(),
                field(&json!({"type": ["string", "null"]}), nullable_string),
            );
            fields.insert(
                "parallel_tool_calls".to_owned(),
                field(&json!({"type": ["boolean", "null"]}), |v| {
                    matches!(v.kind(), Kind::Boolean | Kind::Null)
                }),
            );
            for name in ["reasoning", "text"] {
                fields.insert(
                    name.to_owned(),
                    field(&json!({"type": ["object", "null"]}), nullable_object),
                );
            }
            fields.insert(
                "tools".to_owned(),
                field(&json!({"type": ["array", "null"]}), nullable_array),
            );
            fields.insert(
                "tool_choice".to_owned(),
                field(&json!({"type": ["string", "object", "null"]}), |v| {
                    nullable_string(v) || v.kind() == Kind::Object
                }),
            );
            fields.insert(
                "truncation".to_owned(),
                field(&json!({"enum": ["auto", "disabled"]}), |v| {
                    matches!(string_val(v).as_str(), "auto" | "disabled")
                }),
            );
        }
        "anthropic-count-tokens" => {
            fields.insert(
                "system".to_owned(),
                field(&json!({"type": ["string", "array"]}), |v| {
                    matches!(v.kind(), Kind::String | Kind::Array)
                }),
            );
            fields.insert(
                "tools".to_owned(),
                field(&json!({"type": "array"}), |v| v.kind() == Kind::Array),
            );
            for name in ["thinking", "tool_choice", "output_config"] {
                fields.insert(
                    name.to_owned(),
                    field(&json!({"type": "object"}), |v| v.kind() == Kind::Object),
                );
            }
            fields.insert(
                "cache_control".to_owned(),
                field(&json!({"type": ["object", "null"]}), nullable_object),
            );
        }
        _ => {}
    }
    fields
}

pub(crate) fn count_request_schema(id: &str) -> Vec<u8> {
    match id {
        "openai-input-tokens" => object_schema(
            &json!({
                "model": {"type": ["string", "null"]},
                "input": {"type": ["string", "array", "null"]},
            }),
            &[],
        ),
        "anthropic-count-tokens" => object_schema(
            &json!({
                "model": {"type": "string"},
                "messages": {
                    "type": "array",
                    "items": {"type": "object", "required": ["role", "content"]}
                },
            }),
            &["model", "messages"],
        ),
        "gemini-count-tokens" => object_schema(
            &json!({
                "contents": {"type": ["array", "null"]},
                "generateContentRequest": {"type": ["object", "null"]},
            }),
            &[],
        ),
        _ => object_schema(
            &json!({
                "input": {
                    "type": "object",
                    "minProperties": 1,
                    "maxProperties": 1,
                    "properties": {
                        "converse": {"type": "object"},
                        "invokeModel": {"type": "object", "required": ["body"]},
                    },
                },
            }),
            &["input"],
        ),
    }
}

pub(crate) fn count_probe(id: &str, model: &str) -> Vec<u8> {
    match id {
        "openai-input-tokens" => {
            raw_json(&json!({"model": model, "input": "Count this neutral input."}))
        }
        "anthropic-count-tokens" => raw_json(&json!({
            "model": model,
            "messages": [{"role": "user", "content": "Count this neutral input."}],
        })),
        "gemini-count-tokens" => {
            br#"{"contents":[{"role":"user","parts":[{"text":"Count this neutral input."}]}]}"#
                .to_vec()
        }
        _ => {
            br#"{"input":{"converse":{"messages":[{"role":"user","content":[{"text":"Count this neutral input."}]}]}}}"#
                .to_vec()
        }
    }
}

pub(crate) fn validate_defaults(
    root: &Value,
    defaults: &BTreeMap<String, Field>,
) -> Result<(), OperationError> {
    for (name, f) in defaults {
        if let Some(value) = root.lookup(name)
            && (f.validate)(&value).is_err()
        {
            return Err(invalid(
                name,
                "The control does not match its native schema.",
            ));
        }
    }
    Ok(())
}
