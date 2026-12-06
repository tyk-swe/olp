use chrono::DateTime;

use crate::scim::document::{ScimError, is_multi_valued_complex};
use crate::scim::filter::{
    AttributePath, CompareOp, CompareValue, FilterExpr, LogicalOp, case_sensitive_attribute,
    defined_attribute, matches_core_schema, path_parts,
};
use crate::scim::filter_parse::parse_filter;
use crate::scim::projection::sort_path;

const MAX_COMPILE_DEPTH: usize = 32;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum SqlArg {
    Text(String),
    I64(i64),
}

#[derive(Debug, Default, Clone)]
pub struct SqlFilter {
    pub schema: String,
    pub args: Vec<SqlArg>,
    sequence: usize,
}

impl SqlFilter {
    pub fn new(schema: impl Into<String>) -> Self {
        Self {
            schema: schema.into(),
            args: Vec::new(),
            sequence: 0,
        }
    }

    pub fn with_args(schema: impl Into<String>, args: Vec<SqlArg>) -> Self {
        Self {
            schema: schema.into(),
            args,
            sequence: 0,
        }
    }

    pub fn bind_text(&mut self, value: String) -> String {
        self.args.push(SqlArg::Text(value));
        format!("${}", self.args.len())
    }

    pub fn bind_i64(&mut self, value: i64) -> String {
        self.args.push(SqlArg::I64(value));
        format!("${}", self.args.len())
    }

    fn next_alias(&mut self) -> String {
        self.sequence += 1;
        format!("scim_value_{}", self.sequence)
    }

    pub fn compile(&mut self, raw: &str, base: &str) -> Result<String, ScimError> {
        if raw.is_empty() {
            return Ok("TRUE".to_owned());
        }
        let expr = parse_filter(raw)?;
        self.compile_expr(&expr, base, 0, &[])
    }

    pub fn expression(&mut self, expr: &FilterExpr, base: &str) -> Result<String, ScimError> {
        self.compile_expr(expr, base, 0, &[])
    }

    fn compile_expr(
        &mut self,
        expr: &FilterExpr,
        base: &str,
        depth: usize,
        scope: &[String],
    ) -> Result<String, ScimError> {
        if depth > MAX_COMPILE_DEPTH {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "The filter is too complex.",
            ));
        }
        match expr {
            FilterExpr::Logical { op, left, right } => {
                let lhs = self.compile_expr(left, base, depth + 1, scope)?;
                let rhs = self.compile_expr(right, base, depth + 1, scope)?;
                let word = match op {
                    LogicalOp::And => "AND",
                    LogicalOp::Or => "OR",
                };
                Ok(format!("({lhs} {word} {rhs})"))
            }
            FilterExpr::Not(inner) => {
                let compiled = self.compile_expr(inner, base, depth + 1, scope)?;
                Ok(format!("(NOT ({compiled}))"))
            }
            FilterExpr::ValuePath {
                attr_path,
                value_filter,
            } => self.compile_value_path(attr_path, value_filter, base, depth, scope),
            FilterExpr::Attribute {
                attr_path,
                op,
                value,
            } => self.compile_attribute(attr_path, *op, value.as_ref(), base, scope),
        }
    }

    fn compile_value_path(
        &mut self,
        attr_path: &AttributePath,
        value_filter: &FilterExpr,
        base: &str,
        depth: usize,
        scope: &[String],
    ) -> Result<String, ScimError> {
        if !self.schema.is_empty() && !matches_core_schema(attr_path, &self.schema) {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "The value path belongs to a different resource schema.",
            ));
        }
        let jp = json_path(attr_path)?;
        let alias = self.next_alias();
        let placeholder = self.bind_text(jp);
        let source = format!("jsonb_path_query({base},{placeholder}::jsonpath) {alias}(value)");
        let mut next_scope = scope.to_vec();
        next_scope.extend(path_parts(attr_path));
        let condition = self.compile_expr(
            value_filter,
            &format!("{alias}.value"),
            depth + 1,
            &next_scope,
        )?;
        Ok(format!("EXISTS(SELECT 1 FROM {source} WHERE {condition})"))
    }

    fn compile_attribute(
        &mut self,
        attr_path: &AttributePath,
        op: CompareOp,
        value: Option<&CompareValue>,
        base: &str,
        scope: &[String],
    ) -> Result<String, ScimError> {
        let null_comparison = !self.schema.is_empty()
            && matches!(value, Some(CompareValue::Null))
            && matches!(op, CompareOp::Eq | CompareOp::Ne);
        if null_comparison && !defined_attribute(&self.schema, attr_path, scope) {
            return Ok("FALSE".to_owned());
        }
        if !self.schema.is_empty() && !matches_core_schema(attr_path, &self.schema) {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "The attribute belongs to a different resource schema.",
            ));
        }
        let jp = json_path(attr_path)?;
        let alias = self.next_alias();
        let v = format!("{alias}.value");
        let placeholder = self.bind_text(jp);
        let source = format!("jsonb_path_query({base},{placeholder}::jsonpath) {alias}(value)");
        if null_comparison {
            let assigned = format!(
                "EXISTS(SELECT 1 FROM {source} WHERE {v} NOT IN ('null'::jsonb,'\"\"'::jsonb,'[]'::jsonb,'{{}}'::jsonb))"
            );
            return Ok(if op == CompareOp::Eq {
                format!("NOT {assigned}")
            } else {
                assigned
            });
        }
        let condition = self.compile_compare(attr_path, op, value, &v)?;
        Ok(format!("EXISTS(SELECT 1 FROM {source} WHERE {condition})"))
    }

    fn compile_compare(
        &mut self,
        attr_path: &AttributePath,
        op: CompareOp,
        value: Option<&CompareValue>,
        v: &str,
    ) -> Result<String, ScimError> {
        if op == CompareOp::Pr {
            return Ok(format!(
                "{v} NOT IN ('null'::jsonb,'\"\"'::jsonb,'[]'::jsonb,'{{}}'::jsonb)"
            ));
        }
        let sql_op = compare_operator_sql(op);
        match value {
            Some(CompareValue::String(s)) => self.compile_string(attr_path, op, v, s, sql_op),
            Some(CompareValue::Bool(b)) => self.compile_bool(v, *b, sql_op),
            Some(CompareValue::Number(n)) => self.compile_number(v, n, sql_op),
            Some(CompareValue::Null) => compile_null(v, sql_op),
            None => Err(ScimError::fail(
                400,
                "invalidFilter",
                "Unsupported comparison value.",
            )),
        }
    }

    fn compile_string(
        &mut self,
        attr_path: &AttributePath,
        op: CompareOp,
        v: &str,
        value: &str,
        sql_op: &str,
    ) -> Result<String, ScimError> {
        if value.contains('\0') {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "Filter strings cannot contain a null character.",
            ));
        }
        let text = format!("({v}#>>'{{}}')");
        let parts = path_parts(attr_path);
        let last = parts.last().map(String::as_str).unwrap_or_default();
        if matches!(last, "created" | "lastModified") {
            return self.compile_timestamp(v, &text, value, sql_op);
        }
        let case_sensitive = case_sensitive_attribute(last);
        if !sql_op.is_empty() {
            let bound = self.bind_text(value.to_owned());
            let (actual, expected) = if case_sensitive {
                (text, bound)
            } else {
                (format!("lower({text})"), format!("lower({bound}::text)"))
            };
            return Ok(format!(
                "jsonb_typeof({v})='string' AND {actual}{sql_op}{expected}"
            ));
        }
        self.compile_string_pattern(op, v, &text, value, case_sensitive)
    }

    fn compile_timestamp(
        &mut self,
        v: &str,
        actual: &str,
        value: &str,
        sql_op: &str,
    ) -> Result<String, ScimError> {
        let expected = self.bind_text(value.to_owned());
        if DateTime::parse_from_rfc3339(value).is_err() || sql_op.is_empty() {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "Date comparisons require an RFC 3339 timestamp.",
            ));
        }
        Ok(format!(
            "CASE WHEN jsonb_typeof({v})='string' THEN {actual}::timestamptz {sql_op} {expected}::timestamptz ELSE FALSE END"
        ))
    }

    fn compile_string_pattern(
        &mut self,
        op: CompareOp,
        v: &str,
        text: &str,
        value: &str,
        case_sensitive: bool,
    ) -> Result<String, ScimError> {
        let escaped = escape_regex_meta(value);
        let pattern = match op {
            CompareOp::Sw => format!("^{escaped}"),
            CompareOp::Ew => format!("{escaped}$"),
            CompareOp::Co => escaped,
            _ => {
                return Err(ScimError::fail(
                    400,
                    "invalidFilter",
                    "Unsupported comparison.",
                ));
            }
        };
        let operator = if case_sensitive { " ~ " } else { " ~* " };
        let bound = self.bind_text(pattern);
        Ok(format!(
            "jsonb_typeof({v})='string' AND {text}{operator}{bound}"
        ))
    }

    fn compile_bool(&mut self, v: &str, value: bool, sql_op: &str) -> Result<String, ScimError> {
        if sql_op != "=" && sql_op != "<>" {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "Booleans support eq and ne.",
            ));
        }
        let bound = self.bind_text(value.to_string());
        Ok(format!("{v}{sql_op}{bound}::jsonb"))
    }

    fn compile_number(&mut self, v: &str, value: &str, sql_op: &str) -> Result<String, ScimError> {
        if sql_op.is_empty() {
            return Err(ScimError::fail(
                400,
                "invalidFilter",
                "Numbers require an ordering or equality comparison.",
            ));
        }
        let bound = self.bind_text(value.to_owned());
        Ok(format!(
            "CASE WHEN jsonb_typeof({v})='number' THEN ({v}#>>'{{}}')::numeric {sql_op} {bound}::numeric ELSE FALSE END"
        ))
    }

    pub fn sort(&mut self, raw: &str, base: &str) -> Result<String, ScimError> {
        let parts = sort_path(raw, &self.schema)?;
        let last = parts.last().map(String::as_str).unwrap_or_default();
        if last == "name" || last == "meta" || is_multi_valued_complex(last) {
            return Err(ScimError::fail(
                400,
                "invalidPath",
                "Choose a scalar subattribute for sorting.",
            ));
        }
        let mut path = "$".to_owned();
        let mut primary = "$".to_owned();
        let mut multi = false;
        for part in &parts {
            let encoded = serde_json::to_string(part)
                .map_err(|_| ScimError::fail(400, "invalidPath", "Invalid attribute path."))?;
            path.push('.');
            path.push_str(&encoded);
            primary.push('.');
            primary.push_str(&encoded);
            if is_multi_valued_complex(part) {
                path.push_str("[*]");
                primary.push_str("[*] ? (@.primary == true)");
                multi = true;
            }
        }
        let path_arg = self.bind_text(path);
        let first = format!("jsonb_path_query_first({base},{path_arg}::jsonpath)");
        let expr = if multi {
            let primary_arg = self.bind_text(primary);
            format!("COALESCE(jsonb_path_query_first({base},{primary_arg}::jsonpath),{first})")
        } else {
            first
        };
        Ok(format!("lower(({expr}) #>> '{{}}')"))
    }
}

fn json_path(attr_path: &AttributePath) -> Result<String, ScimError> {
    let mut path = "$".to_owned();
    for part in path_parts(attr_path) {
        let encoded = serde_json::to_string(&part)
            .map_err(|_| ScimError::fail(400, "invalidFilter", "Invalid attribute path."))?;
        path.push('.');
        path.push_str(&encoded);
        if is_multi_valued_complex(&part) {
            path.push_str("[*]");
        }
    }
    Ok(path)
}

const fn compare_operator_sql(op: CompareOp) -> &'static str {
    match op {
        CompareOp::Eq => "=",
        CompareOp::Ne => "<>",
        CompareOp::Gt => ">",
        CompareOp::Ge => ">=",
        CompareOp::Lt => "<",
        CompareOp::Le => "<=",
        CompareOp::Pr | CompareOp::Co | CompareOp::Sw | CompareOp::Ew => "",
    }
}

fn compile_null(v: &str, sql_op: &str) -> Result<String, ScimError> {
    if sql_op != "=" && sql_op != "<>" {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "Null supports eq and ne.",
        ));
    }
    Ok(format!("{v}{sql_op}'null'::jsonb"))
}

fn escape_regex_meta(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for ch in input.chars() {
        if matches!(
            ch,
            '\\' | '.' | '+' | '*' | '?' | '(' | ')' | '|' | '[' | ']' | '{' | '}' | '^' | '$'
        ) {
            out.push('\\');
        }
        out.push(ch);
    }
    out
}
