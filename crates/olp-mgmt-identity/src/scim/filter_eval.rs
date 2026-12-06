use std::cmp::Ordering;

use chrono::DateTime;
use serde_json::Value;

use crate::scim::document::{ScimError, is_multi_valued_complex};
use crate::scim::filter::{
    AttributePath, CompareOp, CompareValue, FilterExpr, LogicalOp, MAX_EVAL_DEPTH,
    case_sensitive_attribute, defined_attribute, matches_core_schema, path_parts,
};

pub fn evaluate_filter(
    doc: &Value,
    expr: &FilterExpr,
    schema: Option<&str>,
) -> Result<bool, ScimError> {
    eval_expr(doc, expr, schema.unwrap_or_default(), 0, &[])
}

pub fn select_matching_indices(
    items: &[Value],
    expr: &FilterExpr,
) -> Result<Vec<usize>, ScimError> {
    let mut selected = Vec::new();
    for (idx, item) in items.iter().enumerate() {
        if eval_expr(item, expr, "", 0, &[])? {
            selected.push(idx);
        }
    }
    Ok(selected)
}

fn eval_expr(
    node: &Value,
    expr: &FilterExpr,
    schema: &str,
    depth: usize,
    scope: &[String],
) -> Result<bool, ScimError> {
    if depth > MAX_EVAL_DEPTH {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "The filter is too complex.",
        ));
    }
    match expr {
        FilterExpr::Logical { op, left, right } => {
            let lhs = eval_expr(node, left, schema, depth + 1, scope)?;
            let rhs = eval_expr(node, right, schema, depth + 1, scope)?;
            Ok(match op {
                LogicalOp::And => lhs && rhs,
                LogicalOp::Or => lhs || rhs,
            })
        }
        FilterExpr::Not(inner) => Ok(!eval_expr(node, inner, schema, depth + 1, scope)?),
        FilterExpr::ValuePath {
            attr_path,
            value_filter,
        } => {
            if !schema.is_empty() && !matches_core_schema(attr_path, schema) {
                return Err(ScimError::fail(
                    400,
                    "invalidFilter",
                    "The value path belongs to a different resource schema.",
                ));
            }
            let values = extract_path_values(node, &path_parts(attr_path));
            let mut next_scope = scope.to_vec();
            next_scope.extend(path_parts(attr_path));
            for val in values {
                if eval_expr(val, value_filter, schema, depth + 1, &next_scope)? {
                    return Ok(true);
                }
            }
            Ok(false)
        }
        FilterExpr::Attribute {
            attr_path,
            op,
            value,
        } => eval_attribute(node, attr_path, *op, value.as_ref(), schema, scope),
    }
}

fn eval_attribute(
    node: &Value,
    attr_path: &AttributePath,
    op: CompareOp,
    expected: Option<&CompareValue>,
    schema: &str,
    scope: &[String],
) -> Result<bool, ScimError> {
    let null_comparison = !schema.is_empty()
        && matches!(expected, Some(CompareValue::Null))
        && matches!(op, CompareOp::Eq | CompareOp::Ne);
    if null_comparison && !defined_attribute(schema, attr_path, scope) {
        return Ok(false);
    }
    if !schema.is_empty() && !matches_core_schema(attr_path, schema) {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "The attribute belongs to a different resource schema.",
        ));
    }
    let parts = path_parts(attr_path);
    let values = extract_path_values(node, &parts);
    if null_comparison {
        let assigned = values.iter().any(|v| is_assigned(v));
        return Ok(if op == CompareOp::Eq {
            !assigned
        } else {
            assigned
        });
    }
    let last = parts.last().map(String::as_str).unwrap_or_default();
    if values.is_empty() {
        let _ = eval_compare(&Value::Null, op, expected, last)?;
        return Ok(false);
    }
    for val in values {
        if eval_compare(val, op, expected, last)? {
            return Ok(true);
        }
    }
    Ok(false)
}

fn extract_path_values<'a>(root: &'a Value, parts: &[String]) -> Vec<&'a Value> {
    let mut current = vec![root];
    for part in parts {
        let mut next = Vec::new();
        for item in current {
            let Some(obj) = item.as_object() else {
                continue;
            };
            let Some(child) = obj.get(part) else {
                continue;
            };
            if is_multi_valued_complex(part)
                && let Some(arr) = child.as_array()
            {
                next.extend(arr.iter());
                continue;
            }
            next.push(child);
        }
        current = next;
    }
    current
}

fn is_assigned(val: &Value) -> bool {
    match val {
        Value::Null => false,
        Value::String(s) => !s.is_empty(),
        Value::Array(a) => !a.is_empty(),
        Value::Object(o) => !o.is_empty(),
        _ => true,
    }
}

fn eval_compare(
    actual: &Value,
    op: CompareOp,
    expected: Option<&CompareValue>,
    last: &str,
) -> Result<bool, ScimError> {
    if op == CompareOp::Pr {
        return Ok(is_assigned(actual));
    }
    let Some(expected) = expected else {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Unsupported comparison value.",
        ));
    };
    match expected {
        CompareValue::String(s) => eval_compare_string(actual, op, s, last),
        CompareValue::Bool(b) => {
            if !matches!(op, CompareOp::Eq | CompareOp::Ne) {
                return Err(ScimError::fail(
                    400,
                    "invalidFilter",
                    "Booleans support eq and ne.",
                ));
            }
            let matches = actual.as_bool() == Some(*b);
            Ok(if op == CompareOp::Eq {
                matches
            } else {
                !matches
            })
        }
        CompareValue::Number(raw) => eval_compare_number(actual, op, raw),
        CompareValue::Null => {
            if !matches!(op, CompareOp::Eq | CompareOp::Ne) {
                return Err(ScimError::fail(
                    400,
                    "invalidFilter",
                    "Null supports eq and ne.",
                ));
            }
            let is_null = actual.is_null();
            Ok(if op == CompareOp::Eq {
                is_null
            } else {
                !is_null
            })
        }
    }
}

fn eval_compare_string(
    actual: &Value,
    op: CompareOp,
    expected: &str,
    last: &str,
) -> Result<bool, ScimError> {
    if expected.contains('\0') {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Filter strings cannot contain a null character.",
        ));
    }
    if matches!(last, "created" | "lastModified") {
        return eval_compare_timestamp(actual, op, expected);
    }
    let Some(act_str) = actual.as_str() else {
        return Ok(false);
    };
    let (lhs, rhs) = if case_sensitive_attribute(last) {
        (act_str.to_owned(), expected.to_owned())
    } else {
        (act_str.to_lowercase(), expected.to_lowercase())
    };
    match op {
        CompareOp::Co => Ok(lhs.contains(&rhs)),
        CompareOp::Sw => Ok(lhs.starts_with(&rhs)),
        CompareOp::Ew => Ok(lhs.ends_with(&rhs)),
        CompareOp::Eq
        | CompareOp::Ne
        | CompareOp::Gt
        | CompareOp::Ge
        | CompareOp::Lt
        | CompareOp::Le => Ok(compare_ord(lhs.cmp(&rhs), op)),
        CompareOp::Pr => Ok(false),
    }
}

fn eval_compare_timestamp(
    actual: &Value,
    op: CompareOp,
    expected: &str,
) -> Result<bool, ScimError> {
    let Ok(exp_ts) = DateTime::parse_from_rfc3339(expected) else {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Date comparisons require an RFC 3339 timestamp.",
        ));
    };
    if !is_ordering_or_eq(op) {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Date comparisons require an RFC 3339 timestamp.",
        ));
    }
    let Some(act_str) = actual.as_str() else {
        return Ok(false);
    };
    let Ok(act_ts) = DateTime::parse_from_rfc3339(act_str) else {
        return Ok(false);
    };
    Ok(compare_ord(act_ts.cmp(&exp_ts), op))
}

fn eval_compare_number(
    actual: &Value,
    op: CompareOp,
    expected_raw: &str,
) -> Result<bool, ScimError> {
    if !is_ordering_or_eq(op) {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Numbers require an ordering or equality comparison.",
        ));
    }
    let Ok(exp) = expected_raw.parse::<f64>() else {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Unsupported comparison value.",
        ));
    };
    let Some(act) = actual.as_f64() else {
        return Ok(false);
    };
    let Some(ord) = act.partial_cmp(&exp) else {
        return Ok(false);
    };
    Ok(compare_ord(ord, op))
}

const fn is_ordering_or_eq(op: CompareOp) -> bool {
    matches!(
        op,
        CompareOp::Eq
            | CompareOp::Ne
            | CompareOp::Gt
            | CompareOp::Ge
            | CompareOp::Lt
            | CompareOp::Le
    )
}

const fn compare_ord(ord: Ordering, op: CompareOp) -> bool {
    match op {
        CompareOp::Eq => ord.is_eq(),
        CompareOp::Ne => ord.is_ne(),
        CompareOp::Gt => ord.is_gt(),
        CompareOp::Ge => ord.is_ge(),
        CompareOp::Lt => ord.is_lt(),
        CompareOp::Le => ord.is_le(),
        CompareOp::Pr | CompareOp::Co | CompareOp::Sw | CompareOp::Ew => false,
    }
}
