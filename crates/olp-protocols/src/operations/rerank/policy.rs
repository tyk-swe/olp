use std::collections::BTreeMap;

use olp_domain::oif::{Kind, OifResult, Request, pointer};
use serde_json::json;

use crate::operations::value::{
    boolean_field, error, field_schema, int_val, invalid, member, nullable_boolean_field,
    positive_int, string_val,
};
use crate::operations::{Field, OperationError, Text};

pub(crate) fn defaults(id: &str) -> BTreeMap<String, Field> {
    let mut fields = BTreeMap::new();
    let boolean = || boolean_field("Use a native boolean.");
    if id == "tei-rerank" {
        const DIRECTIONS: &[&str] = &["left", "right", "Left", "Right"];
        fields.insert("raw_scores".to_owned(), boolean());
        fields.insert("return_text".to_owned(), boolean());
        fields.insert("truncate".to_owned(), nullable_boolean_field());
        fields.insert(
            "truncation_direction".to_owned(),
            field_schema(&json!({"enum": DIRECTIONS}), |v| {
                if !DIRECTIONS.contains(&string_val(v).as_str()) {
                    return Err(invalid("truncation_direction", "Use a native direction."));
                }
                Ok(())
            }),
        );
        return fields;
    }
    if id == "cohere-rerank-v2" {
        fields.insert(
            "top_n".to_owned(),
            field_schema(&json!({"type": "integer", "minimum": 1}), positive_int),
        );
        fields.insert(
            "max_tokens_per_doc".to_owned(),
            field_schema(&json!({"type": "integer", "minimum": 1}), positive_int),
        );
        fields.insert(
            "priority".to_owned(),
            field_schema(
                &json!({"type": "integer", "minimum": 0, "maximum": 999}),
                |v| match int_val(v) {
                    Some(n) if (0..=999).contains(&n) => Ok(()),
                    _ => Err(invalid(
                        "priority",
                        "Use a native priority between 0 and 999.",
                    )),
                },
            ),
        );
        return fields;
    }
    let top_name = if id == "voyage-rerank" {
        fields.insert("truncation".to_owned(), boolean());
        "top_k"
    } else {
        "top_n"
    };
    fields.insert(
        top_name.to_owned(),
        field_schema(
            &json!({"type": ["integer", "null"], "minimum": 1}),
            positive_int,
        ),
    );
    fields.insert("return_documents".to_owned(), boolean());
    fields
}

pub(crate) fn input_text(source: &Request, id: &str) -> Result<Vec<Text>, OperationError> {
    let root = source.document().root();
    let doc_field = if id == "tei-rerank" {
        "texts"
    } else {
        "documents"
    };
    let defs = defaults(id);
    for field in root.members() {
        let is_known = matches!(field.name.as_str(), "model" | "query")
            || field.name == doc_field
            || defs.contains_key(&field.name);
        if !is_known {
            return Err(error(
                "policy_conflict",
                "/native_extension",
                "input_policy_coverage",
                "The input policy cannot inspect an unknown native rank control.",
            ));
        }
    }
    let mut out = vec![Text {
        pointer: "/query".to_owned(),
        value: string_val(&member(&root, "query")),
    }];
    for (index, doc) in member(&root, doc_field).elements().iter().enumerate() {
        let path = format!("/{doc_field}/{index}");
        if doc.kind() == Kind::String {
            out.push(Text {
                pointer: path,
                value: string_val(doc),
            });
            continue;
        }
        for field in doc.members() {
            if field.value.kind() != Kind::String {
                return Err(error(
                    "policy_conflict",
                    path,
                    "input_policy_coverage",
                    "The input policy cannot inspect this native document metadata.",
                ));
            }
            out.push(Text {
                pointer: pointer(&path, &field.name),
                value: string_val(&field.value),
            });
        }
    }
    Ok(out)
}

pub(crate) fn output_text(result: &OifResult) -> Result<Vec<Text>, OperationError> {
    const KNOWN_ROOT: &[&str] = &["results", "data", "id", "model", "object", "usage", "meta"];
    let root = result.source().root();
    let (items, path) = if root.kind() == Kind::Object {
        for field in root.members() {
            if !KNOWN_ROOT.contains(&field.name.as_str()) {
                return Err(error(
                    "policy_conflict",
                    "/native_extension",
                    "output_policy_coverage",
                    "The output policy cannot inspect an unknown native rank result.",
                ));
            }
        }
        let res = member(&root, "results");
        if res.kind() == Kind::Absent {
            (member(&root, "data"), "/data")
        } else {
            (res, "/results")
        }
    } else {
        (root, "")
    };
    let mut out = Vec::new();
    for (index, item) in items.elements().iter().enumerate() {
        for field in item.members() {
            if matches!(field.name.as_str(), "index" | "score" | "relevance_score") {
                continue;
            }
            let p = format!("{path}/{index}/{}", field.name);
            match field.value.kind() {
                Kind::String => out.push(Text {
                    pointer: p,
                    value: string_val(&field.value),
                }),
                Kind::Object => {
                    for m in field.value.members() {
                        if m.value.kind() != Kind::String {
                            return Err(error(
                                "policy_conflict",
                                pointer(&p, &m.name),
                                "output_policy_coverage",
                                "The output policy cannot inspect this native document result.",
                            ));
                        }
                        out.push(Text {
                            pointer: pointer(&p, &m.name),
                            value: string_val(&m.value),
                        });
                    }
                }
                _ => {
                    return Err(error(
                        "policy_conflict",
                        p,
                        "output_policy_coverage",
                        "The output policy cannot inspect this native document result.",
                    ));
                }
            }
        }
    }
    Ok(out)
}
