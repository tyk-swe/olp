use std::io::{self, BufRead, BufReader, Read};

#[derive(Debug, thiserror::Error)]
pub enum CsvError {
    #[error("csv io error: {0}")]
    Io(#[from] io::Error),
    #[error("csv parse error: {0}")]
    Parse(&'static str),
}

pub struct CsvReader<R> {
    reader: BufReader<R>,
    expected_fields: Option<usize>,
    buf: Vec<u8>,
}

impl<R: Read> CsvReader<R> {
    pub fn new(reader: R) -> Self {
        Self {
            reader: BufReader::new(reader),
            expected_fields: None,
            buf: Vec::new(),
        }
    }

    pub fn read_record(&mut self) -> Result<Option<Vec<String>>, CsvError> {
        loop {
            self.buf.clear();
            let n = self.reader.read_until(b'\n', &mut self.buf)?;
            if n == 0 {
                return Ok(None);
            }
            if is_blank_line(&self.buf) {
                continue;
            }
            let record = self.parse_record()?;
            match self.expected_fields {
                None => self.expected_fields = Some(record.len()),
                Some(expected) if record.len() != expected => {
                    return Err(CsvError::Parse("wrong number of fields"));
                }
                Some(_) => {}
            }
            return Ok(Some(record));
        }
    }

    fn parse_record(&mut self) -> Result<Vec<String>, CsvError> {
        let mut fields = Vec::new();
        let mut field = String::new();
        let mut in_quotes = false;
        let mut at_field_start = true;
        let mut idx = 0;

        loop {
            let line = std::str::from_utf8(&self.buf)
                .map_err(|_| CsvError::Parse("invalid UTF-8 in CSV"))?;
            let bytes = line.as_bytes();
            while idx < bytes.len() {
                let b = bytes[idx];
                if in_quotes {
                    if b == b'"' {
                        if bytes.get(idx + 1) == Some(&b'"') {
                            field.push('"');
                            idx += 2;
                        } else {
                            in_quotes = false;
                            idx += 1;
                            if let Some(&next) = bytes.get(idx)
                                && !matches!(next, b',' | b'\r' | b'\n')
                            {
                                return Err(CsvError::Parse("bare quote in quoted field"));
                            }
                        }
                    } else {
                        let ch = line[idx..].chars().next().ok_or(CsvError::Parse("eof"))?;
                        field.push(ch);
                        idx += ch.len_utf8();
                    }
                } else {
                    match b {
                        b'"' if at_field_start => {
                            in_quotes = true;
                            at_field_start = false;
                            idx += 1;
                        }
                        b'"' => return Err(CsvError::Parse("bare quote in non-quoted field")),
                        b',' => {
                            fields.push(std::mem::take(&mut field));
                            at_field_start = true;
                            idx += 1;
                        }
                        b'\r' | b'\n' => {
                            fields.push(field);
                            return Ok(fields);
                        }
                        _ => {
                            at_field_start = false;
                            let ch = line[idx..].chars().next().ok_or(CsvError::Parse("eof"))?;
                            field.push(ch);
                            idx += ch.len_utf8();
                        }
                    }
                }
            }
            if !in_quotes {
                fields.push(field);
                return Ok(fields);
            }
            let prev_len = self.buf.len();
            let more = self.reader.read_until(b'\n', &mut self.buf)?;
            if more == 0 {
                return Err(CsvError::Parse("unterminated quoted field"));
            }
            idx = prev_len;
        }
    }
}

fn is_blank_line(buf: &[u8]) -> bool {
    matches!(buf, b"\n" | b"\r\n")
}
