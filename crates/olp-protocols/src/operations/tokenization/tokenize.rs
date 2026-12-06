use olp_domain::oif::{Kind, OifResult, Request};

use crate::operations::value::{invalid, member, parse_exact_uint, violation};
use crate::operations::{OperationError, OperationView};

use super::defaults::nullable_string;
use super::{TokenizeRequest, TokenizeResult};

pub(crate) fn tokenize_request(source: &Request) -> Result<TokenizeRequest, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request", "Use a native tokenize object."));
    }
    let inputs = member(&root, "inputs");
    let count = match inputs.kind() {
        Kind::String => 1,
        Kind::Array => {
            let elems = inputs.elements();
            if elems.is_empty() {
                return Err(invalid(
                    "inputs",
                    "A native tokenizer batch must not be empty.",
                ));
            }
            for item in &elems {
                if item.kind() != Kind::String {
                    return Err(invalid(
                        "inputs",
                        "Native tokenizer inputs must be strings.",
                    ));
                }
            }
            elems.len()
        }
        _ => return Err(invalid("inputs", "Use a string or native string batch.")),
    };
    if let Some(value) = root.lookup("add_special_tokens")
        && value.kind() != Kind::Boolean
    {
        return Err(invalid(
            "add_special_tokens",
            "Use a native boolean, or omit the control.",
        ));
    }
    if let Some(value) = root.lookup("prompt_name")
        && !nullable_string(&value)
    {
        return Err(invalid("prompt_name", "Use a native prompt name or null."));
    }
    Ok(TokenizeRequest {
        source: source.clone(),
        inputs,
        count,
    })
}

pub(crate) fn tokenize_result(
    request: &Request,
    source: &OifResult,
) -> Result<OperationView, OperationError> {
    let view = tokenize_request(request)?;
    let root = source.source().root();
    if root.kind() != Kind::Array || root.len() != view.count {
        return Err(violation("result", "tokenizer_input_scope"));
    }
    for set in root.elements() {
        if set.kind() != Kind::Array {
            return Err(violation("result", "native_token_sequence"));
        }
        for item in set.elements() {
            let token_id = member(&item, "id");
            let start_val = member(&item, "start");
            let stop_val = member(&item, "stop");
            if item.kind() != Kind::Object
                || member(&item, "text").kind() != Kind::String
                || member(&item, "special").kind() != Kind::Boolean
            {
                return Err(violation("result", "native_token_fields"));
            }
            if parse_exact_uint(&token_id, 32).is_none() {
                return Err(violation("id", "native_token_identity"));
            }
            if start_val.kind() == Kind::Null && stop_val.kind() == Kind::Null {
                continue;
            }
            let start = parse_exact_uint(&start_val, 64);
            let stop = parse_exact_uint(&stop_val, 64);
            match (start, stop) {
                (Some(s), Some(e)) if e >= s => {}
                _ => return Err(violation("start", "native_token_offsets")),
            }
        }
    }
    Ok(OperationView::TokenizeResult(TokenizeResult {
        source: source.clone(),
    }))
}
