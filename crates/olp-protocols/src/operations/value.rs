use std::cmp::Ordering;

use base64::Engine as _;
use base64::engine::general_purpose::{GeneralPurpose, GeneralPurposeConfig, STANDARD};
use olp_domain::oif::{Change, Document, Incompatibility, Kind, Origin, Value};
use serde::Serialize;

use super::{Field, OperationError, Text};

const STD_LENIENT_TRAILING: GeneralPurpose = GeneralPurpose::new(
    &base64::alphabet::STANDARD,
    GeneralPurposeConfig::new().with_decode_allow_trailing_bits(true),
);

pub fn error(
    code: impl Into<String>,
    field: impl Into<String>,
    requirement: &'static str,
    message: impl Into<String>,
) -> OperationError {
    OperationError::Incompatibility(Incompatibility::new(code, field, requirement, message))
}

pub fn invalid(field: impl Into<String>, message: impl Into<String>) -> OperationError {
    error("unsupported_parameter", field, "native_request", message)
}

pub fn violation(field: impl Into<String>, requirement: &'static str) -> OperationError {
    error(
        "fidelity_protocol_violation",
        field,
        requirement,
        "The native result does not satisfy the admitted operation contract.",
    )
}

pub fn member(value: &Value, name: &str) -> Value {
    value.lookup(name).unwrap_or_default()
}

pub fn string_val(value: &Value) -> String {
    value.text().unwrap_or_default()
}

pub fn int_val(value: &Value) -> Option<i64> {
    if value.kind() != Kind::Number {
        return None;
    }
    value.raw().parse::<i64>().ok()
}

pub fn position_val(value: &Value) -> Option<usize> {
    if value.kind() != Kind::Number {
        return None;
    }
    let n = value.raw().parse::<isize>().ok()?;
    usize::try_from(n).ok()
}

pub fn uint_val(value: &Value) -> Option<u64> {
    if value.kind() != Kind::Number {
        return None;
    }
    value.raw().parse::<u64>().ok()
}

pub fn is_number(value: &Value) -> bool {
    value.kind() == Kind::Number && value.raw().len() <= 256
}

pub fn optional(value: &Value) -> bool {
    matches!(value.kind(), Kind::Absent | Kind::Null)
}

pub fn inert(value: &Value) -> bool {
    match value.kind() {
        Kind::Absent | Kind::Null | Kind::Number | Kind::Boolean => true,
        Kind::Array | Kind::Object => value.is_empty(),
        Kind::String => false,
    }
}

pub fn same_value(a: &Value, b: &Value) -> bool {
    if a.kind() != b.kind() {
        return false;
    }
    match a.kind() {
        Kind::String => a.as_str() == b.as_str(),
        Kind::Array => {
            if a.len() != b.len() {
                return false;
            }
            (0..a.len()).all(|i| match (a.elem(i), b.elem(i)) {
                (Some(ae), Some(be)) => same_value(&ae, &be),
                _ => false,
            })
        }
        Kind::Object => {
            if a.len() != b.len() {
                return false;
            }
            a.members().iter().all(|m| {
                b.lookup(&m.name)
                    .is_some_and(|bv| same_value(&m.value, &bv))
            })
        }
        _ => a.raw() == b.raw(),
    }
}

pub fn raw_json<T: Serialize>(value: &T) -> Vec<u8> {
    serde_json::to_vec(value).unwrap_or_default()
}

pub fn raw_json_string<T: Serialize>(value: &T) -> String {
    serde_json::to_string(value).unwrap_or_default()
}

pub fn model_changes(doc: &Document, model: &str) -> Result<Vec<Change>, OperationError> {
    if doc.root().lookup("model").is_none() {
        return Ok(Vec::new());
    }
    Ok(vec![Change::set(
        "/model",
        raw_json_string(&model),
        Origin::IdentityBinding,
        "published model binding",
    )])
}

pub fn object_schema(properties: &serde_json::Value, required: &[&str]) -> Vec<u8> {
    raw_json(&serde_json::json!({
        "type": "object",
        "properties": properties,
        "required": required,
        "additionalProperties": true,
    }))
}

pub fn field_schema<F>(schema: &serde_json::Value, validate: F) -> Field
where
    F: Fn(&Value) -> Result<(), OperationError> + Send + Sync + 'static,
{
    Field::new(raw_json(schema), validate)
}

pub fn nullable_bool(value: &Value) -> Result<(), OperationError> {
    if !optional(value) && value.kind() != Kind::Boolean {
        return Err(invalid("default", "Use a boolean or native null."));
    }
    Ok(())
}

pub fn boolean_field(message: &'static str) -> Field {
    field_schema(&serde_json::json!({"type": "boolean"}), move |v| {
        if v.kind() != Kind::Boolean {
            return Err(invalid("default", message));
        }
        Ok(())
    })
}

pub fn nullable_boolean_field() -> Field {
    field_schema(
        &serde_json::json!({"type": ["boolean", "null"]}),
        nullable_bool,
    )
}

pub fn enum_field(
    field: &'static str,
    message: &'static str,
    values: &'static [&'static str],
) -> Field {
    field_schema(
        &serde_json::json!({"type": "string", "enum": values}),
        move |v| {
            let text = v.as_str();
            if v.kind() != Kind::String || text.as_deref().is_none_or(|s| !values.contains(&s)) {
                return Err(invalid(field, message));
            }
            Ok(())
        },
    )
}

pub fn positive_int(value: &Value) -> Result<(), OperationError> {
    if value.kind() == Kind::Null {
        return Ok(());
    }
    match int_val(value) {
        Some(n) if n > 0 => Ok(()),
        _ => Err(invalid("default", "Use a positive integer or native null.")),
    }
}

pub fn strings(value: &Value, allow_tokens: bool) -> Result<(usize, Vec<Text>), OperationError> {
    if value.kind() == Kind::String {
        return Ok((
            1,
            vec![Text {
                pointer: String::new(),
                value: string_val(value),
            }],
        ));
    }
    if value.kind() != Kind::Array || value.is_empty() {
        return Err(invalid("input", "Use a non-empty native input collection."));
    }
    let items = value.elements();
    if allow_tokens && items[0].kind() == Kind::Number {
        for v in &items {
            if uint_val(v).is_none() {
                return Err(invalid(
                    "input",
                    "Token inputs require non-negative integer IDs.",
                ));
            }
        }
        return Ok((1, Vec::new()));
    }
    let mut texts = Vec::new();
    for (index, v) in items.iter().enumerate() {
        if v.kind() == Kind::String {
            texts.push(Text {
                pointer: format!("/{index}"),
                value: string_val(v),
            });
            continue;
        }
        if allow_tokens && v.kind() == Kind::Array && !v.is_empty() {
            for token in v.elements() {
                if uint_val(&token).is_none() {
                    return Err(invalid(
                        "input",
                        "Token inputs require non-negative integer IDs.",
                    ));
                }
            }
            continue;
        }
        return Err(invalid(
            "input",
            "Input elements have no representation in this dialect.",
        ));
    }
    Ok((items.len(), texts))
}

struct ParsedDecimal<'a> {
    negative: bool,
    digits: Vec<u8>,
    int_pos: i64,
    _marker: std::marker::PhantomData<&'a ()>,
}

fn parse_decimal_parts(raw: &str, max_len: usize, max_exp: i32) -> Option<ParsedDecimal<'_>> {
    if raw.is_empty() || raw.len() > max_len {
        return None;
    }
    let (negative, rest) = match raw.strip_prefix('-') {
        Some(r) => (true, r),
        None => (false, raw),
    };
    let (mantissa, exp) = match rest.find(['e', 'E']) {
        Some(idx) => {
            let e = rest[idx + 1..].parse::<i32>().ok()?;
            if e < -max_exp || e > max_exp {
                return None;
            }
            (&rest[..idx], i64::from(e))
        }
        None => (rest, 0i64),
    };
    let (int_part, frac_part) = match mantissa.split_once('.') {
        Some((i, f)) => (i, f),
        None => (mantissa, ""),
    };
    if int_part.is_empty()
        || !int_part.bytes().all(|b| b.is_ascii_digit())
        || !frac_part.bytes().all(|b| b.is_ascii_digit())
    {
        return None;
    }
    let mut digits = Vec::with_capacity(int_part.len() + frac_part.len());
    digits.extend_from_slice(int_part.as_bytes());
    digits.extend_from_slice(frac_part.as_bytes());
    let first_nonzero = digits.iter().position(|&b| b != b'0');
    let Some(first) = first_nonzero else {
        return Some(ParsedDecimal {
            negative: false,
            digits: Vec::new(),
            int_pos: 0,
            _marker: std::marker::PhantomData,
        });
    };
    let last = digits.iter().rposition(|&b| b != b'0').unwrap_or(first);
    let trimmed = digits[first..=last].to_vec();
    let int_pos = i64::try_from(int_part.len()).ok()? - i64::try_from(first).ok()? + exp;
    Some(ParsedDecimal {
        negative,
        digits: trimmed,
        int_pos,
        _marker: std::marker::PhantomData,
    })
}

fn compare_decimal_to_i64(dec: &ParsedDecimal<'_>, target: i64) -> Ordering {
    if dec.digits.is_empty() {
        return 0i64.cmp(&target);
    }
    if dec.negative && target >= 0 {
        return Ordering::Less;
    }
    if !dec.negative && target <= 0 {
        return Ordering::Greater;
    }
    let abs_target = target.unsigned_abs();
    let target_str = abs_target.to_string();
    let target_bytes = target_str.as_bytes();
    let target_len = i64::try_from(target_bytes.len()).unwrap_or(i64::MAX);
    let mag_cmp = if dec.int_pos <= 0 || dec.int_pos < target_len {
        Ordering::Less
    } else if dec.int_pos > target_len {
        Ordering::Greater
    } else {
        let max_len = dec.digits.len().max(target_bytes.len());
        let mut ord = Ordering::Equal;
        for i in 0..max_len {
            let a = dec.digits.get(i).copied().unwrap_or(b'0');
            let b = target_bytes.get(i).copied().unwrap_or(b'0');
            if a != b {
                ord = a.cmp(&b);
                break;
            }
        }
        ord
    };
    if dec.negative {
        mag_cmp.reverse()
    } else {
        mag_cmp
    }
}

pub fn bounded_decimal(value: &Value, low: i64, high: i64) -> bool {
    if value.kind() != Kind::Number {
        return false;
    }
    let Some(dec) = parse_decimal_parts(value.raw(), 128, 512) else {
        return false;
    };
    compare_decimal_to_i64(&dec, low) != Ordering::Less
        && compare_decimal_to_i64(&dec, high) != Ordering::Greater
}

pub fn parse_exact_uint(value: &Value, bits: u32) -> Option<u64> {
    if value.kind() != Kind::Number {
        return None;
    }
    let dec = parse_decimal_parts(value.raw(), 256, 1024)?;
    if dec.digits.is_empty() {
        return Some(0);
    }
    if dec.negative {
        return None;
    }
    let sig_len = i64::try_from(dec.digits.len()).ok()?;
    if dec.int_pos < sig_len || dec.int_pos > 20 {
        return None;
    }
    let mut acc: u64 = 0;
    for &b in &dec.digits {
        acc = acc.checked_mul(10)?.checked_add(u64::from(b - b'0'))?;
    }
    let trailing_zeros = usize::try_from(dec.int_pos - sig_len).ok()?;
    for _ in 0..trailing_zeros {
        acc = acc.checked_mul(10)?;
    }
    if bits < 64 && acc >= (1u64 << bits) {
        return None;
    }
    Some(acc)
}

pub fn decode_strict_base64_len(s: &str) -> Option<usize> {
    if s.is_empty() || s.bytes().any(|b| matches!(b, b' ' | b'\t' | b'\r' | b'\n')) {
        return None;
    }
    STANDARD.decode(s).ok().map(|buf| buf.len())
}

pub fn valid_strict_base64(s: &str) -> bool {
    if s.bytes().any(|b| matches!(b, b' ' | b'\t' | b'\r' | b'\n')) {
        return false;
    }
    STANDARD.decode(s).is_ok()
}

pub fn valid_std_base64(s: &str) -> bool {
    if s.is_empty() || s.bytes().any(|b| matches!(b, b' ' | b'\t' | b'\r' | b'\n')) {
        return false;
    }
    STD_LENIENT_TRAILING.decode(s).is_ok()
}

fn is_leap_year(year: u32) -> bool {
    (year.is_multiple_of(4) && !year.is_multiple_of(100)) || year.is_multiple_of(400)
}

fn days_in_month(year: u32, month: u32) -> Option<u32> {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => Some(31),
        4 | 6 | 9 | 11 => Some(30),
        2 => Some(if is_leap_year(year) { 29 } else { 28 }),
        _ => None,
    }
}

pub fn parse_iso_date(s: &str) -> Option<(u32, u32, u32)> {
    let bytes = s.as_bytes();
    if bytes.len() != 10 || bytes[4] != b'-' || bytes[7] != b'-' {
        return None;
    }
    let year = s[0..4].parse::<u32>().ok()?;
    let month = s[5..7].parse::<u32>().ok()?;
    let day = s[8..10].parse::<u32>().ok()?;
    let max_day = days_in_month(year, month)?;
    if day < 1 || day > max_day {
        return None;
    }
    Some((year, month, day))
}

pub fn parse_us_date(s: &str) -> Option<(u32, u32, u32)> {
    let bytes = s.as_bytes();
    if bytes.len() != 10 || bytes[2] != b'/' || bytes[5] != b'/' {
        return None;
    }
    let month = s[0..2].parse::<u32>().ok()?;
    let day = s[3..5].parse::<u32>().ok()?;
    let year = s[6..10].parse::<u32>().ok()?;
    let max_day = days_in_month(year, month)?;
    if day < 1 || day > max_day {
        return None;
    }
    Some((year, month, day))
}

pub fn format_iso_date(date: (u32, u32, u32)) -> String {
    format!("{:04}-{:02}-{:02}", date.0, date.1, date.2)
}
