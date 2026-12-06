use std::collections::HashSet;

use super::document::{
    DocumentInner, Kind, Limits, MemberSlot, Node, OifDocument, SourceError, Span,
};

const SEEN_SET_THRESHOLD: usize = 16;

pub(crate) fn parse_str(raw: &str, limits: Limits) -> Result<OifDocument, SourceError> {
    if raw.len() > limits.max_bytes || u32::try_from(raw.len()).is_err() {
        return Err(SourceError::new("byte_limit", 0));
    }
    let mut parser = Parser::new(raw, limits);
    parser.parse_value(0)?;
    parser.skip_space();
    if parser.at != raw.len() {
        return Err(parser.fail("trailing_data"));
    }
    Ok(OifDocument::from_inner(DocumentInner {
        raw: raw.to_owned(),
        nodes: parser.nodes,
        members: parser.members,
        elements: parser.elements,
        limits,
    }))
}

struct Parser<'a> {
    raw: &'a str,
    bytes: &'a [u8],
    at: usize,
    limits: Limits,
    nodes: Vec<Node>,
    members: Vec<MemberSlot>,
    elements: Vec<u32>,
}

impl<'a> Parser<'a> {
    fn new(raw: &'a str, limits: Limits) -> Self {
        Self {
            raw,
            bytes: raw.as_bytes(),
            at: 0,
            limits,
            nodes: Vec::with_capacity(16),
            members: Vec::with_capacity(16),
            elements: Vec::with_capacity(8),
        }
    }

    const fn fail(&self, code: &'static str) -> SourceError {
        SourceError::new(code, self.at)
    }

    fn skip_space(&mut self) {
        while self.at < self.bytes.len() {
            match self.bytes[self.at] {
                b' ' | b'\n' | b'\r' | b'\t' => self.at += 1,
                _ => break,
            }
        }
    }

    fn take(&mut self, expected: u8) -> bool {
        if self.bytes.get(self.at) == Some(&expected) {
            self.at += 1;
            true
        } else {
            false
        }
    }

    fn take_literal(&mut self, lit: &[u8]) -> bool {
        if self.bytes[self.at..].starts_with(lit) {
            self.at += lit.len();
            true
        } else {
            false
        }
    }

    fn parse_value(&mut self, depth: usize) -> Result<u32, SourceError> {
        self.skip_space();
        if depth > self.limits.max_depth {
            return Err(self.fail("depth_limit"));
        }
        if self.nodes.len() >= self.limits.max_nodes {
            return Err(self.fail("node_limit"));
        }
        let Some(&lead) = self.bytes.get(self.at) else {
            return Err(self.fail("unexpected_end"));
        };
        let index = u32::try_from(self.nodes.len()).map_err(|_| self.fail("node_limit"))?;
        let start = self.at;
        self.nodes.push(Node {
            span: Span::new(start, start),
            child_start: 0,
            child_len: 0,
            kind: Kind::Absent,
        });
        let (kind, child_start, child_len) = self.parse_value_body(lead, depth)?;
        self.nodes[index as usize] = Node {
            span: Span::new(start, self.at),
            child_start,
            child_len,
            kind,
        };
        Ok(index)
    }

    fn parse_value_body(
        &mut self,
        lead: u8,
        depth: usize,
    ) -> Result<(Kind, u32, u32), SourceError> {
        match lead {
            b'{' => {
                let (cs, cl) = self.parse_object(depth)?;
                Ok((Kind::Object, cs, cl))
            }
            b'[' => {
                let (cs, cl) = self.parse_array(depth)?;
                Ok((Kind::Array, cs, cl))
            }
            b'"' => {
                self.parse_string()?;
                Ok((Kind::String, 0, 0))
            }
            b'n' => self.expect_literal(b"null", Kind::Null),
            b't' => self.expect_literal(b"true", Kind::Boolean),
            b'f' => self.expect_literal(b"false", Kind::Boolean),
            _ => {
                self.parse_number()?;
                Ok((Kind::Number, 0, 0))
            }
        }
    }

    fn expect_literal(&mut self, lit: &[u8], kind: Kind) -> Result<(Kind, u32, u32), SourceError> {
        if !self.take_literal(lit) {
            return Err(self.fail("invalid_literal"));
        }
        Ok((kind, 0, 0))
    }

    fn parse_object(&mut self, depth: usize) -> Result<(u32, u32), SourceError> {
        self.at += 1;
        self.skip_space();
        if self.take(b'}') {
            return Ok((0, 0));
        }
        let mut local: Vec<MemberSlot> = Vec::with_capacity(8);
        let mut seen: Option<HashSet<String>> = None;
        loop {
            self.skip_space();
            let key_start = self.at;
            self.parse_string()?;
            let key_end = self.at;
            let raw_body = &self.raw[key_start + 1..key_end - 1];
            let name = if raw_body.as_bytes().contains(&b'\\') {
                serde_json::from_str::<String>(&self.raw[key_start..key_end])
                    .map_err(|_| self.fail("invalid_escape"))?
            } else {
                raw_body.to_owned()
            };
            check_duplicate_key(&local, &mut seen, &name)
                .map_err(|()| self.fail("duplicate_key"))?;
            self.skip_space();
            if !self.take(b':') {
                return Err(self.fail("expected_colon"));
            }
            let child = self.parse_value(depth + 1)?;
            local.push(MemberSlot {
                name,
                key_span: Span::new(key_start, key_end),
                index: child,
            });
            self.skip_space();
            if self.take(b'}') {
                let start =
                    u32::try_from(self.members.len()).map_err(|_| self.fail("node_limit"))?;
                let count = u32::try_from(local.len()).map_err(|_| self.fail("node_limit"))?;
                self.members.extend(local);
                return Ok((start, count));
            }
            if !self.take(b',') {
                return Err(self.fail("expected_object_end"));
            }
        }
    }

    fn parse_array(&mut self, depth: usize) -> Result<(u32, u32), SourceError> {
        self.at += 1;
        self.skip_space();
        if self.take(b']') {
            return Ok((0, 0));
        }
        let mut local: Vec<u32> = Vec::with_capacity(8);
        loop {
            let child = self.parse_value(depth + 1)?;
            local.push(child);
            self.skip_space();
            if self.take(b']') {
                let start =
                    u32::try_from(self.elements.len()).map_err(|_| self.fail("node_limit"))?;
                let count = u32::try_from(local.len()).map_err(|_| self.fail("node_limit"))?;
                self.elements.extend(local);
                return Ok((start, count));
            }
            if !self.take(b',') {
                return Err(self.fail("expected_array_end"));
            }
        }
    }

    fn parse_string(&mut self) -> Result<(), SourceError> {
        if !self.take(b'"') {
            return Err(self.fail("expected_string"));
        }
        while self.at < self.bytes.len() {
            let c = self.bytes[self.at];
            self.at += 1;
            if c == b'"' {
                return Ok(());
            }
            if c < 0x20 {
                return Err(self.fail("string_control_character"));
            }
            if c == b'\\' {
                self.parse_escape()?;
            }
        }
        Err(self.fail("unterminated_string"))
    }

    fn parse_escape(&mut self) -> Result<(), SourceError> {
        let Some(&c) = self.bytes.get(self.at) else {
            return Err(self.fail("invalid_escape"));
        };
        self.at += 1;
        match c {
            b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => Ok(()),
            b'u' => self.parse_unicode_escape(),
            _ => Err(self.fail("invalid_escape")),
        }
    }

    fn parse_unicode_escape(&mut self) -> Result<(), SourceError> {
        let code = self.parse_hex4()?;
        if (0xDC00..=0xDFFF).contains(&code) {
            return Err(self.fail("unpaired_surrogate"));
        }
        if (0xD800..=0xDBFF).contains(&code) {
            if !self.take(b'\\') || !self.take(b'u') {
                return Err(self.fail("unpaired_surrogate"));
            }
            let low = self.parse_hex4()?;
            if !(0xDC00..=0xDFFF).contains(&low) {
                return Err(self.fail("unpaired_surrogate"));
            }
        }
        Ok(())
    }

    fn parse_hex4(&mut self) -> Result<u16, SourceError> {
        if self.bytes.len().saturating_sub(self.at) < 4 {
            return Err(self.fail("invalid_unicode_escape"));
        }
        let slice = &self.raw[self.at..self.at + 4];
        let val =
            u16::from_str_radix(slice, 16).map_err(|_| self.fail("invalid_unicode_escape"))?;
        self.at += 4;
        Ok(val)
    }

    fn parse_digits(&mut self) -> usize {
        let start = self.at;
        while self.at < self.bytes.len() && self.bytes[self.at].is_ascii_digit() {
            self.at += 1;
        }
        self.at - start
    }

    fn parse_number(&mut self) -> Result<(), SourceError> {
        self.take(b'-');
        let Some(&lead) = self.bytes.get(self.at) else {
            return Err(self.fail("invalid_number"));
        };
        if !self.take(b'0') {
            if !matches!(lead, b'1'..=b'9') {
                return Err(self.fail("invalid_number"));
            }
            self.parse_digits();
        }
        if self.take(b'.') && self.parse_digits() == 0 {
            return Err(self.fail("invalid_number"));
        }
        if (self.take(b'e') || self.take(b'E')) && {
            let _ = self.take(b'+') || self.take(b'-');
            self.parse_digits() == 0
        } {
            return Err(self.fail("invalid_number"));
        }
        Ok(())
    }
}

fn check_duplicate_key(
    local: &[MemberSlot],
    seen: &mut Option<HashSet<String>>,
    name: &str,
) -> Result<(), ()> {
    if let Some(set) = seen.as_mut() {
        if !set.insert(name.to_owned()) {
            return Err(());
        }
        return Ok(());
    }
    if local.iter().any(|m| m.name == name) {
        return Err(());
    }
    if local.len() == SEEN_SET_THRESHOLD {
        let mut set = HashSet::with_capacity(SEEN_SET_THRESHOLD * 2);
        for m in local {
            set.insert(m.name.clone());
        }
        set.insert(name.to_owned());
        *seen = Some(set);
    }
    Ok(())
}
