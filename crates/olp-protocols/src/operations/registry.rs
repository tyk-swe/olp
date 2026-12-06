use std::sync::{Arc, OnceLock};

use olp_domain::oif::{
    Change, Document, Identity, Kind, OifResult, Origin, Provenance, Request, apply,
};

use super::value::{error, invalid, member, model_changes, violation};
use super::{
    Dialect, Mapping, OperationError, OperationView, REVISION, Registry, classification, decision,
    embeddings, ocr, rerank, search, tokenization,
};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Policy {
    pub transformed_unary: bool,
    pub cache_eligible: bool,
    pub bounded_work: bool,
}

pub const fn policy_for(operation: &str) -> Policy {
    match operation.as_bytes() {
        b"decision" | b"ocr" => Policy {
            transformed_unary: true,
            cache_eligible: false,
            bounded_work: false,
        },
        b"search" => Policy {
            transformed_unary: true,
            cache_eligible: false,
            bounded_work: true,
        },
        _ => Policy {
            transformed_unary: false,
            cache_eligible: true,
            bounded_work: true,
        },
    }
}

fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

fn build_builtins() -> Result<Registry, OperationError> {
    let mut dialects = Vec::new();
    dialects.extend(embeddings::definitions());
    dialects.extend(rerank::definitions());
    dialects.extend(classification::definitions());
    dialects.extend(tokenization::definitions());
    dialects.extend(decision::definitions());
    dialects.extend(ocr::definitions());
    dialects.extend(search::definitions());

    let mut all_mappings = builtin_mappings();
    all_mappings.extend(decision::mappings());
    all_mappings.extend(search::mappings());
    all_mappings.extend(ocr::mappings());

    Registry::new(dialects, all_mappings)
}

static CATALOG: OnceLock<Result<Registry, OperationError>> = OnceLock::new();

pub fn validate() -> Result<(), String> {
    match CATALOG.get_or_init(build_builtins) {
        Ok(_) => Ok(()),
        Err(err) => Err(err.to_string()),
    }
}

pub fn catalog() -> &'static Registry {
    static EMPTY: OnceLock<Registry> = OnceLock::new();
    match CATALOG.get_or_init(build_builtins) {
        Ok(reg) => reg,
        Err(_) => EMPTY.get_or_init(Registry::default),
    }
}

pub fn lookup(id: &str) -> Option<Dialect> {
    catalog().lookup(id, REVISION)
}

fn builtin_mappings() -> Vec<Mapping> {
    vec![
        Mapping {
            source: identity("openai-embeddings"),
            target: identity("voyage-embeddings"),
            lower: Arc::new(lower_embedding),
            validate_effective: Some(Arc::new(validate_embedding_mapping)),
            project: Arc::new(project_embedding),
            evidence: "qualified-openai-voyage-float-embedding/1".to_owned(),
        },
        Mapping {
            source: identity("rerank"),
            target: identity("voyage-rerank"),
            lower: Arc::new(lower_rerank),
            validate_effective: None,
            project: Arc::new(project_rerank),
            evidence: "qualified-rerank-voyage-selection/1".to_owned(),
        },
    ]
}

fn mapping_change(ptr: &str, value: &str) -> Change {
    Change::set(
        ptr,
        value,
        Origin::QualifiedMapping,
        "registered equivalent native control",
    )
}

fn remove_change(ptr: &str) -> Change {
    Change::remove(
        ptr,
        Origin::QualifiedMapping,
        "registered native control location mapping",
    )
}

fn lower_embedding(
    request: &Request,
    _view: &OperationView,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let root = request.document().root();
    let mut changes = vec![mapping_change("/truncation", "false")];
    if root.lookup("encoding_format").is_none() {
        changes.push(mapping_change("/encoding_format", "null"));
    }
    for m in root.members() {
        match m.name.as_str() {
            "model" | "input" => {}
            "dimensions" => {
                changes.push(remove_change("/dimensions"));
                changes.push(mapping_change("/output_dimension", m.value.raw()));
            }
            "encoding_format" => {
                if m.value.raw() == "\"float\"" {
                    changes.push(mapping_change("/encoding_format", "null"));
                }
            }
            _ => {
                return Err(invalid(
                    "/request",
                    "A source control has no qualified target mapping.",
                ));
            }
        }
    }
    let input = member(&root, "input");
    if input.kind() != Kind::String {
        if input.kind() != Kind::Array {
            return Err(invalid(
                "/input",
                "This mapping requires native text inputs.",
            ));
        }
        for elem in input.elements() {
            if elem.kind() != Kind::String {
                return Err(invalid(
                    "/input",
                    "Token IDs belong to a different tokenizer contract.",
                ));
            }
        }
    }
    let doc = apply(request.document(), &changes)?;
    Ok((doc, Vec::new()))
}

fn project_embedding(
    _request: &Request,
    result: &OifResult,
    _view: &OperationView,
    route: &str,
) -> Result<Document, OperationError> {
    let doc = result.source();
    let mut changes = model_changes(doc, route)?;
    let usage = member(&doc.root(), "usage");
    let total = member(&usage, "total_tokens");
    if usage.kind() == Kind::Object
        && total.kind() == Kind::Number
        && usage.lookup("prompt_tokens").is_none()
    {
        changes.push(mapping_change("/usage/prompt_tokens", total.raw()));
    }
    Ok(apply(doc, &changes)?)
}

fn lower_rerank(
    request: &Request,
    _view: &OperationView,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let root = request.document().root();
    let mut changes = Vec::new();
    for m in root.members() {
        match m.name.as_str() {
            "model" | "query" | "documents" | "return_documents" | "truncation" => {}
            "top_n" => {
                changes.push(remove_change("/top_n"));
                changes.push(mapping_change("/top_k", m.value.raw()));
            }
            _ => {
                return Err(invalid(
                    "/request",
                    "A source control has no qualified target rerank mapping.",
                ));
            }
        }
    }
    for (i, doc) in member(&root, "documents").elements().iter().enumerate() {
        if doc.kind() != Kind::String {
            return Err(invalid(
                format!("/documents/{i}"),
                "The target mapping cannot preserve structured document identity.",
            ));
        }
    }
    let doc = apply(request.document(), &changes)?;
    Ok((doc, Vec::new()))
}

fn project_rerank(
    _request: &Request,
    result: &OifResult,
    _view: &OperationView,
    route: &str,
) -> Result<Document, OperationError> {
    let doc = result.source();
    let Some(data) = doc.root().lookup("data") else {
        return Err(violation(
            "/data",
            "The target result omitted native ranking data.",
        ));
    };
    if doc.root().lookup("results").is_some() {
        return Err(violation(
            "/results",
            "Native result collides with the projected result location.",
        ));
    }
    let mut changes = model_changes(doc, route)?;
    changes.push(remove_change("/data"));
    changes.push(mapping_change("/results", data.raw()));
    Ok(apply(doc, &changes)?)
}

fn validate_embedding_mapping(
    _request: &Request,
    effective: &Request,
) -> Result<(), OperationError> {
    let root = effective.document().root();
    let dtype = member(&root, "output_dtype");
    let task = member(&root, "input_type");
    if (dtype.kind() != Kind::Absent && dtype.raw() != "\"float\"")
        || (task.kind() != Kind::Absent && task.kind() != Kind::Null)
    {
        return Err(error(
            "target_capability",
            "/defaults",
            "embedding_contract",
            "The target defaults change vector dtype or input task outside this qualified mapping.",
        ));
    }
    Ok(())
}
