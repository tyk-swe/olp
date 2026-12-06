use olp_domain::oif::{Kind, OifResult, Request, Value, pointer};

use crate::operations::value::{error, member, string_val};
use crate::operations::{OperationError, Text};

use super::moderation_request;
use super::predict::{predict_request, scoring_request};

fn policy_conflict(path: &str) -> OperationError {
    error(
        "policy_conflict",
        path,
        "native_text_coverage",
        "The policy cannot inspect this native input scope.",
    )
}

fn known(root: &Value, names: &[&str]) -> Result<(), OperationError> {
    for m in root.members() {
        if !names.contains(&m.name.as_str()) {
            return Err(policy_conflict(&pointer("", &m.name)));
        }
    }
    Ok(())
}

fn collect(value: &Value, path: &str, keys: bool) -> Result<Vec<Text>, OperationError> {
    const OPAQUE: &[&str] = &[
        "encrypted_content",
        "encryptedContent",
        "data",
        "bytes",
        "file_id",
        "image_url",
    ];
    let mut texts = Vec::new();
    match value.kind() {
        Kind::String => texts.push(Text {
            pointer: path.to_owned(),
            value: string_val(value),
        }),
        Kind::Array => {
            for (i, item) in value.elements().iter().enumerate() {
                texts.extend(collect(item, &format!("{path}/{i}"), keys)?);
            }
        }
        Kind::Object => {
            for m in value.members() {
                let p = pointer(path, &m.name);
                if OPAQUE.contains(&m.name.as_str()) {
                    return Err(policy_conflict(&p));
                }
                if keys {
                    texts.push(Text {
                        pointer: p.clone(),
                        value: m.name.clone(),
                    });
                }
                texts.extend(collect(&m.value, &p, keys)?);
            }
        }
        _ => {}
    }
    Ok(texts)
}

pub(crate) fn moderation_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let view = moderation_request(request)?;
    let root = request.document().root();
    known(&root, &["model", "input"])?;
    if view.scope.kind == "joint-multimodal" {
        for item in member(&root, "input").elements() {
            if string_val(&member(&item, "type")) != "text" {
                return Err(policy_conflict("/input"));
            }
            known(&item, &["type", "text"])?;
        }
    }
    collect(&member(&root, "input"), "/input", false)
}

pub(crate) fn predict_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let _ = predict_request(request)?;
    let root = request.document().root();
    known(
        &root,
        &["inputs", "truncate", "truncation_direction", "raw_scores"],
    )?;
    collect(&member(&root, "inputs"), "/inputs", false)
}

pub(crate) fn scoring_text(request: &Request) -> Result<Vec<Text>, OperationError> {
    let _ = scoring_request(request)?;
    let root = request.document().root();
    known(&root, &["inputs", "parameters"])?;
    known(&member(&root, "inputs"), &["source_sentence", "sentences"])?;
    let params = member(&root, "parameters");
    known(
        &params,
        &["truncate", "truncation_direction", "prompt_name"],
    )?;
    if let Some(prompt) = params.lookup("prompt_name")
        && prompt.kind() != Kind::Null
    {
        return Err(policy_conflict("/parameters/prompt_name"));
    }
    collect(&root, "", false)
}

pub(crate) fn output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    collect(&result.source().root(), "", true)
}
