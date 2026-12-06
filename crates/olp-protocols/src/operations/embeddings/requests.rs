use olp_domain::oif::{Kind, Request, Value};

use crate::operations::tokenization::heuristic_bytes_tokens;
use crate::operations::value::{error, int_val, invalid, member, optional, string_val, strings};
use crate::operations::{OperationError, Text};

use super::configuration::{
    BEDROCK_EMBEDDING_TYPES, TEI_TRUNCATION_DIRECTIONS, VOYAGE_INPUT_TYPES,
};
use super::{EmbeddingRequest, Format, input_field};

fn token_ids(input: &Value) -> i64 {
    if input.kind() != Kind::Array {
        return 0;
    }
    let mut n = 0i64;
    for v in input.elements() {
        match v.kind() {
            Kind::Number => n += 1,
            Kind::Array => n += i64::try_from(v.len()).unwrap_or(0),
            _ => {}
        }
    }
    n
}

pub(crate) fn lift_request(source: &Request, id: &str) -> Result<EmbeddingRequest, OperationError> {
    let mut format = Format {
        layout: "dense".to_owned(),
        dtype: "float".to_owned(),
        encoding: "array".to_owned(),
        logical_dimensions: 0,
        dimensions_known: false,
        bits_per_dimension: 0,
    };
    if id == "voyage-embeddings" || id == "bedrock-embeddings" || id.starts_with("tei-") {
        "float32".clone_into(&mut format.dtype);
        format.bits_per_dimension = 32;
    }
    let mut r = EmbeddingRequest {
        source: source.clone(),
        dialect: id.to_owned(),
        inputs: 0,
        format,
        estimate: 1,
    };
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid(
            "request",
            "The native embedding request must be an object.",
        ));
    }
    let input = member(&root, input_field(id));
    let texts = match id {
        "openai-embeddings" | "voyage-embeddings" => {
            lift_openai_or_voyage_request(&mut r, &root, &input, id)?
        }
        "gemini-embeddings" => {
            r.inputs = 1;
            google_text(&input)?
        }
        "gemini-batch-embeddings" => lift_gemini_batch_request(&mut r, &root, &input)?,
        "vertex-embeddings" => lift_vertex_request(&mut r, &input)?,
        "bedrock-embeddings" => lift_bedrock_request(&mut r, &root, &input)?,
        _ => lift_tei_request(&mut r, &root, &input, id)?,
    };
    for t in &texts {
        r.estimate += heuristic_bytes_tokens(t.value.len());
    }
    if id == "openai-embeddings" || id.starts_with("tei-") {
        r.estimate += token_ids(&input);
    }
    apply_request_dimension(&mut r, &root, id)?;
    Ok(r)
}

fn lift_openai_or_voyage_request(
    r: &mut EmbeddingRequest,
    root: &Value,
    input: &Value,
    id: &str,
) -> Result<Vec<Text>, OperationError> {
    if member(root, "model").kind() != Kind::String {
        return Err(invalid("model", "The embedding model must be a string."));
    }
    let (inputs, texts) = strings(input, id == "openai-embeddings")?;
    r.inputs = inputs;
    if id == "voyage-embeddings" && r.inputs > 1000 {
        return Err(invalid("input", "Voyage accepts at most 1000 input texts."));
    }
    if id == "voyage-embeddings" {
        apply_voyage_controls(r, root)?;
    } else {
        for name in [
            "output_dtype",
            "output_dimension",
            "input_type",
            "truncation",
            "normalize",
        ] {
            if root.lookup(name).is_some() {
                return Err(error(
                    "target_capability",
                    format!("/{name}"),
                    "native_parameter_owner",
                    "This parameter requires its registered native embedding dialect.",
                ));
            }
        }
    }
    if let Some(encoding) = root.lookup("encoding_format") {
        let val = string_val(&encoding);
        if val == "base64" {
            "base64".clone_into(&mut r.format.encoding);
            if id == "openai-embeddings" {
                "float32".clone_into(&mut r.format.dtype);
                r.format.bits_per_dimension = 32;
            }
        } else if !((id == "voyage-embeddings" && encoding.kind() == Kind::Null)
            || (id == "openai-embeddings" && val == "float"))
        {
            return Err(invalid(
                "encoding_format",
                "This encoding format has no native representation in the selected dialect.",
            ));
        }
    }
    Ok(texts)
}

fn apply_voyage_controls(r: &mut EmbeddingRequest, root: &Value) -> Result<(), OperationError> {
    if let Some(dtype) = root.lookup("output_dtype") {
        match string_val(&dtype).as_str() {
            "float" => {}
            "int8" => {
                "int8".clone_into(&mut r.format.dtype);
                r.format.bits_per_dimension = 8;
            }
            "uint8" => {
                "uint8".clone_into(&mut r.format.dtype);
                r.format.bits_per_dimension = 8;
            }
            "binary" => {
                "int8".clone_into(&mut r.format.dtype);
                "packed-binary".clone_into(&mut r.format.layout);
                r.format.bits_per_dimension = 1;
            }
            "ubinary" => {
                "uint8".clone_into(&mut r.format.dtype);
                "packed-binary".clone_into(&mut r.format.layout);
                r.format.bits_per_dimension = 1;
            }
            _ => {
                return Err(invalid(
                    "output_dtype",
                    "The native vector dtype is not supported by this dialect.",
                ));
            }
        }
    }
    if let Some(v) = root.lookup("input_type")
        && !optional(&v)
        && !VOYAGE_INPUT_TYPES.contains(&string_val(&v).as_str())
    {
        return Err(invalid("input_type", "Use query, document or native null."));
    }
    if let Some(v) = root.lookup("truncation")
        && v.kind() != Kind::Boolean
    {
        return Err(invalid(
            "truncation",
            "Use a native boolean truncation setting.",
        ));
    }
    Ok(())
}

fn lift_gemini_batch_request(
    r: &mut EmbeddingRequest,
    root: &Value,
    input: &Value,
) -> Result<Vec<Text>, OperationError> {
    for name in ["outputDimensionality", "taskType", "title"] {
        if root.lookup(name).is_some() {
            return Err(invalid(
                name,
                "Batch controls belong to each native request member.",
            ));
        }
    }
    if input.kind() != Kind::Array || input.is_empty() || input.len() > 100 {
        return Err(invalid(
            "requests",
            "Use between 1 and 100 native embedding requests.",
        ));
    }
    let elems = input.elements();
    r.inputs = elems.len();
    let mut texts = Vec::new();
    for entry in &elems {
        let dim = member(entry, "outputDimensionality");
        if !optional(&dim) {
            let valid = int_val(&dim).is_some_and(|n| n > 0 && n <= (1 << 20));
            if !valid {
                return Err(invalid(
                    "requests/outputDimensionality",
                    "Use a bounded positive member dimension.",
                ));
            }
        }
        texts.extend(google_text(&member(entry, "content"))?);
    }
    Ok(texts)
}

fn lift_vertex_request(
    r: &mut EmbeddingRequest,
    input: &Value,
) -> Result<Vec<Text>, OperationError> {
    if input.kind() != Kind::Array || input.is_empty() {
        return Err(invalid("instances", "Use native embedding instances."));
    }
    let elems = input.elements();
    r.inputs = elems.len();
    let mut texts = Vec::with_capacity(r.inputs);
    for entry in &elems {
        let v = member(entry, "content");
        if v.kind() != Kind::String {
            return Err(invalid(
                "instances",
                "Each native instance requires content text.",
            ));
        }
        texts.push(Text {
            pointer: String::new(),
            value: string_val(&v),
        });
    }
    Ok(texts)
}

fn lift_bedrock_request(
    r: &mut EmbeddingRequest,
    root: &Value,
    input: &Value,
) -> Result<Vec<Text>, OperationError> {
    if input.kind() != Kind::String {
        return Err(invalid(
            "inputText",
            "The Titan text input must be a string.",
        ));
    }
    r.inputs = 1;
    let texts = vec![Text {
        pointer: String::new(),
        value: string_val(input),
    }];
    if let Some(types) = root.lookup("embeddingTypes") {
        if types.kind() != Kind::Array || types.is_empty() {
            return Err(invalid(
                "embeddingTypes",
                "Use native float or binary embedding types.",
            ));
        }
        let elems = types.elements();
        for v in &elems {
            if !BEDROCK_EMBEDDING_TYPES.contains(&string_val(v).as_str()) {
                return Err(invalid(
                    "embeddingTypes",
                    "The requested Titan representation is unavailable.",
                ));
            }
        }
        if elems.len() != 1 || string_val(&elems[0]) != "float" {
            "native-typed".clone_into(&mut r.format.layout);
            "native".clone_into(&mut r.format.dtype);
            r.format.bits_per_dimension = 0;
        }
    }
    Ok(texts)
}

fn lift_tei_request(
    r: &mut EmbeddingRequest,
    root: &Value,
    input: &Value,
    id: &str,
) -> Result<Vec<Text>, OperationError> {
    let (inputs, texts) = strings(input, true)?;
    r.inputs = inputs;
    if id != "tei-embeddings" && root.lookup("dimensions").is_some() {
        return Err(invalid(
            "dimensions",
            "This native operation has no dimension control.",
        ));
    }
    if id == "tei-sparse-embeddings" {
        "sparse".clone_into(&mut r.format.layout);
    }
    if id == "tei-multivector-embeddings" {
        "multivector".clone_into(&mut r.format.layout);
    }
    if let Some(v) = root.lookup("normalize") {
        if id != "tei-embeddings" {
            return Err(invalid(
                "normalize",
                "This native embedding operation has no normalization control.",
            ));
        }
        if v.kind() != Kind::Boolean {
            return Err(invalid(
                "normalize",
                "Use a native boolean normalization control.",
            ));
        }
    }
    if let Some(v) = root.lookup("truncate")
        && !optional(&v)
        && v.kind() != Kind::Boolean
    {
        return Err(invalid("truncate", "Use a boolean or native null."));
    }
    if let Some(v) = root.lookup("prompt_name")
        && !optional(&v)
        && v.kind() != Kind::String
    {
        return Err(invalid("prompt_name", "Use a prompt name or native null."));
    }
    if let Some(v) = root.lookup("truncation_direction")
        && !TEI_TRUNCATION_DIRECTIONS.contains(&string_val(&v).as_str())
    {
        return Err(invalid(
            "truncation_direction",
            "Use the native left or right direction.",
        ));
    }
    Ok(texts)
}

fn apply_request_dimension(
    r: &mut EmbeddingRequest,
    root: &Value,
    id: &str,
) -> Result<(), OperationError> {
    let dimension = match id {
        "voyage-embeddings" => member(root, "output_dimension"),
        "gemini-embeddings" => member(root, "outputDimensionality"),
        "vertex-embeddings" => member(&member(root, "parameters"), "outputDimensionality"),
        _ => member(root, "dimensions"),
    };
    if optional(&dimension) {
        return Ok(());
    }
    let Some(count) = int_val(&dimension) else {
        return Err(invalid(
            "dimensions",
            "Use a positive bounded native dimension.",
        ));
    };
    if !(1..=(1 << 20)).contains(&count) {
        return Err(invalid(
            "dimensions",
            "Use a positive bounded native dimension.",
        ));
    }
    if r.format.layout == "packed-binary" && count % 8 != 0 {
        return Err(invalid(
            "output_dimension",
            "Packed binary logical dimensions must be divisible by eight.",
        ));
    }
    r.format.logical_dimensions = count;
    r.format.dimensions_known = true;
    Ok(())
}

fn google_text(content: &Value) -> Result<Vec<Text>, OperationError> {
    let parts = member(content, "parts");
    if parts.kind() != Kind::Array || parts.is_empty() {
        return Err(invalid(
            "content",
            "Native embedding content requires parts.",
        ));
    }
    let mut out = Vec::new();
    for part in parts.elements() {
        if part.lookup("fileData").is_some() {
            return Err(error(
                "resource_affinity",
                "/content/parts/fileData",
                "owned_resource",
                "Provider resource references need an admitted ownership binding.",
            ));
        }
        if part.lookup("inlineData").is_some() {
            return Err(error(
                "target_capability",
                "/content/parts/inlineData",
                "embedding_media_contract",
                "This embedding dialect has not qualified inline media limits.",
            ));
        }
        if let Some(t) = part.lookup("text") {
            if t.kind() != Kind::String {
                return Err(invalid("content", "Text parts require native strings."));
            }
            out.push(Text {
                pointer: String::new(),
                value: string_val(&t),
            });
        }
    }
    Ok(out)
}
