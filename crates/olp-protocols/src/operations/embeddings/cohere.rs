use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Request, Value};
use serde_json::json;

use crate::operations::tokenization::{MEDIA_TOKENS, heuristic_bytes_tokens};
use crate::operations::value::{
    decode_strict_base64_len, field_schema, int_val, invalid, member, raw_json, string_val,
};
use crate::operations::{Field, OperationError};

use super::{EmbeddingRequest, Format};

const COHERE_INPUT_TYPES: &[&str] = &[
    "search_document",
    "search_query",
    "classification",
    "clustering",
    "image",
];
const COHERE_EMBEDDING_TYPES: &[&str] = &["float", "int8", "uint8", "binary", "ubinary", "base64"];
const COHERE_OUTPUT_DIMENSIONS: &[i64] = &[256, 512, 1024, 1536];
const COHERE_TRUNCATION_MODES: &[&str] = &["NONE", "START", "END"];

pub(crate) fn cohere_request_schema() -> Vec<u8> {
    raw_json(&json!({
        "type": "object",
        "required": ["model", "input_type"],
        "anyOf": [
            {"required": ["texts"]},
            {"required": ["images"]},
            {"required": ["inputs"]},
        ],
        "properties": {
            "model": {"type": "string"},
            "input_type": {"type": "string", "enum": COHERE_INPUT_TYPES},
            "texts": {"type": "array", "items": {"type": "string"}},
            "images": {"type": "array", "items": {"type": "string"}},
            "inputs": {"type": "array", "items": {"type": "object"}},
            "embedding_types": {"type": "array", "items": {"type": "string", "enum": COHERE_EMBEDDING_TYPES}},
            "output_dimension": {"type": "integer", "enum": COHERE_OUTPUT_DIMENSIONS},
            "truncate": {"type": "string", "enum": COHERE_TRUNCATION_MODES},
        },
    }))
}

pub(crate) fn cohere_defaults() -> BTreeMap<String, Field> {
    let make_enum = |name: &'static str, values: &'static [&'static str]| {
        field_schema(&json!({"type": "string", "enum": values}), move |v| {
            if v.kind() != Kind::String || !values.contains(&string_val(v).as_str()) {
                return Err(invalid(
                    name,
                    "This native Cohere v2 value is not supported.",
                ));
            }
            Ok(())
        })
    };
    let make_positive = |name: &'static str, allowed: Option<&'static [i64]>| {
        let schema = match allowed {
            Some(vals) => json!({"type": "integer", "minimum": 1, "enum": vals}),
            None => json!({"type": "integer", "minimum": 1}),
        };
        field_schema(&schema, move |v| {
            let valid =
                int_val(v).is_some_and(|n| n >= 1 && allowed.is_none_or(|a| a.contains(&n)));
            if !valid {
                return Err(invalid(
                    name,
                    "Use a supported positive native Cohere v2 value.",
                ));
            }
            Ok(())
        })
    };
    let mut fields = BTreeMap::new();
    fields.insert(
        "input_type".to_owned(),
        make_enum("input_type", COHERE_INPUT_TYPES),
    );
    fields.insert(
        "truncate".to_owned(),
        make_enum("truncate", COHERE_TRUNCATION_MODES),
    );
    fields.insert(
        "output_dimension".to_owned(),
        make_positive("output_dimension", Some(COHERE_OUTPUT_DIMENSIONS)),
    );
    fields.insert("max_tokens".to_owned(), make_positive("max_tokens", None));
    fields.insert(
        "embedding_types".to_owned(),
        field_schema(
            &json!({"type": "array", "minItems": 1, "items": {"type": "string", "enum": COHERE_EMBEDDING_TYPES}}),
            |v| requested_cohere_types(v).map(|_| ()),
        ),
    );
    fields.insert(
        "priority".to_owned(),
        field_schema(
            &json!({"type": "integer", "minimum": 0, "maximum": 999}),
            |v| match int_val(v) {
                Some(n) if (0..=999).contains(&n) => Ok(()),
                _ => Err(invalid(
                    "priority",
                    "Use a native Cohere priority from 0 to 999.",
                )),
            },
        ),
    );
    fields
}

pub(crate) fn requested_cohere_types(value: &Value) -> Result<Vec<String>, OperationError> {
    if value.kind() == Kind::Absent {
        return Ok(vec!["float".to_owned()]);
    }
    if value.kind() != Kind::Array || value.is_empty() || value.len() > COHERE_EMBEDDING_TYPES.len()
    {
        return Err(invalid(
            "embedding_types",
            "Use a non-empty native Cohere embedding type set.",
        ));
    }
    let mut out = Vec::with_capacity(value.len());
    for entry in value.elements() {
        let kind = string_val(&entry);
        if entry.kind() != Kind::String
            || !COHERE_EMBEDDING_TYPES.contains(&kind.as_str())
            || out.contains(&kind)
        {
            return Err(invalid(
                "embedding_types",
                "Use distinct native float, integer, binary or base64 types.",
            ));
        }
        out.push(kind);
    }
    Ok(out)
}

pub(crate) fn cohere_format(kind: &str) -> Format {
    let mut format = Format {
        layout: "dense".to_owned(),
        dtype: "float".to_owned(),
        encoding: "array".to_owned(),
        logical_dimensions: 0,
        dimensions_known: false,
        bits_per_dimension: 32,
    };
    match kind {
        "int8" | "uint8" => {
            kind.clone_into(&mut format.dtype);
            format.bits_per_dimension = 8;
        }
        "binary" => {
            "packed-binary".clone_into(&mut format.layout);
            "int8".clone_into(&mut format.dtype);
            format.bits_per_dimension = 1;
        }
        "ubinary" => {
            "packed-binary".clone_into(&mut format.layout);
            "uint8".clone_into(&mut format.dtype);
            format.bits_per_dimension = 1;
        }
        "base64" => {
            "native-encoded".clone_into(&mut format.layout);
            "native".clone_into(&mut format.dtype);
            "base64".clone_into(&mut format.encoding);
            format.bits_per_dimension = 0;
        }
        _ => {}
    }
    format
}

fn cohere_image(value: &Value) -> Result<usize, OperationError> {
    const PREFIXES: &[&str] = &[
        "data:image/jpeg;base64",
        "data:image/png;base64",
        "data:image/webp;base64",
        "data:image/gif;base64",
    ];
    if value.kind() != Kind::String {
        return Err(invalid("images", "Use an original image data URI."));
    }
    let text = string_val(value);
    let Some((prefix, data)) = text.split_once(',') else {
        return Err(invalid(
            "images",
            "Use a supported original image data URI.",
        ));
    };
    if !PREFIXES.contains(&prefix.to_ascii_lowercase().as_str()) {
        return Err(invalid(
            "images",
            "Use a supported original image data URI.",
        ));
    }
    let Some(length) = decode_strict_base64_len(data).filter(|&n| n > 0 && n <= (20 << 20)) else {
        return Err(invalid(
            "images",
            "The original image data URI is invalid or exceeds the native bound.",
        ));
    };
    Ok(length)
}

pub(crate) fn lift_cohere_request(source: &Request) -> Result<EmbeddingRequest, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object
        || member(&root, "model").kind() != Kind::String
        || string_val(&member(&root, "model")).is_empty()
    {
        return Err(invalid("model", "Use the native Cohere v2 model identity."));
    }
    let input_type = member(&root, "input_type");
    if input_type.kind() != Kind::String
        || !COHERE_INPUT_TYPES.contains(&string_val(&input_type).as_str())
    {
        return Err(invalid(
            "input_type",
            "Use a declared native Cohere embedding task.",
        ));
    }
    for name in [
        "input",
        "output_dtype",
        "dimensions",
        "encoding_format",
        "sparse",
        "multivector",
    ] {
        if root.lookup(name).is_some() {
            return Err(invalid(
                name,
                "Use the native Cohere v2 embedding controls instead of a foreign alias.",
            ));
        }
    }
    let types = requested_cohere_types(&member(&root, "embedding_types"))?;
    let mut format = if types.len() > 1 {
        Format {
            layout: "native-typed".to_owned(),
            dtype: "native".to_owned(),
            ..Format::default()
        }
    } else {
        cohere_format(&types[0])
    };
    let dimension = member(&root, "output_dimension");
    if dimension.kind() != Kind::Absent {
        let Some(n) = int_val(&dimension).filter(|n| COHERE_OUTPUT_DIMENSIONS.contains(n)) else {
            return Err(invalid(
                "output_dimension",
                "Use a supported Embed v4 native output dimension.",
            ));
        };
        format.logical_dimensions = n;
        format.dimensions_known = true;
    }
    let defs = cohere_defaults();
    for name in ["max_tokens", "priority", "truncate"] {
        if let Some(v) = root.lookup(name)
            && let Some(field) = defs.get(name)
        {
            (field.validate)(&v)?;
        }
    }
    let (selected, selected_name) = select_cohere_collection(&root)?;
    let (inputs, estimate) = estimate_cohere_collection(&selected, selected_name)?;
    Ok(EmbeddingRequest {
        source: source.clone(),
        dialect: "cohere-embed-v2".to_owned(),
        inputs,
        format,
        estimate,
    })
}

fn select_cohere_collection(root: &Value) -> Result<(Value, &'static str), OperationError> {
    let mut selected: Option<(Value, &'static str)> = None;
    for name in ["texts", "images", "inputs"] {
        if let Some(value) = root.lookup(name) {
            if selected.is_some() {
                return Err(invalid(
                    name,
                    "Choose exactly one native Cohere input collection.",
                ));
            }
            selected = Some((value, name));
        }
    }
    let Some((col, name)) = selected else {
        return Err(invalid(
            "texts",
            "Use between 1 and 96 native Cohere inputs.",
        ));
    };
    if col.kind() != Kind::Array || col.is_empty() || col.len() > 96 {
        return Err(invalid(
            "texts",
            "Use between 1 and 96 native Cohere inputs.",
        ));
    }
    Ok((col, name))
}

fn estimate_cohere_collection(
    selected: &Value,
    kind: &str,
) -> Result<(usize, i64), OperationError> {
    let elems = selected.elements();
    let mut estimate = 1i64;
    let mut image_bytes = 0usize;
    for item in &elems {
        match kind {
            "texts" => {
                if item.kind() != Kind::String {
                    return Err(invalid("texts", "Native text inputs must be strings."));
                }
                estimate += heuristic_bytes_tokens(string_val(item).len());
            }
            "images" => {
                image_bytes += cohere_image(item)?;
                estimate += MEDIA_TOKENS;
            }
            _ => {
                let content = member(item, "content");
                if item.kind() != Kind::Object
                    || content.kind() != Kind::Array
                    || content.is_empty()
                {
                    return Err(invalid(
                        "inputs",
                        "Each native multimodal input requires ordered content.",
                    ));
                }
                for part in content.elements() {
                    match string_val(&member(&part, "type")).as_str() {
                        "text" => {
                            let t = member(&part, "text");
                            if t.kind() != Kind::String {
                                return Err(invalid(
                                    "inputs",
                                    "Native text content requires a string.",
                                ));
                            }
                            estimate += heuristic_bytes_tokens(string_val(&t).len());
                        }
                        "image_url" => {
                            let url = member(&member(&part, "image_url"), "url");
                            image_bytes += cohere_image(&url)?;
                            estimate += MEDIA_TOKENS;
                        }
                        _ => {
                            return Err(invalid(
                                "inputs",
                                "Native content must be text or an original image URL part.",
                            ));
                        }
                    }
                }
            }
        }
    }
    if image_bytes > (20 << 20) {
        return Err(invalid(
            "images",
            "Native Cohere image inputs exceed the combined 20 MiB bound.",
        ));
    }
    Ok((elems.len(), estimate))
}
