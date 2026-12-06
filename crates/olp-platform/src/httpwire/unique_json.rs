use std::collections::HashSet;

use olp_domain::problem::Problem;
use serde::de::DeserializeOwned;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct JsonLimits {
    pub max_bytes: usize,
    pub max_depth: usize,
    pub max_nodes: usize,
}

impl Default for JsonLimits {
    fn default() -> Self {
        Self {
            max_bytes: 1 << 20,
            max_depth: 128,
            max_nodes: 1 << 20,
        }
    }
}

impl JsonLimits {
    pub const fn with_max_bytes(max_bytes: usize) -> Self {
        Self {
            max_bytes,
            max_depth: 128,
            max_nodes: 1 << 20,
        }
    }
}

pub fn require_json_content_type(content_type: &str) -> Result<(), Problem> {
    let media_type = content_type
        .split(';')
        .next()
        .map(str::trim)
        .unwrap_or_default();
    if !media_type.eq_ignore_ascii_case("application/json") {
        return Err(Problem::fail(
            415,
            "unsupported_media_type",
            "Send an application/json request.",
        ));
    }
    Ok(())
}

pub fn validate_unique_json(data: &[u8], limits: JsonLimits) -> Result<(), Problem> {
    if data.len() > limits.max_bytes {
        return Err(Problem::fail(
            400,
            "invalid_json",
            "The request body exceeds this operation's bounded JSON contract.",
        ));
    }
    let text = std::str::from_utf8(data).map_err(|_| invalid_unique_problem())?;
    let mut validator = UniqueJsonValidator::new(text.as_bytes(), limits);
    validator.validate_document()
}

pub fn decode_unique_json<T: DeserializeOwned>(
    data: &[u8],
    limits: JsonLimits,
) -> Result<T, Problem> {
    validate_unique_json(data, limits)?;
    serde_json::from_slice(data).map_err(|_| {
        Problem::fail(
            400,
            "invalid_json",
            "The request body is not valid for this operation.",
        )
    })
}

pub fn decode_json_request<T: DeserializeOwned>(
    content_type: &str,
    data: &[u8],
    limits: JsonLimits,
) -> Result<T, Problem> {
    require_json_content_type(content_type)?;
    decode_unique_json(data, limits)
}

pub fn normalize_json(raw: &[u8], limits: JsonLimits) -> Result<Vec<u8>, Problem> {
    validate_unique_json(raw, limits)?;
    let value: serde_json::Value =
        serde_json::from_slice(raw).map_err(|_| invalid_unique_problem())?;
    serde_json::to_vec(&value).map_err(|_| invalid_unique_problem())
}

fn invalid_unique_problem() -> Problem {
    Problem::fail(
        400,
        "invalid_json",
        "Configuration must contain one valid, unambiguous JSON document within its structural limits.",
    )
}

struct UniqueJsonValidator<'a> {
    bytes: &'a [u8],
    pos: usize,
    limits: JsonLimits,
    nodes: usize,
}

impl<'a> UniqueJsonValidator<'a> {
    const fn new(bytes: &'a [u8], limits: JsonLimits) -> Self {
        Self {
            bytes,
            pos: 0,
            limits,
            nodes: 0,
        }
    }

    fn validate_document(&mut self) -> Result<(), Problem> {
        self.skip_ws();
        self.parse_value(0)?;
        self.skip_ws();
        if self.pos != self.bytes.len() {
            return Err(Problem::fail(
                400,
                "invalid_json",
                "Send one JSON document.",
            ));
        }
        Ok(())
    }

    fn bump_nodes(&mut self) -> Result<(), Problem> {
        self.nodes = self.nodes.saturating_add(1);
        if self.nodes > self.limits.max_nodes {
            return Err(invalid_unique_problem());
        }
        Ok(())
    }

    fn skip_ws(&mut self) {
        while let Some(&b) = self.bytes.get(self.pos) {
            if matches!(b, b' ' | b'\t' | b'\r' | b'\n') {
                self.pos += 1;
            } else {
                break;
            }
        }
    }

    fn peek(&self) -> Option<u8> {
        self.bytes.get(self.pos).copied()
    }

    fn parse_value(&mut self, depth: usize) -> Result<(), Problem> {
        self.bump_nodes()?;
        let Some(byte) = self.peek() else {
            return Err(invalid_unique_problem());
        };
        match byte {
            b'{' => self.parse_object(depth + 1),
            b'[' => self.parse_array(depth + 1),
            b'"' => self.parse_string().map(|_| ()),
            b't' => self.expect_literal(b"true"),
            b'f' => self.expect_literal(b"false"),
            b'n' => self.expect_literal(b"null"),
            b'-' | b'0'..=b'9' => self.parse_number(),
            _ => Err(invalid_unique_problem()),
        }
    }

    fn parse_object(&mut self, depth: usize) -> Result<(), Problem> {
        if depth > self.limits.max_depth {
            return Err(invalid_unique_problem());
        }
        self.pos += 1;
        self.skip_ws();
        if self.peek() == Some(b'}') {
            self.pos += 1;
            return Ok(());
        }
        let mut keys = HashSet::new();
        loop {
            self.skip_ws();
            if self.peek() != Some(b'"') {
                return Err(invalid_unique_problem());
            }
            let key = self.parse_string()?;
            if !keys.insert(key) {
                return Err(invalid_unique_problem());
            }
            self.skip_ws();
            if self.peek() != Some(b':') {
                return Err(invalid_unique_problem());
            }
            self.pos += 1;
            self.skip_ws();
            self.parse_value(depth)?;
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b'}') => {
                    self.pos += 1;
                    return Ok(());
                }
                _ => return Err(invalid_unique_problem()),
            }
        }
    }

    fn parse_array(&mut self, depth: usize) -> Result<(), Problem> {
        if depth > self.limits.max_depth {
            return Err(invalid_unique_problem());
        }
        self.pos += 1;
        self.skip_ws();
        if self.peek() == Some(b']') {
            self.pos += 1;
            return Ok(());
        }
        loop {
            self.skip_ws();
            self.parse_value(depth)?;
            self.skip_ws();
            match self.peek() {
                Some(b',') => self.pos += 1,
                Some(b']') => {
                    self.pos += 1;
                    return Ok(());
                }
                _ => return Err(invalid_unique_problem()),
            }
        }
    }

    fn parse_string(&mut self) -> Result<String, Problem> {
        if self.peek() != Some(b'"') {
            return Err(invalid_unique_problem());
        }
        let start = self.pos;
        self.pos += 1;
        let mut has_escape = false;
        while let Some(&b) = self.bytes.get(self.pos) {
            match b {
                b'"' => {
                    let slice = &self.bytes[start..=self.pos];
                    self.pos += 1;
                    if !has_escape {
                        let inner = &slice[1..slice.len() - 1];
                        let s = std::str::from_utf8(inner).map_err(|_| invalid_unique_problem())?;
                        return Ok(s.to_owned());
                    }
                    return serde_json::from_slice::<String>(slice)
                        .map_err(|_| invalid_unique_problem());
                }
                b'\\' => {
                    has_escape = true;
                    self.pos += 1;
                    let Some(&escaped) = self.bytes.get(self.pos) else {
                        return Err(invalid_unique_problem());
                    };
                    match escaped {
                        b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => self.pos += 1,
                        b'u' => {
                            let end = self.pos + 5;
                            let Some(hex_digits) = self.bytes.get(self.pos + 1..end) else {
                                return Err(invalid_unique_problem());
                            };
                            if !hex_digits.iter().all(u8::is_ascii_hexdigit) {
                                return Err(invalid_unique_problem());
                            }
                            self.pos = end;
                        }
                        _ => return Err(invalid_unique_problem()),
                    }
                }
                0x00..=0x1f => return Err(invalid_unique_problem()),
                _ => self.pos += 1,
            }
        }
        Err(invalid_unique_problem())
    }

    fn expect_literal(&mut self, literal: &[u8]) -> Result<(), Problem> {
        if self.bytes.get(self.pos..self.pos + literal.len()) == Some(literal) {
            self.pos += literal.len();
            Ok(())
        } else {
            Err(invalid_unique_problem())
        }
    }

    fn parse_number(&mut self) -> Result<(), Problem> {
        if self.peek() == Some(b'-') {
            self.pos += 1;
        }
        match self.peek() {
            Some(b'0') => self.pos += 1,
            Some(b'1'..=b'9') => {
                self.pos += 1;
                while matches!(self.peek(), Some(b'0'..=b'9')) {
                    self.pos += 1;
                }
            }
            _ => return Err(invalid_unique_problem()),
        }
        if self.peek() == Some(b'.') {
            self.pos += 1;
            if !matches!(self.peek(), Some(b'0'..=b'9')) {
                return Err(invalid_unique_problem());
            }
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        if matches!(self.peek(), Some(b'e' | b'E')) {
            self.pos += 1;
            if matches!(self.peek(), Some(b'+' | b'-')) {
                self.pos += 1;
            }
            if !matches!(self.peek(), Some(b'0'..=b'9')) {
                return Err(invalid_unique_problem());
            }
            while matches!(self.peek(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde::Deserialize;

    #[derive(Debug, Deserialize, PartialEq, Eq)]
    #[serde(deny_unknown_fields)]
    struct SampleConfig {
        name: String,
        nested: NestedConfig,
    }

    #[derive(Debug, Deserialize, PartialEq, Eq)]
    #[serde(deny_unknown_fields)]
    struct NestedConfig {
        a: i64,
    }

    #[test]
    fn rejects_duplicate_keys_including_unicode_escaped_and_nested() {
        let limits = JsonLimits::default();
        assert!(validate_unique_json(br#"{"a":1,"a":2}"#, limits).is_err());
        assert!(validate_unique_json(br#"{"a":1,"\u0061":2}"#, limits).is_err());
        assert!(validate_unique_json(br#"{"outer":{"x":1,"x":2}}"#, limits).is_err());
        assert!(validate_unique_json(br#"[{"k":1,"k":2}]"#, limits).is_err());

        let err = decode_unique_json::<serde_json::Value>(
            br#"{"secret_token":"s3cr3t","secret_token":"other"}"#,
            limits,
        );
        let Err(problem) = err else {
            panic!("duplicate key must fail");
        };
        assert_eq!(problem.status, 400);
        assert_eq!(problem.code, "invalid_json");
        assert!(!problem.detail.contains("secret_token"));
        assert!(!problem.detail.contains("s3cr3t"));
    }

    #[test]
    fn enforces_content_type_bounds_depth_and_single_document() {
        let limits = JsonLimits {
            max_bytes: 64,
            max_depth: 3,
            max_nodes: 32,
        };
        let valid = br#"{"name":"ok","nested":{"a":7}}"#;
        let Ok(cfg) =
            decode_json_request::<SampleConfig>("application/json; charset=utf-8", valid, limits)
        else {
            panic!("valid unique json should decode");
        };
        assert_eq!(cfg.name, "ok");
        assert_eq!(cfg.nested.a, 7);

        let wrong_ct = decode_json_request::<SampleConfig>("text/plain", valid, limits);
        assert!(
            matches!(wrong_ct, Err(p) if p.status == 415 && p.code == "unsupported_media_type")
        );

        assert!(validate_unique_json(br#"{"a":1} {"b":2}"#, limits).is_err());
        assert!(validate_unique_json(br"[[[[]]]]", limits).is_err());
        assert!(validate_unique_json(&[b' '; 65], limits).is_err());
        assert!(validate_unique_json(br#"{"a":01}"#, limits).is_err());
    }
}
