use olp_domain::oif::{Kind, OifResult, Request, Value};

use crate::operations::value::{
    decode_strict_base64_len, error, int_val, is_number, member, string_val, violation,
};
use crate::operations::{OperationError, Text, Usage};

use super::cohere::{cohere_defaults, cohere_format, lift_cohere_request, requested_cohere_types};
use super::result::validate_vector;
use super::{EmbeddingResult, Format, Vector};

fn cohere_base64_vector(
    value: &Value,
    format: Format,
    index: usize,
) -> Result<Vector, OperationError> {
    if value.kind() != Kind::String {
        return Err(violation("/embeddings/base64", "base64_storage"));
    }
    let Some(length) = decode_strict_base64_len(&string_val(value)).filter(|&n| n >= 1) else {
        return Err(violation("/embeddings/base64", "base64_storage"));
    };
    Ok(Vector {
        input_index: index,
        source: value.clone(),
        format,
        stored_elements: 0,
        stored_bytes: length,
        token_vectors: 0,
    })
}

pub(crate) fn lift_cohere_result(
    source: &Request,
    result: &OifResult,
) -> Result<EmbeddingResult, OperationError> {
    let request = lift_cohere_request(source)?;
    let root = result.source().root();
    let by_type = member(&root, "embeddings");
    if root.kind() != Kind::Object || by_type.kind() != Kind::Object {
        return Err(violation("/embeddings", "native_dtype_map"));
    }
    if let Some(echoed) = root.lookup("texts")
        && echoed.kind() != Kind::Null
    {
        if echoed.kind() != Kind::Array {
            return Err(violation("/texts", "native_text_echo"));
        }
        let original = member(&source.document().root(), "texts");
        if original.kind() == Kind::Array {
            let orig_elems = original.elements();
            let echo_elems = echoed.elements();
            if echo_elems.len() != orig_elems.len() {
                return Err(violation("/texts", "input_text_correspondence"));
            }
            for (text, orig) in echo_elems.iter().zip(orig_elems.iter()) {
                if text.kind() != Kind::String || string_val(text) != string_val(orig) {
                    return Err(violation("/texts", "input_text_correspondence"));
                }
            }
        }
    }
    let types = requested_cohere_types(&member(&source.document().root(), "embedding_types"))?;
    let mut common_dimensions = 0i64;
    for kind in &types {
        let values = member(&by_type, kind);
        if values.kind() != Kind::Array || values.len() != request.inputs {
            return Err(violation(
                format!("/embeddings/{kind}"),
                "input_vector_correspondence",
            ));
        }
        let mut format = cohere_format(kind);
        format.logical_dimensions = request.format.logical_dimensions;
        format.dimensions_known = request.format.dimensions_known;
        for (index, value) in values.elements().iter().enumerate() {
            let vector = if kind == "base64" {
                cohere_base64_vector(value, format.clone(), index)?
            } else {
                validate_vector(value, format.clone(), index)?
            };
            if vector.format.dimensions_known {
                if common_dimensions != 0 && common_dimensions != vector.format.logical_dimensions {
                    return Err(violation(
                        format!("/embeddings/{kind}"),
                        "native_dtype_dimensions",
                    ));
                }
                common_dimensions = vector.format.logical_dimensions;
            }
        }
    }
    let usage = cohere_billed_usage(&root)?;
    Ok(EmbeddingResult {
        source: result.clone(),
        usage,
    })
}

fn cohere_billed_usage(root: &Value) -> Result<Option<Usage>, OperationError> {
    let billed = member(&member(root, "meta"), "billed_units");
    if billed.kind() != Kind::Object {
        return Ok(None);
    }
    let mut usage: Option<Usage> = None;
    let tokens = member(&billed, "input_tokens");
    if !matches!(tokens.kind(), Kind::Absent | Kind::Null) {
        let Some(n) = int_val(&tokens).filter(|&n| n >= 0) else {
            return Err(violation("/meta/billed_units/input_tokens", "native_usage"));
        };
        usage = Some(Usage {
            input_tokens: Some(n),
            total_tokens: Some(n),
            ..Usage::default()
        });
    }
    let images = member(&billed, "images");
    if !matches!(images.kind(), Kind::Absent | Kind::Null) {
        if !is_number(&images) || images.raw().starts_with('-') {
            return Err(violation("/meta/billed_units/images", "native_usage"));
        }
        let u = usage.get_or_insert_with(Usage::default);
        u.media_units = Some(images.raw().to_owned());
    }
    Ok(usage)
}

pub(crate) fn cohere_input_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let root = request.document().root();
    let defs = cohere_defaults();
    for field in root.members() {
        let known = matches!(field.name.as_str(), "model" | "texts" | "images" | "inputs")
            || defs.contains_key(&field.name);
        if !known {
            return Err(error(
                "policy_conflict",
                "/native_extension",
                "input_policy_coverage",
                "The text policy cannot inspect an unknown native Cohere embedding control.",
            ));
        }
    }
    if member(&root, "images").kind() != Kind::Absent {
        return Err(error(
            "policy_conflict",
            "/images",
            "media_policy_coverage",
            "The text policy cannot inspect native image bytes.",
        ));
    }
    let mut out = Vec::new();
    for (index, value) in member(&root, "texts").elements().iter().enumerate() {
        out.push(Text {
            pointer: format!("/texts/{index}"),
            value: string_val(value),
        });
    }
    for (i, item) in member(&root, "inputs").elements().iter().enumerate() {
        for field in item.members() {
            if field.name != "content" {
                return Err(error(
                    "policy_conflict",
                    format!("/inputs/{i}"),
                    "input_policy_coverage",
                    "The text policy cannot inspect an unknown native Cohere input member.",
                ));
            }
        }
        for (j, part) in member(item, "content").elements().iter().enumerate() {
            if string_val(&member(part, "type")) == "image_url" {
                return Err(error(
                    "policy_conflict",
                    "/inputs",
                    "media_policy_coverage",
                    "The text policy cannot inspect native image bytes.",
                ));
            }
            for field in part.members() {
                if !matches!(field.name.as_str(), "type" | "text") {
                    return Err(error(
                        "policy_conflict",
                        format!("/inputs/{i}/content/{j}"),
                        "input_policy_coverage",
                        "The text policy cannot inspect an unknown native Cohere text part member.",
                    ));
                }
            }
            out.push(Text {
                pointer: format!("/inputs/{i}/content/{j}/text"),
                value: string_val(&member(part, "text")),
            });
        }
    }
    Ok(out)
}
