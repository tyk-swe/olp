use std::collections::HashSet;

use serde_json::{Map, Value};

use crate::scim::document::{Document, ScimError, canonical_attribute_name};
use crate::scim::filter::PatchPath;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PatchOpKind {
    Add,
    Remove,
    Replace,
}

pub fn check_mutable(parts: &[String], is_group: bool) -> Result<(), ScimError> {
    let Some(first) = parts.first() else {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "An attribute path is required.",
        ));
    };
    match first.as_str() {
        "id" | "meta" | "password" => Err(ScimError::fail(
            400,
            "mutability",
            "This attribute is not writable.",
        )),
        "roles" if !is_group => Err(ScimError::fail(
            400,
            "mutability",
            "This attribute is not writable.",
        )),
        "groups" if !is_group => Err(ScimError::fail(
            400,
            "mutability",
            "User groups are managed through Group membership.",
        )),
        _ => Ok(()),
    }
}

pub fn parent_field_mut<'a>(
    doc: &'a mut Document,
    parts: &[String],
    create: bool,
) -> Result<(&'a mut Document, String), ScimError> {
    let Some((last, prefix)) = parts.split_last() else {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "An attribute path is required.",
        ));
    };
    let mut current = doc;
    for key in prefix {
        if !current.get(key).is_some_and(Value::is_object) {
            if !create {
                return Err(ScimError::fail(
                    400,
                    "noTarget",
                    "The attribute is not assigned.",
                ));
            }
            current.insert(key.clone(), Value::Object(Map::new()));
        }
        let Some(Value::Object(next)) = current.get_mut(key) else {
            return Err(ScimError::fail(
                400,
                "noTarget",
                "The attribute is not assigned.",
            ));
        };
        current = next;
    }
    Ok((current, last.clone()))
}

pub fn read_filtered_items<'a>(
    doc: &'a Document,
    parts: &[String],
) -> Result<&'a [Value], ScimError> {
    let Some((last, prefix)) = parts.split_last() else {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "An attribute path is required.",
        ));
    };
    let mut current = doc;
    for key in prefix {
        let Some(Value::Object(next)) = current.get(key) else {
            return Err(ScimError::fail(
                400,
                "noTarget",
                "The attribute is not assigned.",
            ));
        };
        current = next;
    }
    current
        .get(last)
        .and_then(Value::as_array)
        .map(Vec::as_slice)
        .ok_or_else(|| ScimError::fail(400, "noTarget", "The filtered attribute has no values."))
}

pub fn change(
    doc: &mut Document,
    parts: &[String],
    kind: PatchOpKind,
    value: &Value,
    is_group: bool,
) -> Result<(), ScimError> {
    check_mutable(parts, is_group)?;
    if parts.len() > 1
        && let Some(Value::Array(values)) = doc.get_mut(&parts[0])
    {
        return change_slice_subattribute(values, &parts[1..], kind, value);
    }
    let (parent, key) = parent_field_mut(doc, parts, kind != PatchOpKind::Remove)?;
    match kind {
        PatchOpKind::Remove => {
            if parent.remove(&key).is_none() {
                return Err(ScimError::fail(
                    400,
                    "noTarget",
                    "The attribute is not assigned.",
                ));
            }
            Ok(())
        }
        PatchOpKind::Add => {
            add_field(parent, &key, value);
            Ok(())
        }
        PatchOpKind::Replace => {
            parent.insert(key, value.clone());
            Ok(())
        }
    }
}

fn change_slice_subattribute(
    values: &mut [Value],
    sub_parts: &[String],
    kind: PatchOpKind,
    value: &Value,
) -> Result<(), ScimError> {
    let mut changed = false;
    for raw in values {
        let Some(object) = raw.as_object_mut() else {
            return Err(ScimError::fail(
                400,
                "invalidPath",
                "A subattribute requires a complex value.",
            ));
        };
        match change(object, sub_parts, kind, value, true) {
            Ok(()) => changed = true,
            Err(err) if err.scim_type == "noTarget" => {}
            Err(err) => return Err(err),
        }
    }
    if !changed {
        return Err(ScimError::fail(
            400,
            "noTarget",
            "The attribute is not assigned.",
        ));
    }
    Ok(())
}

fn add_field(parent: &mut Document, key: &str, value: &Value) {
    if let Some(Value::Array(old)) = parent.get(key) {
        let merged = merge_slice_add(old, key, value);
        parent.insert(key.to_owned(), Value::Array(merged));
        return;
    }
    if let Some(Value::Object(old)) = parent.get_mut(key)
        && let Some(fields) = value.as_object()
    {
        for (k, v) in fields {
            old.insert(k.clone(), v.clone());
        }
        return;
    }
    if key == "emails" && value.is_object() {
        parent.insert(key.to_owned(), Value::Array(vec![value.clone()]));
        return;
    }
    parent.insert(key.to_owned(), value.clone());
}

fn merge_slice_add(old: &[Value], key: &str, value: &Value) -> Vec<Value> {
    let mut out = old.to_vec();
    if key == "emails" && has_primary(value) {
        clear_primary(&mut out);
    }
    let candidates: Vec<&Value> = match value {
        Value::Array(items) => items.iter().collect(),
        other => vec![other],
    };
    for candidate in candidates {
        if !merge_slice_entry(&mut out, candidate) {
            out.push(candidate.clone());
        }
    }
    out
}

fn merge_slice_entry(entries: &mut [Value], candidate: &Value) -> bool {
    for existing in entries {
        if existing == candidate {
            return true;
        }
        if let (Some(a), Some(b)) = (existing.as_object_mut(), candidate.as_object())
            && let (Some(av), Some(bv)) = (a.get("value"), b.get("value"))
            && !av.is_null()
            && value_string_key(av) == value_string_key(bv)
        {
            for (k, v) in b {
                a.insert(k.clone(), v.clone());
            }
            return true;
        }
    }
    false
}

fn value_string_key(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

fn has_primary(value: &Value) -> bool {
    match value {
        Value::Object(map) => map.get("primary").and_then(Value::as_bool) == Some(true),
        Value::Array(items) => items.iter().any(has_primary),
        _ => false,
    }
}

fn clear_primary(values: &mut [Value]) {
    for item in values {
        if let Some(obj) = item.as_object_mut()
            && obj.contains_key("primary")
        {
            obj.insert("primary".to_owned(), Value::Bool(false));
        }
    }
}

fn should_clear_filtered_primary(
    kind: PatchOpKind,
    parts: &[String],
    parsed: &PatchPath,
    value: Option<&Value>,
) -> bool {
    if kind == PatchOpKind::Remove || parts.last().map(String::as_str) != Some("emails") {
        return false;
    }
    if let Some(sub) = &parsed.sub_attribute {
        return sub.eq_ignore_ascii_case("primary") && value.and_then(Value::as_bool) == Some(true);
    }
    value.is_some_and(has_primary)
}

pub fn apply_filtered_indices(
    result: &mut Document,
    parts: &[String],
    parsed: &PatchPath,
    kind: PatchOpKind,
    value: Option<&Value>,
    indices: &[usize],
) -> Result<(), ScimError> {
    if indices.is_empty() {
        return Err(ScimError::fail(
            400,
            "noTarget",
            "No value matches the PATCH filter.",
        ));
    }
    let (parent, key) = parent_field_mut(result, parts, false)?;
    let Some(Value::Array(mut items)) = parent.remove(&key) else {
        return Err(ScimError::fail(
            400,
            "noTarget",
            "The filtered attribute has no values.",
        ));
    };
    if should_clear_filtered_primary(kind, parts, parsed, value) {
        clear_primary(&mut items);
    }
    let selected: HashSet<usize> = indices.iter().copied().collect();
    let mut out = Vec::with_capacity(items.len());
    for (idx, item) in items.into_iter().enumerate() {
        if !selected.contains(&idx) {
            out.push(item);
            continue;
        }
        let replacements = patch_filtered_item(
            item,
            parsed.sub_attribute.as_deref(),
            kind,
            value.unwrap_or(&Value::Null),
        )?;
        out.extend(replacements);
    }
    parent.insert(key, Value::Array(out));
    Ok(())
}

fn patch_filtered_item(
    mut item: Value,
    sub_attribute: Option<&str>,
    kind: PatchOpKind,
    value: &Value,
) -> Result<Vec<Value>, ScimError> {
    if let Some(sub) = sub_attribute {
        let Some(object) = item.as_object_mut() else {
            return Err(ScimError::fail(
                400,
                "invalidPath",
                "A subattribute requires a complex value.",
            ));
        };
        let parts = vec![canonical_attribute_name(sub)];
        change(object, &parts, kind, value, true)?;
        return Ok(vec![item]);
    }
    if kind == PatchOpKind::Remove {
        return Ok(Vec::new());
    }
    if kind == PatchOpKind::Add
        && let (Some(object), Some(fields)) = (item.as_object_mut(), value.as_object())
    {
        for (k, v) in fields {
            object.insert(k.clone(), v.clone());
        }
        return Ok(vec![item]);
    }
    if let Some(values) = value.as_array() {
        return Ok(values.clone());
    }
    Ok(vec![value.clone()])
}
