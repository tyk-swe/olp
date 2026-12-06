use crate::scim::document::ScimError;
use crate::scim::filter::{
    AttributePath, CompareOp, CompareValue, FilterExpr, LogicalOp, MAX_EVAL_DEPTH, PatchPath,
    bounded_expression,
};

pub fn parse_filter(raw: &str) -> Result<FilterExpr, ScimError> {
    if !bounded_expression(raw) {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "The filter is too large or deeply nested.",
        ));
    }
    let mut parser = Parser::new(raw);
    let expr = parser
        .parse_or(0, true)
        .map_err(|()| ScimError::fail(400, "invalidFilter", "The SCIM filter is invalid."))?;
    parser.skip_ws();
    if !parser.is_eof() {
        return Err(ScimError::fail(
            400,
            "invalidFilter",
            "The SCIM filter is invalid.",
        ));
    }
    Ok(expr)
}

pub fn parse_path(raw: &str) -> Result<PatchPath, ScimError> {
    if !bounded_expression(raw) {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "The PATCH path is too complex.",
        ));
    }
    let mut parser = Parser::new(raw);
    parser.skip_ws();
    let attr_path = parser
        .parse_attr_path()
        .map_err(|()| ScimError::fail(400, "invalidPath", "The PATCH path is invalid."))?;
    let (value_filter, sub_attribute) = parser
        .parse_optional_value_filter(&attr_path)
        .map_err(|()| ScimError::fail(400, "invalidPath", "The PATCH path is invalid."))?;
    parser.skip_ws();
    if !parser.is_eof() {
        return Err(ScimError::fail(
            400,
            "invalidPath",
            "The PATCH path is invalid.",
        ));
    }
    Ok(PatchPath {
        attr_path,
        value_filter,
        sub_attribute,
    })
}

struct Parser<'a> {
    input: &'a str,
    bytes: &'a [u8],
    pos: usize,
}

impl<'a> Parser<'a> {
    const fn new(input: &'a str) -> Self {
        Self {
            input,
            bytes: input.as_bytes(),
            pos: 0,
        }
    }

    const fn is_eof(&self) -> bool {
        self.pos >= self.bytes.len()
    }

    fn peek_byte(&self) -> Option<u8> {
        self.bytes.get(self.pos).copied()
    }

    fn skip_ws(&mut self) {
        while let Some(b) = self.peek_byte() {
            if matches!(b, b' ' | b'\t' | b'\r' | b'\n') {
                self.pos += 1;
            } else {
                break;
            }
        }
    }

    fn parse_optional_value_filter(
        &mut self,
        attr_path: &AttributePath,
    ) -> Result<(Option<Box<FilterExpr>>, Option<String>), ()> {
        if self.peek_byte() != Some(b'[') {
            return Ok((None, None));
        }
        if attr_path.sub_attribute.is_some() {
            return Err(());
        }
        self.pos += 1;
        let inner = self.parse_or(1, false)?;
        self.skip_ws();
        if self.peek_byte() != Some(b']') {
            return Err(());
        }
        self.pos += 1;
        let sub_attribute = if self.peek_byte() == Some(b'.') {
            self.pos += 1;
            Some(self.parse_attr_name()?)
        } else {
            None
        };
        Ok((Some(Box::new(inner)), sub_attribute))
    }

    fn parse_or(&mut self, depth: usize, allow_value_path: bool) -> Result<FilterExpr, ()> {
        let mut left = self.parse_and(depth, allow_value_path)?;
        loop {
            let saved = self.pos;
            self.skip_ws();
            if self.consume_keyword("or") && self.has_token_boundary() {
                let right = self.parse_and(depth, allow_value_path)?;
                left = FilterExpr::Logical {
                    op: LogicalOp::Or,
                    left: Box::new(left),
                    right: Box::new(right),
                };
            } else {
                self.pos = saved;
                return Ok(left);
            }
        }
    }

    fn parse_and(&mut self, depth: usize, allow_value_path: bool) -> Result<FilterExpr, ()> {
        let mut left = self.parse_primary(depth, allow_value_path)?;
        loop {
            let saved = self.pos;
            self.skip_ws();
            if self.consume_keyword("and") && self.has_token_boundary() {
                let right = self.parse_primary(depth, allow_value_path)?;
                left = FilterExpr::Logical {
                    op: LogicalOp::And,
                    left: Box::new(left),
                    right: Box::new(right),
                };
            } else {
                self.pos = saved;
                return Ok(left);
            }
        }
    }

    fn parse_primary(&mut self, depth: usize, allow_value_path: bool) -> Result<FilterExpr, ()> {
        if depth > MAX_EVAL_DEPTH {
            return Err(());
        }
        self.skip_ws();
        if let Some(negated) = self.try_parse_not(depth, allow_value_path)? {
            return Ok(negated);
        }
        if self.peek_byte() == Some(b'(') {
            return self.parse_grouped(depth, allow_value_path);
        }
        let attr_path = self.parse_attr_path()?;
        if allow_value_path && self.peek_byte() == Some(b'[') {
            self.pos += 1;
            let value_filter = self.parse_or(depth + 1, false)?;
            self.skip_ws();
            if self.peek_byte() != Some(b']') {
                return Err(());
            }
            self.pos += 1;
            return Ok(FilterExpr::ValuePath {
                attr_path,
                value_filter: Box::new(value_filter),
            });
        }
        self.require_ws()?;
        let op = self.parse_compare_op()?;
        if op == CompareOp::Pr {
            return Ok(FilterExpr::Attribute {
                attr_path,
                op,
                value: None,
            });
        }
        self.require_ws()?;
        let value = self.parse_compare_value()?;
        Ok(FilterExpr::Attribute {
            attr_path,
            op,
            value: Some(value),
        })
    }

    fn try_parse_not(
        &mut self,
        depth: usize,
        allow_value_path: bool,
    ) -> Result<Option<FilterExpr>, ()> {
        let saved = self.pos;
        if !self.consume_keyword("not") || !self.has_not_boundary() {
            self.pos = saved;
            return Ok(None);
        }
        self.skip_ws();
        if self.peek_byte() != Some(b'(') {
            return Err(());
        }
        let inner = self.parse_grouped(depth, allow_value_path)?;
        Ok(Some(FilterExpr::Not(Box::new(inner))))
    }

    fn parse_grouped(&mut self, depth: usize, allow_value_path: bool) -> Result<FilterExpr, ()> {
        self.pos += 1;
        let inner = self.parse_or(depth + 1, allow_value_path)?;
        self.skip_ws();
        if self.peek_byte() != Some(b')') {
            return Err(());
        }
        self.pos += 1;
        Ok(inner)
    }

    fn require_ws(&mut self) -> Result<(), ()> {
        let start = self.pos;
        self.skip_ws();
        if self.pos == start { Err(()) } else { Ok(()) }
    }

    fn consume_keyword(&mut self, kw: &str) -> bool {
        let end = self.pos + kw.len();
        let Some(slice) = self.input.get(self.pos..end) else {
            return false;
        };
        if slice.eq_ignore_ascii_case(kw) {
            self.pos = end;
            true
        } else {
            false
        }
    }

    fn has_token_boundary(&self) -> bool {
        matches!(
            self.peek_byte(),
            Some(b' ' | b'\t' | b'\r' | b'\n' | b'(' | b')' | b']')
        )
    }

    fn has_not_boundary(&self) -> bool {
        matches!(self.peek_byte(), Some(b' ' | b'\t' | b'\r' | b'\n' | b'('))
    }

    fn parse_attr_path(&mut self) -> Result<AttributePath, ()> {
        let start = self.pos;
        while let Some(b) = self.peek_byte() {
            if b.is_ascii_alphanumeric() || matches!(b, b':' | b'.' | b'-' | b'_' | b'$') {
                self.pos += 1;
            } else {
                break;
            }
        }
        let token = &self.input[start..self.pos];
        if token.is_empty() {
            return Err(());
        }
        let (uri_prefix, rest) = if let Some(idx) = token.rfind(':') {
            let prefix = &token[..idx];
            if !is_valid_uri_prefix(prefix) {
                return Err(());
            }
            (Some(prefix.to_owned()), &token[idx + 1..])
        } else {
            (None, token)
        };
        let (attribute_name, sub_attribute) = if let Some((head, tail)) = rest.split_once('.') {
            if tail.contains('.') || !is_valid_attr_name(head) || !is_valid_attr_name(tail) {
                return Err(());
            }
            (head.to_owned(), Some(tail.to_owned()))
        } else {
            if !is_valid_attr_name(rest) {
                return Err(());
            }
            (rest.to_owned(), None)
        };
        Ok(AttributePath {
            uri_prefix,
            attribute_name,
            sub_attribute,
        })
    }

    fn parse_attr_name(&mut self) -> Result<String, ()> {
        let start = self.pos;
        while let Some(b) = self.peek_byte() {
            if b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'$') {
                self.pos += 1;
            } else {
                break;
            }
        }
        let token = &self.input[start..self.pos];
        if !is_valid_attr_name(token) {
            return Err(());
        }
        Ok(token.to_owned())
    }

    fn parse_compare_op(&mut self) -> Result<CompareOp, ()> {
        let start = self.pos;
        while let Some(b) = self.peek_byte() {
            if b.is_ascii_alphabetic() {
                self.pos += 1;
            } else {
                break;
            }
        }
        let op = match self.input[start..self.pos].to_ascii_lowercase().as_str() {
            "pr" => CompareOp::Pr,
            "eq" => CompareOp::Eq,
            "ne" => CompareOp::Ne,
            "co" => CompareOp::Co,
            "sw" => CompareOp::Sw,
            "ew" => CompareOp::Ew,
            "gt" => CompareOp::Gt,
            "ge" => CompareOp::Ge,
            "lt" => CompareOp::Lt,
            "le" => CompareOp::Le,
            _ => return Err(()),
        };
        if op == CompareOp::Pr {
            if !self.is_eof() && !self.has_token_boundary() {
                return Err(());
            }
        } else if !matches!(self.peek_byte(), Some(b' ' | b'\t' | b'\r' | b'\n')) {
            return Err(());
        }
        Ok(op)
    }

    fn parse_compare_value(&mut self) -> Result<CompareValue, ()> {
        match self.peek_byte() {
            Some(b'"') => self.parse_string().map(CompareValue::String),
            Some(b'-' | b'0'..=b'9') => self.parse_number().map(CompareValue::Number),
            Some(_) => self.parse_literal_value(),
            None => Err(()),
        }
    }

    fn parse_literal_value(&mut self) -> Result<CompareValue, ()> {
        let start = self.pos;
        while let Some(b) = self.peek_byte() {
            if b.is_ascii_alphabetic() {
                self.pos += 1;
            } else {
                break;
            }
        }
        if !self.is_eof() && !self.has_token_boundary() {
            return Err(());
        }
        match self.input[start..self.pos].to_ascii_lowercase().as_str() {
            "true" => Ok(CompareValue::Bool(true)),
            "false" => Ok(CompareValue::Bool(false)),
            "null" => Ok(CompareValue::Null),
            _ => Err(()),
        }
    }

    fn parse_string(&mut self) -> Result<String, ()> {
        let start = self.pos;
        self.pos += 1;
        while let Some(b) = self.peek_byte() {
            match b {
                b'"' => {
                    self.pos += 1;
                    return serde_json::from_str::<String>(&self.input[start..self.pos])
                        .map_err(|_| ());
                }
                b'\\' => {
                    self.pos += 1;
                    if self.is_eof() {
                        return Err(());
                    }
                    self.pos += 1;
                }
                0x00..=0x1f => return Err(()),
                _ => self.pos += 1,
            }
        }
        Err(())
    }

    fn parse_number(&mut self) -> Result<String, ()> {
        let start = self.pos;
        if self.peek_byte() == Some(b'-') {
            self.pos += 1;
        }
        match self.peek_byte() {
            Some(b'0') => self.pos += 1,
            Some(b'1'..=b'9') => {
                self.pos += 1;
                while matches!(self.peek_byte(), Some(b'0'..=b'9')) {
                    self.pos += 1;
                }
            }
            _ => return Err(()),
        }
        if self.peek_byte() == Some(b'.') {
            self.pos += 1;
            if !matches!(self.peek_byte(), Some(b'0'..=b'9')) {
                return Err(());
            }
            while matches!(self.peek_byte(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        if matches!(self.peek_byte(), Some(b'e' | b'E')) {
            self.pos += 1;
            if matches!(self.peek_byte(), Some(b'+' | b'-')) {
                self.pos += 1;
            }
            if !matches!(self.peek_byte(), Some(b'0'..=b'9')) {
                return Err(());
            }
            while matches!(self.peek_byte(), Some(b'0'..=b'9')) {
                self.pos += 1;
            }
        }
        if !self.is_eof() && !self.has_token_boundary() {
            return Err(());
        }
        Ok(self.input[start..self.pos].to_owned())
    }
}

fn is_valid_uri_prefix(prefix: &str) -> bool {
    let bytes = prefix.as_bytes();
    !bytes.is_empty()
        && bytes[0].is_ascii_alphabetic()
        && bytes
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b':' | b'.' | b'-' | b'_'))
}

fn is_valid_attr_name(name: &str) -> bool {
    let bytes = name.as_bytes();
    let Some(&first) = bytes.first() else {
        return false;
    };
    if first == b'$' {
        return name == "$ref";
    }
    first.is_ascii_alphabetic()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
}
