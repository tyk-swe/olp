use std::future::Future;
use std::pin::Pin;

use serde_json::Value;

use crate::scim::document::{
    Document, GROUP_SCHEMA, MAX_BODY, PATCH_SCHEMA, ScimError, USER_SCHEMA,
    canonical_attribute_name, doc_str, require_schema,
};
use crate::scim::filter::{
    FilterExpr, PatchPath, matches_core_schema, matches_value_filter_schema, path_parts,
};
use crate::scim::filter_eval::select_matching_indices;
use crate::scim::filter_parse::parse_path;
use crate::scim::patch_apply::{
    PatchOpKind, apply_filtered_indices, change, check_mutable, read_filtered_items,
};

pub trait ValueSelector {
    fn select<'a>(
        &'a mut self,
        values: &'a [Value],
        expr: &'a FilterExpr,
    ) -> Pin<Box<dyn Future<Output = Result<Vec<usize>, ScimError>> + Send + 'a>>;
}

struct PatchOperation<'a> {
    kind: PatchOpKind,
    path: &'a str,
    value: Option<&'a Value>,
}

struct FilteredStep<'a> {
    parts: Vec<String>,
    parsed: PatchPath,
    kind: PatchOpKind,
    value: Option<&'a Value>,
    items: Vec<Value>,
    value_filter: FilterExpr,
}

enum PreparedStep<'a> {
    Applied,
    NeedsFilter(Box<FilteredStep<'a>>),
}

pub fn apply_patch(
    current: &Document,
    body: &Document,
    is_group: bool,
) -> Result<Document, ScimError> {
    let operations = extract_patch_operations(body)?;
    let schema = if is_group { GROUP_SCHEMA } else { USER_SCHEMA };
    let mut result = current.clone();
    for raw in operations {
        if let PreparedStep::NeedsFilter(step) =
            apply_unfiltered_or_prepare(&mut result, raw, schema, is_group)?
        {
            let indices = select_matching_indices(&step.items, &step.value_filter)?;
            apply_filtered_indices(
                &mut result,
                &step.parts,
                &step.parsed,
                step.kind,
                step.value,
                &indices,
            )?;
        }
    }
    check_patched_size(&result)?;
    Ok(result)
}

pub async fn apply_patch_with_selector<S: ValueSelector + ?Sized>(
    current: &Document,
    body: &Document,
    is_group: bool,
    selector: &mut S,
) -> Result<Document, ScimError> {
    let operations = extract_patch_operations(body)?;
    let schema = if is_group { GROUP_SCHEMA } else { USER_SCHEMA };
    let mut result = current.clone();
    for raw in operations {
        if let PreparedStep::NeedsFilter(step) =
            apply_unfiltered_or_prepare(&mut result, raw, schema, is_group)?
        {
            let indices = selector.select(&step.items, &step.value_filter).await?;
            apply_filtered_indices(
                &mut result,
                &step.parts,
                &step.parsed,
                step.kind,
                step.value,
                &indices,
            )?;
        }
    }
    check_patched_size(&result)?;
    Ok(result)
}

fn extract_patch_operations(body: &Document) -> Result<&[Value], ScimError> {
    require_schema(body, PATCH_SCHEMA)?;
    let Some(operations) = body.get("operations").and_then(Value::as_array) else {
        return Err(ScimError::invalid(
            "Provide between one and 32 PATCH operations.",
        ));
    };
    if operations.is_empty() || operations.len() > 32 {
        return Err(ScimError::invalid(
            "Provide between one and 32 PATCH operations.",
        ));
    }
    Ok(operations.as_slice())
}

fn apply_unfiltered_or_prepare<'a>(
    result: &mut Document,
    raw: &'a Value,
    schema: &str,
    is_group: bool,
) -> Result<PreparedStep<'a>, ScimError> {
    let op = parse_patch_operation(raw)?;
    if op.path.is_empty() {
        apply_root_patch_operation(result, &op, is_group)?;
        return Ok(PreparedStep::Applied);
    }
    let (parsed, parts) = parse_patch_target(op.path, schema, is_group)?;
    let Some(value_filter) = parsed.value_filter.as_deref().cloned() else {
        change(
            result,
            &parts,
            op.kind,
            op.value.unwrap_or(&Value::Null),
            is_group,
        )?;
        return Ok(PreparedStep::Applied);
    };
    let items = read_filtered_items(result, &parts)?.to_vec();
    Ok(PreparedStep::NeedsFilter(Box::new(FilteredStep {
        parts,
        parsed,
        kind: op.kind,
        value: op.value,
        items,
        value_filter,
    })))
}

fn check_patched_size(result: &Document) -> Result<(), ScimError> {
    let encoded = serde_json::to_vec(result).map_err(|_| {
        ScimError::fail(
            413,
            "tooLarge",
            "The resulting resource exceeds its size limit.",
        )
    })?;
    if encoded.len() > 4 * MAX_BODY {
        return Err(ScimError::fail(
            413,
            "tooLarge",
            "The resulting resource exceeds its size limit.",
        ));
    }
    Ok(())
}

fn parse_patch_operation(raw: &Value) -> Result<PatchOperation<'_>, ScimError> {
    let Some(op) = raw.as_object() else {
        return Err(ScimError::invalid("PATCH operations must be objects."));
    };
    let kind = match doc_str(op, "op").to_ascii_lowercase().as_str() {
        "add" => PatchOpKind::Add,
        "remove" => PatchOpKind::Remove,
        "replace" => PatchOpKind::Replace,
        _ => return Err(ScimError::invalid("Use add, remove or replace.")),
    };
    let path = match op.get("path") {
        None | Some(Value::Null) => "",
        Some(Value::String(s)) => s.as_str(),
        Some(_) => {
            return Err(ScimError::fail(
                400,
                "invalidPath",
                "The PATCH path must be a string.",
            ));
        }
    };
    let value = op.get("value");
    if kind != PatchOpKind::Remove && value.is_none() {
        return Err(ScimError::invalid("This operation requires a value."));
    }
    Ok(PatchOperation { kind, path, value })
}

fn apply_root_patch_operation(
    result: &mut Document,
    op: &PatchOperation<'_>,
    is_group: bool,
) -> Result<(), ScimError> {
    if op.kind == PatchOpKind::Remove {
        return Err(ScimError::fail(400, "noTarget", "Remove requires a path."));
    }
    let Some(fields) = op.value.and_then(Value::as_object) else {
        return Err(ScimError::invalid(
            "An operation without a path requires an object.",
        ));
    };
    for (key, value) in fields {
        let parts = vec![canonical_attribute_name(key)];
        change(result, &parts, op.kind, value, is_group)?;
    }
    Ok(())
}

fn parse_patch_target(
    path: &str,
    schema: &str,
    is_group: bool,
) -> Result<(PatchPath, Vec<String>), ScimError> {
    let parsed = parse_path(path)?;
    if !matches_core_schema(&parsed.attr_path, schema) {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "The PATCH path belongs to a different resource schema.",
        ));
    }
    if let Some(vf) = &parsed.value_filter
        && !matches_value_filter_schema(vf, schema)
    {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "The PATCH filter belongs to a different resource schema.",
        ));
    }
    let parts = path_parts(&parsed.attr_path);
    check_mutable(&parts, is_group)?;
    Ok((parsed, parts))
}
