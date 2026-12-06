use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Request, Value, pointer};
use serde_json::json;

use crate::operations::value::{
    boolean_field, enum_field, error, field_schema, invalid, member, nullable_boolean_field,
    optional, positive_int, string_val,
};
use crate::operations::{Field, OperationError, Text};

use super::input_field;

pub(crate) const TEI_TRUNCATION_DIRECTIONS: &[&str] = &["left", "right", "Left", "Right"];
pub(crate) const BEDROCK_EMBEDDING_TYPES: &[&str] = &["float", "binary"];
pub(crate) const VOYAGE_INPUT_TYPES: &[&str] = &["query", "document"];

fn positive_field() -> Field {
    field_schema(
        &json!({"type": ["integer", "null"], "minimum": 1}),
        positive_int,
    )
}

fn text_field() -> Field {
    field_schema(&json!({"type": ["string", "null"]}), |v| {
        if !optional(v) && v.kind() != Kind::String {
            return Err(invalid("default", "Use text or native null."));
        }
        Ok(())
    })
}

fn make_enum(values: &'static [&'static str]) -> Field {
    enum_field(
        "default",
        "The native option is outside the declared enum.",
        values,
    )
}

pub(crate) fn defaults(id: &str) -> BTreeMap<String, Field> {
    let mut fields = BTreeMap::new();
    match id {
        "openai-embeddings" => {
            fields.insert("dimensions".to_owned(), positive_field());
            fields.insert(
                "encoding_format".to_owned(),
                make_enum(&["float", "base64"]),
            );
        }
        "voyage-embeddings" => insert_voyage_defaults(&mut fields),
        "gemini-embeddings" => {
            fields.insert("outputDimensionality".to_owned(), positive_field());
            fields.insert("taskType".to_owned(), text_field());
            fields.insert("title".to_owned(), text_field());
        }
        "gemini-batch-embeddings" => {}
        "vertex-embeddings" => {
            fields.insert(
                "parameters".to_owned(),
                field_schema(&json!({"type": "object"}), |v| {
                    if v.kind() != Kind::Object {
                        return Err(invalid("parameters", "Use a native parameter object."));
                    }
                    Ok(())
                }),
            );
        }
        "bedrock-embeddings" => insert_bedrock_defaults(&mut fields),
        _ => {
            fields.insert("truncate".to_owned(), nullable_boolean_field());
            fields.insert(
                "truncation_direction".to_owned(),
                make_enum(TEI_TRUNCATION_DIRECTIONS),
            );
            fields.insert("prompt_name".to_owned(), text_field());
            if id == "tei-embeddings" {
                fields.insert("normalize".to_owned(), boolean_field("Use a boolean."));
                fields.insert("dimensions".to_owned(), positive_field());
            }
        }
    }
    fields
}

fn insert_voyage_defaults(fields: &mut BTreeMap<String, Field>) {
    fields.insert("output_dimension".to_owned(), positive_field());
    fields.insert("truncation".to_owned(), boolean_field("Use a boolean."));
    fields.insert(
        "output_dtype".to_owned(),
        make_enum(&["float", "int8", "uint8", "binary", "ubinary"]),
    );
    fields.insert(
        "input_type".to_owned(),
        field_schema(
            &json!({"type": ["string", "null"], "enum": ["query", "document", null]}),
            |v| {
                if v.kind() == Kind::Null || VOYAGE_INPUT_TYPES.contains(&string_val(v).as_str()) {
                    return Ok(());
                }
                Err(invalid("input_type", "Use query, document or native null."))
            },
        ),
    );
    fields.insert(
        "encoding_format".to_owned(),
        field_schema(
            &json!({"type": ["string", "null"], "enum": ["base64", null]}),
            |v| {
                if v.kind() == Kind::Null || string_val(v) == "base64" {
                    return Ok(());
                }
                Err(invalid("encoding_format", "Use base64 or native null."))
            },
        ),
    );
}

fn insert_bedrock_defaults(fields: &mut BTreeMap<String, Field>) {
    fields.insert("dimensions".to_owned(), positive_field());
    fields.insert("normalize".to_owned(), boolean_field("Use a boolean."));
    fields.insert(
        "embeddingTypes".to_owned(),
        field_schema(
            &json!({"type": "array", "minItems": 1, "items": {"enum": BEDROCK_EMBEDDING_TYPES}}),
            |v| {
                if v.kind() != Kind::Array || v.is_empty() {
                    return Err(invalid("embeddingTypes", "Use native embedding types."));
                }
                for e in v.elements() {
                    if !BEDROCK_EMBEDDING_TYPES.contains(&string_val(&e).as_str()) {
                        return Err(invalid("embeddingTypes", "Use float or binary."));
                    }
                }
                Ok(())
            },
        ),
    );
}

pub(crate) fn input_text(request: &Request, id: &str) -> Result<Vec<Text>, OperationError> {
    let root = request.document().root();
    if id.starts_with("tei-") && !optional(&member(&root, "prompt_name")) {
        return Err(error(
            "policy_conflict",
            "/prompt_name",
            "native_prefix_scope",
            "The selected provider prefix is not available to this input policy.",
        ));
    }
    let defs = defaults(id);
    let inp_field = input_field(id);
    for field in root.members() {
        let is_known = field.name == inp_field
            || matches!(field.name.as_str(), "model" | "user")
            || defs.contains_key(&field.name);
        if !is_known {
            return Err(error(
                "policy_conflict",
                "/native_extension",
                "input_policy_coverage",
                "The input policy has no inspection contract for an unknown native embedding control.",
            ));
        }
    }
    let mut out = Vec::new();
    for name in [inp_field, "input_type", "prompt_name", "title"] {
        if let Some(value) = root.lookup(name) {
            visit_text(&value, &format!("/{name}"), &mut out);
        }
    }
    if id.starts_with("gemini-") {
        for t in &out {
            if t.pointer.contains("inlineData") || t.pointer.contains("fileData") {
                return Err(error(
                    "policy_conflict",
                    "/content",
                    "input_policy_coverage",
                    "This text policy cannot inspect native media embedding inputs.",
                ));
            }
        }
    }
    Ok(out)
}

fn visit_text(value: &Value, path: &str, out: &mut Vec<Text>) {
    match value.kind() {
        Kind::String => out.push(Text {
            pointer: path.to_owned(),
            value: string_val(value),
        }),
        Kind::Array => {
            for (index, child) in value.elements().iter().enumerate() {
                visit_text(child, &pointer(path, &index.to_string()), out);
            }
        }
        Kind::Object => {
            for field in value.members() {
                if field.name != "model" {
                    visit_text(&field.value, &pointer(path, &field.name), out);
                }
            }
        }
        _ => {}
    }
}
