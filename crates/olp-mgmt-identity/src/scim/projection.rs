use std::collections::BTreeMap;

use serde_json::{Map, Value};

use crate::scim::document::{Document, ScimError};
use crate::scim::filter::{bounded_expression, matches_core_schema, path_parts};
use crate::scim::filter_parse::parse_path;

pub fn sort_path(raw: &str, schema: &str) -> Result<Vec<String>, ScimError> {
    if !bounded_expression(raw) {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "Invalid attribute path.",
        ));
    }
    let parsed = parse_path(raw).map_err(|_| {
        ScimError::fail(400, "invalidPath", "Use an attribute or subattribute path.")
    })?;
    if parsed.value_filter.is_some() || parsed.sub_attribute.is_some() {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "Use an attribute or subattribute path.",
        ));
    }
    if !schema.is_empty() && !matches_core_schema(&parsed.attr_path, schema) {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "The attribute belongs to a different resource schema.",
        ));
    }
    Ok(path_parts(&parsed.attr_path))
}

#[derive(Debug, Default, Clone)]
struct SelectionNode {
    whole: bool,
    children: BTreeMap<String, SelectionNode>,
}

#[derive(Debug, Default, Clone)]
pub struct Projection {
    tree: Option<SelectionNode>,
    include: bool,
}

pub fn parse_projection(
    attributes: &str,
    excluded: &str,
    schema: &str,
) -> Result<Projection, ScimError> {
    if !attributes.is_empty() && !excluded.is_empty() {
        return Err(ScimError::invalid(
            "Use attributes or excludedAttributes, not both.",
        ));
    }
    if attributes.is_empty() && excluded.is_empty() {
        return Ok(Projection::default());
    }
    if attributes.len() + excluded.len() > 4096 {
        return Err(ScimError::invalid("Too many selected attributes."));
    }
    let raw = if attributes.is_empty() {
        excluded
    } else {
        attributes
    };
    let mut tree = SelectionNode::default();
    for segment in raw.split(',') {
        let parts = sort_path(segment.trim(), schema)?;
        let mut node = &mut tree;
        for part in parts {
            node = node.children.entry(part).or_default();
        }
        node.whole = true;
    }
    Ok(Projection {
        tree: Some(tree),
        include: !attributes.is_empty(),
    })
}

impl Projection {
    pub fn apply(&self, doc: &Document) -> Document {
        let Some(tree) = &self.tree else {
            return doc.clone();
        };
        let mut out = project_object(doc, tree, self.include);
        for key in ["id", "schemas", "meta"] {
            if let Some(val) = doc.get(key) {
                out.insert(key.to_owned(), val.clone());
            }
        }
        out
    }
}

fn project_object(obj: &Document, tree: &SelectionNode, include: bool) -> Document {
    let mut out = Map::with_capacity(obj.len());
    for (key, val) in obj {
        let Some(node) = tree.children.get(key) else {
            if !include {
                out.insert(key.clone(), val.clone());
            }
            continue;
        };
        if node.whole {
            if include {
                out.insert(key.clone(), val.clone());
            }
            continue;
        }
        out.insert(key.clone(), project_value(val, node, include));
    }
    out
}

fn project_value(value: &Value, tree: &SelectionNode, include: bool) -> Value {
    match value {
        Value::Object(map) => Value::Object(project_object(map, tree, include)),
        Value::Array(items) => Value::Array(
            items
                .iter()
                .map(|item| project_value(item, tree, include))
                .collect(),
        ),
        _ => value.clone(),
    }
}
