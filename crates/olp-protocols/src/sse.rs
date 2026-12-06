use std::io::Read;

use thiserror::Error;

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct SseFrame {
    pub event: Option<String>,
    pub data: String,
    pub id: Option<String>,
    pub retry_ms: Option<u64>,
    pub control: bool,
}

impl SseFrame {
    pub fn data_only(data: impl Into<String>) -> Self {
        Self {
            event: None,
            data: data.into(),
            id: None,
            retry_ms: None,
            control: false,
        }
    }

    pub fn named(event: impl Into<String>, data: impl Into<String>) -> Self {
        Self {
            event: Some(event.into()),
            data: data.into(),
            id: None,
            retry_ms: None,
            control: false,
        }
    }

    pub fn encode(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(self.data.len() + 32);
        let push_field = |buf: &mut Vec<u8>, name: &str, value: &str| {
            buf.extend_from_slice(name.as_bytes());
            if !value.is_empty() {
                buf.push(b':');
                if value.starts_with(' ') {
                    buf.push(b' ');
                }
                buf.extend_from_slice(value.as_bytes());
            }
            buf.push(b'\n');
        };
        if let Some(event) = self.event.as_deref() {
            push_field(&mut out, "event", event);
        }
        if let Some(id) = self.id.as_deref() {
            push_field(&mut out, "id", id);
        }
        if let Some(retry) = self.retry_ms {
            push_field(&mut out, "retry", &retry.to_string());
        }
        if !self.control {
            for line in self.data.split('\n') {
                push_field(&mut out, "data", line);
            }
        }
        out.push(b'\n');
        out
    }
}

#[derive(Debug, Error)]
pub enum SseError {
    #[error("SSE event limit must be positive")]
    InvalidLimit,
    #[error("SSE event exceeds byte limit")]
    EventTooLarge,
    #[error("invalid UTF-8 in SSE stream")]
    InvalidUtf8,
    #[error("replacement crosses SSE data lines")]
    ReplacementCrossesLines,
    #[error("I/O error reading SSE stream: {0}")]
    Io(#[from] std::io::Error),
}

pub fn decode_all<R: Read>(reader: R, max_event_bytes: usize) -> Result<Vec<SseFrame>, SseError> {
    let mut decoder = SseDecoder::new(reader, max_event_bytes)?;
    let mut frames = Vec::new();
    while let Some(frame) = decoder.next_event()? {
        frames.push(frame);
    }
    Ok(frames)
}

pub fn decode_slice(data: &[u8], max_event_bytes: usize) -> Result<Vec<SseFrame>, SseError> {
    decode_all(data, max_event_bytes)
}

pub struct SseDecoder<R> {
    lines: LineReader<R>,
    last_id: Option<String>,
    comments: Vec<String>,
}

impl<R: Read> SseDecoder<R> {
    pub fn new(reader: R, max_event_bytes: usize) -> Result<Self, SseError> {
        if max_event_bytes == 0 {
            return Err(SseError::InvalidLimit);
        }
        Ok(Self {
            lines: LineReader::new(reader, max_event_bytes),
            last_id: None,
            comments: Vec::new(),
        })
    }

    pub fn take_comments(&mut self) -> Vec<String> {
        std::mem::take(&mut self.comments)
    }

    pub fn next_event(&mut self) -> Result<Option<SseFrame>, SseError> {
        while let Some(mut frame) = self.next_frame()? {
            if !frame.control {
                frame.id.clone_from(&self.last_id);
                return Ok(Some(frame));
            }
        }
        Ok(None)
    }

    pub fn next_frame(&mut self) -> Result<Option<SseFrame>, SseError> {
        let mut event: Option<String> = None;
        let mut id: Option<String> = None;
        let mut retry: Option<u64> = None;
        let mut data = String::new();
        let mut has_data = false;

        while let Some(raw_line) = self.lines.next_line()? {
            let line = std::str::from_utf8(&raw_line.content).map_err(|_| SseError::InvalidUtf8)?;
            if line.is_empty() {
                if has_data || event.is_some() || id.is_some() || retry.is_some() {
                    return Ok(Some(SseFrame {
                        event,
                        data,
                        id,
                        retry_ms: retry,
                        control: !has_data,
                    }));
                }
                event = None;
                retry = None;
                continue;
            }
            if line.starts_with(':') {
                self.comments.push(line.to_owned());
                continue;
            }
            let (name, field) = match line.split_once(':') {
                Some((n, f)) => (n, f.strip_prefix(' ').unwrap_or(f)),
                None => (line, ""),
            };
            match name {
                "data" => {
                    if has_data {
                        data.push('\n');
                    }
                    data.push_str(field);
                    has_data = true;
                }
                "event" => {
                    event = if field.is_empty() {
                        None
                    } else {
                        Some(field.to_owned())
                    };
                }
                "id" => {
                    if !field.as_bytes().contains(&0) {
                        id = Some(field.to_owned());
                        self.last_id.clone_from(&id);
                    }
                }
                "retry" => {
                    if !field.is_empty()
                        && field.bytes().all(|b| b.is_ascii_digit())
                        && let Ok(ms) = field.parse::<u64>()
                    {
                        retry = Some(ms);
                    }
                }
                _ => {}
            }
        }
        Ok(None)
    }
}

#[derive(Debug, Clone, Copy)]
struct DataRange {
    start: usize,
    end: usize,
    wire_start: usize,
}

#[derive(Debug, Clone)]
pub struct RawSseFrame {
    pub bytes: Vec<u8>,
    pub data: Vec<u8>,
    pub has_data: bool,
    ranges: Vec<DataRange>,
}

impl RawSseFrame {
    pub fn replace_data(
        &self,
        start: usize,
        end: usize,
        replacement: &[u8],
    ) -> Result<Vec<u8>, SseError> {
        if start > end {
            return Err(SseError::ReplacementCrossesLines);
        }
        let part = self
            .ranges
            .iter()
            .find(|r| start >= r.start && end <= r.end)
            .ok_or(SseError::ReplacementCrossesLines)?;
        let wire_start = part.wire_start + (start - part.start);
        let wire_end = part.wire_start + (end - part.start);
        let mut out =
            Vec::with_capacity(self.bytes.len() - (wire_end - wire_start) + replacement.len());
        out.extend_from_slice(&self.bytes[..wire_start]);
        out.extend_from_slice(replacement);
        out.extend_from_slice(&self.bytes[wire_end..]);
        Ok(out)
    }
}

pub struct RawSseDecoder<R> {
    lines: LineReader<R>,
    wire: Vec<u8>,
    data: Vec<u8>,
    ranges: Vec<DataRange>,
}

impl<R: Read> RawSseDecoder<R> {
    pub fn new(reader: R, max_event_bytes: usize) -> Result<Self, SseError> {
        if max_event_bytes == 0 {
            return Err(SseError::InvalidLimit);
        }
        Ok(Self {
            lines: LineReader::new(reader, max_event_bytes),
            wire: Vec::new(),
            data: Vec::new(),
            ranges: Vec::new(),
        })
    }

    fn take(&mut self, has_data: bool) -> RawSseFrame {
        RawSseFrame {
            bytes: std::mem::take(&mut self.wire),
            data: std::mem::take(&mut self.data),
            has_data,
            ranges: std::mem::take(&mut self.ranges),
        }
    }

    pub fn next_frame(&mut self) -> Result<Option<RawSseFrame>, SseError> {
        while let Some(line) = self.lines.next_line()? {
            if std::str::from_utf8(&line.content).is_err() {
                return Err(SseError::InvalidUtf8);
            }
            let wire_line_start = self.wire.len();
            self.wire.extend_from_slice(&line.wire);
            if line.content.is_empty() {
                let has_data = !self.ranges.is_empty();
                return Ok(Some(self.take(has_data)));
            }
            let (name, value) = match line.content.iter().position(|&b| b == b':') {
                Some(idx) => (&line.content[..idx], &line.content[idx + 1..]),
                None => (line.content.as_slice(), &[][..]),
            };
            if name != b"data" {
                if self.ranges.is_empty() {
                    return Ok(Some(self.take(false)));
                }
                continue;
            }
            let content = value.strip_prefix(b" ").unwrap_or(value);
            if !self.ranges.is_empty() {
                self.data.push(b'\n');
            }
            let start = self.data.len();
            let offset_in_line = line.content.len() - content.len();
            let wire_start = wire_line_start + line.bom_len + offset_in_line;
            self.data.extend_from_slice(content);
            self.ranges.push(DataRange {
                start,
                end: self.data.len(),
                wire_start,
            });
        }
        if !self.wire.is_empty() {
            return Ok(Some(self.take(false)));
        }
        Ok(None)
    }
}

struct WireLine {
    content: Vec<u8>,
    wire: Vec<u8>,
    bom_len: usize,
}

struct LineReader<R> {
    reader: R,
    max_event_bytes: usize,
    buf: Vec<u8>,
    pos: usize,
    eof: bool,
    first: bool,
    event_bytes: usize,
}

impl<R: Read> LineReader<R> {
    fn new(reader: R, max_event_bytes: usize) -> Self {
        Self {
            reader,
            max_event_bytes,
            buf: Vec::new(),
            pos: 0,
            eof: false,
            first: true,
            event_bytes: 0,
        }
    }

    fn fill(&mut self) -> Result<bool, SseError> {
        if self.eof {
            return Ok(false);
        }
        if self.pos > 0 {
            self.buf.drain(..self.pos);
            self.pos = 0;
        }
        let mut chunk = [0u8; 4096];
        let n = self.reader.read(&mut chunk)?;
        if n == 0 {
            self.eof = true;
            return Ok(false);
        }
        self.buf.extend_from_slice(&chunk[..n]);
        Ok(true)
    }

    fn next_line(&mut self) -> Result<Option<WireLine>, SseError> {
        let mut bom_len = 0usize;
        if self.first {
            while !self.eof && self.buf.len() - self.pos < 3 {
                self.fill()?;
            }
            if self.buf[self.pos..].starts_with(&[0xEF, 0xBB, 0xBF]) {
                bom_len = 3;
            }
            self.first = false;
        }
        let start = self.pos;
        let content_start = start + bom_len;
        let mut scan = content_start;
        loop {
            if let Some(rel) = self.buf[scan..]
                .iter()
                .position(|&b| b == b'\r' || b == b'\n')
            {
                let nl = scan + rel;
                let mut end = nl + 1;
                if self.buf[nl] == b'\r' {
                    if end == self.buf.len() && !self.eof {
                        self.fill()?;
                    }
                    if self.buf.get(end) == Some(&b'\n') {
                        end += 1;
                    }
                }
                let wire_len = end - content_start;
                if wire_len > self.max_event_bytes.saturating_sub(self.event_bytes) {
                    return Err(SseError::EventTooLarge);
                }
                let content = self.buf[content_start..nl].to_vec();
                let wire = self.buf[start..end].to_vec();
                self.pos = end;
                if content.is_empty() {
                    self.event_bytes = 0;
                } else {
                    self.event_bytes += wire_len;
                }
                return Ok(Some(WireLine {
                    content,
                    wire,
                    bom_len,
                }));
            }
            let pending = self.buf.len() - content_start;
            if pending > self.max_event_bytes.saturating_sub(self.event_bytes) {
                return Err(SseError::EventTooLarge);
            }
            scan = self.buf.len();
            if !self.fill()? {
                if self.pos >= self.buf.len() {
                    return Ok(None);
                }
                let content = self.buf[content_start..].to_vec();
                let wire = self.buf[start..].to_vec();
                self.pos = self.buf.len();
                return Ok(Some(WireLine {
                    content,
                    wire,
                    bom_len,
                }));
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decodes_bom_crlf_comments_ids_retry_and_multiline_data() {
        let input = "\u{FEFF}:keepalive\r\nevent: msg\r\nid: 42\r\nretry: 1500\r\ndata: line1\r\ndata:  line2\r\n\r\ndata: second\n\n";
        let mut dec = SseDecoder::new(input.as_bytes(), 1024).expect("decoder");
        let first = dec.next_event().expect("read").expect("first");
        assert_eq!(first.event.as_deref(), Some("msg"));
        assert_eq!(first.id.as_deref(), Some("42"));
        assert_eq!(first.retry_ms, Some(1500));
        assert_eq!(first.data, "line1\n line2");
        assert_eq!(dec.take_comments(), vec![":keepalive"]);

        let second = dec.next_event().expect("read").expect("second");
        assert_eq!(second.id.as_deref(), Some("42"));
        assert_eq!(second.data, "second");

        let reencoded = first.encode();
        let roundtrip = decode_slice(&reencoded, 1024).expect("roundtrip");
        assert_eq!(roundtrip, vec![first]);
    }

    #[test]
    fn enforces_max_event_bytes_and_raw_replace() {
        let oversized = format!("data: {}\n\n", "a".repeat(64));
        let err = decode_slice(oversized.as_bytes(), 32).expect_err("too large");
        assert!(matches!(err, SseError::EventTooLarge));

        let raw = b"event: delta\ndata: {\"text\":\"secret\"}\n\n";
        let mut rdec = RawSseDecoder::new(&raw[..], 1024).expect("raw dec");
        let f1 = rdec.next_frame().expect("f1").expect("some");
        assert!(!f1.has_data);
        let f2 = rdec.next_frame().expect("f2").expect("some");
        assert!(f2.has_data);
        let replaced = f2.replace_data(9, 15, b"******").expect("replace");
        assert_eq!(replaced, b"data: {\"text\":\"******\"}\n\n");
    }
}
