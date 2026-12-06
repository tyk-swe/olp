use super::BILLING_HEADER_PREFIX;

pub(super) fn find_billing_string_span(body: &[u8]) -> Option<(usize, usize)> {
    let mut s = CchScanner::new(body);
    s.skip_ws();
    if s.peek() != Some(b'{') {
        return None;
    }
    s.pos += 1;
    loop {
        s.skip_ws();
        if s.peek().is_none() || s.peek() == Some(b'}') {
            return None;
        }
        let (ks, ke) = s.scan_string().ok()?;
        s.skip_ws();
        if !s.consume(b':') {
            return None;
        }
        s.skip_ws();
        if &body[ks..ke] == b"\"system\"" {
            return scan_system_first_billing_span(body, s.pos);
        }
        s.parse_value(false).ok()?;
        s.skip_ws();
        if !s.consume(b',') {
            return None;
        }
    }
}

fn scan_system_first_billing_span(body: &[u8], start: usize) -> Option<(usize, usize)> {
    let mut s = CchScanner::new(body);
    s.pos = start;
    s.skip_ws();
    if s.peek() == Some(b'"') {
        let (vs, ve) = s.scan_string().ok()?;
        return contains_bytes(&body[vs..ve], BILLING_HEADER_PREFIX.as_bytes()).then_some((vs, ve));
    }
    if s.peek() != Some(b'[') {
        return None;
    }
    s.pos += 1;
    s.skip_ws();
    if s.peek() != Some(b'{') {
        return None;
    }
    s.pos += 1;
    loop {
        s.skip_ws();
        if s.peek().is_none() || s.peek() == Some(b'}') {
            return None;
        }
        let (ks, ke) = s.scan_string().ok()?;
        s.skip_ws();
        if !s.consume(b':') {
            return None;
        }
        s.skip_ws();
        if &body[ks..ke] == b"\"text\"" && s.peek() == Some(b'"') {
            let (vs, ve) = s.scan_string().ok()?;
            return contains_bytes(&body[vs..ve], BILLING_HEADER_PREFIX.as_bytes())
                .then_some((vs, ve));
        }
        s.parse_value(false).ok()?;
        s.skip_ws();
        if !s.consume(b',') {
            return None;
        }
    }
}

fn contains_bytes(haystack: &[u8], needle: &[u8]) -> bool {
    !needle.is_empty() && haystack.windows(needle.len()).any(|w| w == needle)
}

pub fn normalize_cch_input(body: &[u8]) -> Result<Vec<u8>, String> {
    serde_json::from_slice::<serde::de::IgnoredAny>(body)
        .map_err(|_| "invalid JSON body".to_owned())?;
    let mut s = CchScanner::new(body);
    s.parse_value(true)?;
    s.skip_ws();
    if s.pos != body.len() {
        return Err(format!("unexpected trailing data at {}", s.pos));
    }
    s.edits.sort_by_key(|e| e.0);
    let mut out = Vec::with_capacity(body.len());
    let mut last = 0usize;
    for (start, end) in s.edits {
        if start < last || end > body.len() {
            return Err(format!("overlapping cch edit at {start}"));
        }
        out.extend_from_slice(&body[last..start]);
        last = end;
    }
    out.extend_from_slice(&body[last..]);
    Ok(out)
}

struct CchMember {
    start: usize,
    end: usize,
    comma_before: Option<usize>,
    comma_after: Option<usize>,
    excluded: bool,
}

struct CchScanner<'a> {
    body: &'a [u8],
    pos: usize,
    edits: Vec<(usize, usize)>,
}

impl<'a> CchScanner<'a> {
    const fn new(body: &'a [u8]) -> Self {
        Self {
            body,
            pos: 0,
            edits: Vec::new(),
        }
    }

    fn peek(&self) -> Option<u8> {
        self.body.get(self.pos).copied()
    }

    fn skip_ws(&mut self) {
        while let Some(b) = self.peek() {
            if matches!(b, b' ' | b'\t' | b'\r' | b'\n') {
                self.pos += 1;
            } else {
                break;
            }
        }
    }

    fn consume(&mut self, expected: u8) -> bool {
        if self.peek() == Some(expected) {
            self.pos += 1;
            true
        } else {
            false
        }
    }

    fn add_edit(&mut self, start: usize, end: usize) {
        if start < end {
            self.edits.push((start, end));
        }
    }

    fn parse_value(&mut self, collect: bool) -> Result<(), String> {
        self.skip_ws();
        match self.peek() {
            Some(b'{') => self.parse_object(collect),
            Some(b'[') => self.parse_array(collect),
            Some(b'"') => {
                self.scan_string()?;
                Ok(())
            }
            Some(_) => self.skip_literal(),
            None => Err(format!("missing JSON value at {}", self.pos)),
        }
    }

    fn parse_object(&mut self, collect: bool) -> Result<(), String> {
        self.pos += 1;
        self.skip_ws();
        if self.consume(b'}') {
            return Ok(());
        }
        let mut members = Vec::new();
        let mut comma_before = None;
        loop {
            self.skip_ws();
            let m_start = self.pos;
            let (ks, ke) = self.scan_string()?;
            self.skip_ws();
            if !self.consume(b':') {
                return Err(format!("missing colon at {}", self.pos));
            }
            self.skip_ws();
            let key = &self.body[ks..ke];
            let excluded = collect && is_cch_excluded_key(key);
            if collect && key == b"\"model\"" && self.peek() == Some(b'"') {
                let (vs, ve) = self.scan_string()?;
                self.add_edit(vs + 1, ve - 1);
            } else {
                self.parse_value(collect && !excluded)?;
            }
            let m_end = self.pos;
            self.skip_ws();
            let comma_after = self.consume(b',').then(|| self.pos - 1);
            members.push(CchMember {
                start: m_start,
                end: m_end,
                comma_before,
                comma_after,
                excluded,
            });
            if let Some(c) = comma_after {
                comma_before = Some(c);
                continue;
            }
            if !self.consume(b'}') {
                return Err(format!("missing object end at {}", self.pos));
            }
            break;
        }
        if collect {
            self.record_excluded_edits(&members);
        }
        Ok(())
    }

    fn parse_array(&mut self, collect: bool) -> Result<(), String> {
        self.pos += 1;
        self.skip_ws();
        if self.consume(b']') {
            return Ok(());
        }
        loop {
            self.parse_value(collect)?;
            self.skip_ws();
            if self.consume(b',') {
                continue;
            }
            if !self.consume(b']') {
                return Err(format!("missing array end at {}", self.pos));
            }
            return Ok(());
        }
    }

    fn record_excluded_edits(&mut self, members: &[CchMember]) {
        let mut start = 0;
        while start < members.len() {
            if !members[start].excluded {
                start += 1;
                continue;
            }
            let mut end = start;
            while end + 1 < members.len() && members[end + 1].excluded {
                end += 1;
            }
            if end + 1 < members.len() {
                if let Some(ca) = members[end].comma_after {
                    self.add_edit(members[start].start, ca + 1);
                }
            } else if start > 0 {
                if let Some(cb) = members[start].comma_before {
                    self.add_edit(cb, members[end].end);
                }
            } else {
                self.add_edit(members[start].start, members[end].end);
            }
            start = end + 1;
        }
    }

    fn scan_string(&mut self) -> Result<(usize, usize), String> {
        if self.peek() != Some(b'"') {
            return Err(format!("expected string at {}", self.pos));
        }
        let start = self.pos;
        self.pos += 1;
        while self.pos < self.body.len() {
            match self.body[self.pos] {
                b'\\' => self.pos += 2,
                b'"' => {
                    self.pos += 1;
                    return Ok((start, self.pos));
                }
                _ => self.pos += 1,
            }
        }
        Err(format!("unterminated string at {start}"))
    }

    fn skip_literal(&mut self) -> Result<(), String> {
        let start = self.pos;
        while let Some(b) = self.peek() {
            if matches!(b, b',' | b'}' | b']' | b' ' | b'\t' | b'\r' | b'\n') {
                break;
            }
            self.pos += 1;
        }
        if self.pos == start {
            Err(format!("missing literal at {start}"))
        } else {
            Ok(())
        }
    }
}

fn is_cch_excluded_key(key: &[u8]) -> bool {
    matches!(
        key,
        b"\"max_tokens\"" | b"\"fallbacks\"" | b"\"fallback_credit_token\""
    )
}
