use crate::scim::document::{
    GROUP_EXTENSION, GROUP_SCHEMA, USER_EXTENSION, USER_SCHEMA, canonical_attribute_name,
    name_subattributes,
};

pub const MAX_FILTER_BYTES: usize = 4096;
pub const MAX_NESTING_DEPTH: usize = 16;
pub const MAX_EVAL_DEPTH: usize = 32;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AttributePath {
    pub uri_prefix: Option<String>,
    pub attribute_name: String,
    pub sub_attribute: Option<String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LogicalOp {
    And,
    Or,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CompareOp {
    Pr,
    Eq,
    Ne,
    Co,
    Sw,
    Ew,
    Gt,
    Ge,
    Lt,
    Le,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CompareValue {
    String(String),
    Bool(bool),
    Number(String),
    Null,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum FilterExpr {
    Logical {
        op: LogicalOp,
        left: Box<Self>,
        right: Box<Self>,
    },
    Not(Box<Self>),
    ValuePath {
        attr_path: AttributePath,
        value_filter: Box<Self>,
    },
    Attribute {
        attr_path: AttributePath,
        op: CompareOp,
        value: Option<CompareValue>,
    },
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PatchPath {
    pub attr_path: AttributePath,
    pub value_filter: Option<Box<FilterExpr>>,
    pub sub_attribute: Option<String>,
}

pub fn bounded_expression(raw: &str) -> bool {
    if raw.len() > MAX_FILTER_BYTES {
        return false;
    }
    let mut depth: isize = 0;
    let mut quoted = false;
    let mut escape = false;
    for ch in raw.chars() {
        if escape {
            escape = false;
            continue;
        }
        if quoted && ch == '\\' {
            escape = true;
            continue;
        }
        if ch == '"' {
            quoted = !quoted;
        }
        if quoted {
            continue;
        }
        if ch == '(' || ch == '[' {
            depth += 1;
            if depth > MAX_NESTING_DEPTH.cast_signed() {
                return false;
            }
        } else if ch == ')' || ch == ']' {
            depth -= 1;
            if depth < 0 {
                return false;
            }
        }
    }
    depth == 0 && !quoted
}

pub fn path_parts(path: &AttributePath) -> Vec<String> {
    let mut parts = Vec::with_capacity(3);
    if let Some(prefix) = &path.uri_prefix
        && !prefix.eq_ignore_ascii_case(USER_SCHEMA)
        && !prefix.eq_ignore_ascii_case(GROUP_SCHEMA)
    {
        parts.push(canonical_attribute_name(prefix));
    }
    parts.push(canonical_attribute_name(&path.attribute_name));
    if let Some(sub) = &path.sub_attribute {
        parts.push(canonical_attribute_name(sub));
    }
    parts
}

pub fn matches_core_schema(path: &AttributePath, schema: &str) -> bool {
    let Some(prefix) = &path.uri_prefix else {
        return true;
    };
    if !prefix.eq_ignore_ascii_case(USER_SCHEMA) && !prefix.eq_ignore_ascii_case(GROUP_SCHEMA) {
        return true;
    }
    prefix.eq_ignore_ascii_case(schema)
}

pub fn matches_value_filter_schema(expr: &FilterExpr, schema: &str) -> bool {
    match expr {
        FilterExpr::Attribute { attr_path, .. } => matches_core_schema(attr_path, schema),
        FilterExpr::Logical { left, right, .. } => {
            matches_value_filter_schema(left, schema) && matches_value_filter_schema(right, schema)
        }
        FilterExpr::Not(inner) => matches_value_filter_schema(inner, schema),
        FilterExpr::ValuePath { .. } => false,
    }
}

pub fn case_sensitive_attribute(name: &str) -> bool {
    matches!(name, "id" | "externalId" | "$ref")
}

pub fn defined_attribute(schema: &str, path: &AttributePath, scope: &[String]) -> bool {
    if !matches_core_schema(path, schema) {
        return false;
    }
    let mut parts = scope.to_vec();
    parts.extend(path_parts(path));
    let name = parts.join(".");
    if matches!(
        name.as_str(),
        "schemas"
            | "id"
            | "externalId"
            | "meta"
            | "meta.resourceType"
            | "meta.created"
            | "meta.lastModified"
            | "meta.location"
            | "meta.version"
    ) {
        return true;
    }
    if schema == USER_SCHEMA {
        return is_defined_user_attribute(&parts, &name);
    }
    if schema == GROUP_SCHEMA {
        return is_defined_group_attribute(&name);
    }
    false
}

fn is_defined_user_attribute(parts: &[String], name: &str) -> bool {
    if parts.len() == 2 && parts[0] == "name" && name_subattributes().contains(&parts[1].as_str()) {
        return true;
    }
    matches!(
        name,
        "userName"
            | "displayName"
            | "active"
            | "name"
            | "emails"
            | "emails.value"
            | "emails.type"
            | "emails.primary"
            | "groups"
            | "groups.value"
            | "groups.display"
            | "groups.type"
            | "groups.$ref"
            | "roles"
            | "roles.value"
            | "roles.primary"
    ) || name == format!("{USER_EXTENSION}.role")
        || name == format!("{USER_EXTENSION}.accessScope")
}

fn is_defined_group_attribute(name: &str) -> bool {
    matches!(
        name,
        "displayName"
            | "members"
            | "members.value"
            | "members.display"
            | "members.type"
            | "members.$ref"
    ) || name == format!("{GROUP_EXTENSION}.role")
        || name == format!("{GROUP_EXTENSION}.accessScope")
        || name == format!("{GROUP_EXTENSION}.projects")
        || name == format!("{GROUP_EXTENSION}.projects.value")
        || name == format!("{GROUP_EXTENSION}.projects.role")
}
