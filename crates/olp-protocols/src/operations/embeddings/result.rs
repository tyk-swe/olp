use std::collections::HashSet;

use olp_domain::oif::{Change, Document, Kind, OifResult, Origin, Request, Value};
use serde_json::json;

use crate::operations::value::{
    decode_strict_base64_len, error, int_val, is_number, member, optional, position_val, raw_json,
    raw_json_string, string_val, uint_val, violation,
};
use crate::operations::{OperationError, Usage};

use super::requests::lift_request;
use super::{EmbeddingRequest, EmbeddingResult, Format, Vector};

pub(crate) fn lift_result(
    source: &Request,
    result: &OifResult,
    id: &str,
) -> Result<EmbeddingResult, OperationError> {
    let request = lift_request(source, id)?;
    let (values, indexed, usage) =
        extract_embedding_result(source, &result.source().root(), &request, id)?;
    if request.format.layout != "native-typed" && values.len() != request.inputs {
        return Err(violation("/", "input_vector_correspondence"));
    }
    let mut seen = HashSet::with_capacity(values.len());
    for (position, mut value) in values.into_iter().enumerate() {
        let mut index = position;
        if indexed {
            let Some(n) = position_val(&member(&value, "index")) else {
                return Err(violation("/data/index", "input_identity"));
            };
            if n >= request.inputs || !seen.insert(n) {
                return Err(violation("/data/index", "input_identity"));
            }
            index = n;
            value = member(&value, "embedding");
        }
        let mut format = request.format.clone();
        if id == "gemini-batch-embeddings"
            && let Some(entry) = member(&source.document().root(), "requests").elem(index)
        {
            let dim = member(&entry, "outputDimensionality");
            if !optional(&dim)
                && let Some(d) = int_val(&dim)
            {
                format.logical_dimensions = d;
                format.dimensions_known = true;
            }
        }
        let _ = validate_vector(&value, format, index)?;
    }
    Ok(EmbeddingResult {
        source: result.clone(),
        usage,
    })
}

fn extract_embedding_result(
    source: &Request,
    root: &Value,
    request: &EmbeddingRequest,
    id: &str,
) -> Result<(Vec<Value>, bool, Option<Usage>), OperationError> {
    match id {
        "openai-embeddings" | "voyage-embeddings" => {
            let data = member(root, "data");
            if data.kind() != Kind::Array {
                return Err(violation("/data", "embedding_collection"));
            }
            let usage = match root.lookup("usage") {
                Some(raw) => Some(token_usage(&raw, id == "voyage-embeddings")?),
                None => None,
            };
            Ok((data.elements(), true, usage))
        }
        "gemini-embeddings" => {
            let usage = gemini_usage(root)?;
            Ok((
                vec![member(&member(root, "embedding"), "values")],
                false,
                usage,
            ))
        }
        "gemini-batch-embeddings" => {
            let values = member(root, "embeddings")
                .elements()
                .iter()
                .map(|e| member(e, "values"))
                .collect();
            let usage = gemini_usage(root)?;
            Ok((values, false, usage))
        }
        "vertex-embeddings" => {
            let mut values = Vec::new();
            let mut tokens = 0i64;
            let mut observed = true;
            for prediction in member(root, "predictions").elements() {
                let embedding = member(&prediction, "embeddings");
                values.push(member(&embedding, "values"));
                match int_val(&member(&member(&embedding, "statistics"), "token_count")) {
                    Some(n) if n >= 0 => tokens += n,
                    _ => observed = false,
                }
            }
            let usage = observed.then_some(Usage {
                input_tokens: Some(tokens),
                total_tokens: Some(tokens),
                ..Usage::default()
            });
            Ok((values, false, usage))
        }
        "bedrock-embeddings" => extract_bedrock_result(source, root, request),
        _ => {
            if root.kind() != Kind::Array {
                return Err(violation("/", "native_vector_batch"));
            }
            Ok((root.elements(), false, None))
        }
    }
}

fn extract_bedrock_result(
    source: &Request,
    root: &Value,
    request: &EmbeddingRequest,
) -> Result<(Vec<Value>, bool, Option<Usage>), OperationError> {
    let values = if request.format.layout == "native-typed" {
        let by_type = member(root, "embeddingsByType");
        if by_type.kind() != Kind::Object {
            return Err(violation("/embeddingsByType", "native_dtype_map"));
        }
        let requested = member(&source.document().root(), "embeddingTypes");
        if by_type.len() != requested.len() {
            return Err(violation("/embeddingsByType", "requested_native_dtypes"));
        }
        for kind in requested.elements() {
            if by_type.lookup(&string_val(&kind)).is_none() {
                return Err(violation("/embeddingsByType", "requested_native_dtypes"));
            }
        }
        for entry in by_type.members() {
            let mut format = request.format.clone();
            match entry.name.as_str() {
                "float" => {
                    "dense".clone_into(&mut format.layout);
                    "float32".clone_into(&mut format.dtype);
                    format.bits_per_dimension = 32;
                }
                "binary" => {
                    "binary".clone_into(&mut format.layout);
                    "binary".clone_into(&mut format.dtype);
                    format.bits_per_dimension = 1;
                }
                _ => return Err(violation("/embeddingsByType", "native_dtype_map")),
            }
            let _ = validate_vector(&entry.value, format, 0)?;
        }
        Vec::new()
    } else {
        vec![member(root, "embedding")]
    };
    let usage = match root.lookup("inputTextTokenCount") {
        Some(token) => {
            let Some(n) = int_val(&token).filter(|&n| n >= 0) else {
                return Err(violation("/inputTextTokenCount", "token_usage"));
            };
            Some(Usage {
                input_tokens: Some(n),
                total_tokens: Some(n),
                ..Usage::default()
            })
        }
        None => None,
    };
    Ok((values, false, usage))
}

pub(crate) fn validate_vector(
    value: &Value,
    mut format: Format,
    index: usize,
) -> Result<Vector, OperationError> {
    let mut stored_bytes = 0usize;
    let stored_elements: usize;
    if format.encoding == "base64" {
        if value.kind() != Kind::String {
            return Err(violation("/embedding", "base64_storage"));
        }
        let Some(length) = decode_strict_base64_len(&string_val(value)).filter(|&n| n >= 1) else {
            return Err(violation("/embedding", "base64_storage"));
        };
        stored_bytes = length;
        let width = if format.dtype == "float32" { 4 } else { 1 };
        if !stored_bytes.is_multiple_of(width) {
            return Err(violation("/embedding", "dtype_byte_width"));
        }
        stored_elements = stored_bytes / width;
    } else {
        if value.kind() != Kind::Array {
            return Err(violation("/embedding", "native_vector_storage"));
        }
        let elems = value.elements();
        stored_elements = elems.len();
        if format.layout == "sparse" {
            for entry in &elems {
                if uint_val(&member(entry, "index")).is_none()
                    || !is_number(&member(entry, "value"))
                {
                    return Err(violation("/embedding", "sparse_coordinate"));
                }
            }
            return Ok(Vector {
                input_index: index,
                source: value.clone(),
                format,
                stored_elements,
                stored_bytes,
                token_vectors: 0,
            });
        }
        if format.layout == "multivector" {
            let token_vectors = elems.len();
            let mut width = 0usize;
            for token in &elems {
                let mut dense = format.clone();
                "dense".clone_into(&mut dense.layout);
                let part = validate_vector(token, dense, index)?;
                if width != 0 && width != part.stored_elements {
                    return Err(violation("/embedding", "token_vector_dimensions"));
                }
                width = part.stored_elements;
            }
            if width > 0 {
                format.logical_dimensions = i64::try_from(width).unwrap_or(0);
                format.dimensions_known = true;
            }
            return Ok(Vector {
                input_index: index,
                source: value.clone(),
                format,
                stored_elements,
                stored_bytes,
                token_vectors,
            });
        }
        if stored_elements == 0 {
            return Err(violation("/embedding", "nonempty_vector"));
        }
        validate_dense_elements(&elems, &format.dtype)?;
    }
    let mut logical = i64::try_from(stored_elements).unwrap_or(0);
    if format.layout == "packed-binary" {
        logical *= 8;
    }
    if format.dimensions_known && logical != format.logical_dimensions {
        return Err(violation("/embedding", "logical_storage_shape"));
    }
    format.logical_dimensions = logical;
    format.dimensions_known = true;
    Ok(Vector {
        input_index: index,
        source: value.clone(),
        format,
        stored_elements,
        stored_bytes,
        token_vectors: 0,
    })
}

fn validate_dense_elements(elems: &[Value], dtype: &str) -> Result<(), OperationError> {
    for element in elems {
        if dtype == "float32" || dtype == "float" {
            if !is_number(element) {
                return Err(violation("/embedding", "native_numeric_value"));
            }
            continue;
        }
        let Some(n) = int_val(element) else {
            return Err(violation("/embedding", "native_integer_dtype"));
        };
        let valid = match dtype {
            "int8" => (-128..=127).contains(&n),
            "uint8" => (0..=255).contains(&n),
            "binary" => n == 0 || n == 1,
            _ => true,
        };
        if !valid {
            return Err(violation("/embedding", "native_integer_dtype"));
        }
    }
    Ok(())
}

fn gemini_usage(root: &Value) -> Result<Option<Usage>, OperationError> {
    let metadata = member(root, "usageMetadata");
    if optional(&metadata) {
        return Ok(None);
    }
    if metadata.kind() != Kind::Object {
        return Err(violation("/usageMetadata", "native_usage"));
    }
    let token = member(&metadata, "promptTokenCount");
    if optional(&token) {
        return Ok(None);
    }
    let Some(n) = int_val(&token).filter(|&n| n >= 0) else {
        return Err(violation("/usageMetadata/promptTokenCount", "native_usage"));
    };
    Ok(Some(Usage {
        input_tokens: Some(n),
        total_tokens: Some(n),
        ..Usage::default()
    }))
}

fn token_usage(value: &Value, total_is_input: bool) -> Result<Usage, OperationError> {
    if value.kind() != Kind::Object {
        return Err(violation("/usage", "native_usage"));
    }
    let name = if total_is_input {
        "total_tokens"
    } else {
        "prompt_tokens"
    };
    let Some(n) = int_val(&member(value, name)).filter(|&n| n >= 0) else {
        return Err(violation("/usage", "native_usage"));
    };
    let Some(total) = int_val(&member(value, "total_tokens")).filter(|&t| t >= n) else {
        return Err(violation("/usage", "native_usage"));
    };
    Ok(Usage {
        input_tokens: Some(n),
        total_tokens: Some(total),
        ..Usage::default()
    })
}

pub(crate) fn google_models(doc: &Document, model: &str) -> Vec<Change> {
    let normalized = format!("models/{}", model.strip_prefix("models/").unwrap_or(model));
    let encoded = raw_json_string(&normalized);
    let mut changes = Vec::new();
    let root = doc.root();
    if root.lookup("model").is_some() {
        changes.push(Change::set(
            "/model",
            encoded.clone(),
            Origin::IdentityBinding,
            "published native model binding",
        ));
    }
    for (index, req) in member(&root, "requests").elements().iter().enumerate() {
        if req.lookup("model").is_some() {
            changes.push(Change::set(
                format!("/requests/{index}/model"),
                encoded.clone(),
                Origin::IdentityBinding,
                "published native model binding",
            ));
        }
    }
    changes
}

pub(crate) fn probe(id: &str, model: &str) -> Vec<u8> {
    let body = match id {
        "openai-embeddings" | "voyage-embeddings" => {
            json!({"model": model, "input": "embedding probe"})
        }
        "cohere-embed-v2" => json!({
            "model": model,
            "input_type": "search_document",
            "texts": ["embedding probe"],
            "embedding_types": ["float"],
        }),
        "gemini-embeddings" => json!({"content": {"parts": [{"text": "embedding probe"}]}}),
        "gemini-batch-embeddings" => json!({
            "requests": [{"model": format!("models/{model}"), "content": {"parts": [{"text": "embedding probe"}]}}],
        }),
        "vertex-embeddings" => json!({"instances": [{"content": "embedding probe"}]}),
        "bedrock-embeddings" => json!({"inputText": "embedding probe"}),
        _ => json!({"inputs": "embedding probe"}),
    };
    raw_json(&body)
}

pub(crate) fn google_route(source: &Request, route: &str) -> Result<(), OperationError> {
    let root = source.document().root();
    let route_norm = route.strip_prefix("models/").unwrap_or(route);
    let check = |value: &Value| -> Result<(), OperationError> {
        if value.kind() == Kind::Absent {
            return Ok(());
        }
        let text = string_val(value);
        let norm = text.strip_prefix("models/").unwrap_or(&text);
        if value.kind() != Kind::String || norm != route_norm {
            return Err(error(
                "resource_affinity",
                "/model",
                "route_identity",
                "Nested native model identities must agree with the selected route.",
            ));
        }
        Ok(())
    };
    check(&member(&root, "model"))?;
    for entry in member(&root, "requests").elements() {
        check(&member(&entry, "model"))?;
    }
    Ok(())
}
