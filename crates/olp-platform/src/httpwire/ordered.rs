use std::io;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};

use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};

pub const MAX_BUFFERED_REQUEST_HEADER: usize = 1 << 20;

pub trait RequestHeaderOrder: Send + Sync {
    fn header_order(&self, method: &str, request_target: &str) -> Vec<String>;
}

impl<F> RequestHeaderOrder for F
where
    F: Fn(&str, &str) -> Vec<String> + Send + Sync,
{
    fn header_order(&self, method: &str, request_target: &str) -> Vec<String> {
        self(method, request_target)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BodyFraming {
    ContentLength(u64),
    Chunked,
}

pub fn order_http1_request_header(
    raw_header: &[u8],
    order: &dyn RequestHeaderOrder,
) -> (Vec<u8>, BodyFraming) {
    let trimmed = raw_header.strip_suffix(b"\r\n\r\n").unwrap_or(raw_header);
    let lines: Vec<&[u8]> = split_crlf(trimmed);
    let Some((&request_line, header_lines)) = lines.split_first() else {
        return (raw_header.to_vec(), BodyFraming::ContentLength(0));
    };
    let framing = if uses_chunked_encoding(header_lines) {
        BodyFraming::Chunked
    } else {
        BodyFraming::ContentLength(content_length(header_lines))
    };

    let Ok(request_str) = std::str::from_utf8(request_line) else {
        return (raw_header.to_vec(), framing);
    };
    let mut parts = request_str.splitn(3, ' ');
    let (Some(method), Some(target), Some(_version)) = (parts.next(), parts.next(), parts.next())
    else {
        return (raw_header.to_vec(), framing);
    };

    let desired = order.header_order(method, target);
    if desired.is_empty() {
        return (raw_header.to_vec(), framing);
    }

    let ordered_lines = reorder_header_lines(request_line, header_lines, &desired);
    let mut output = Vec::with_capacity(raw_header.len());
    for line in ordered_lines {
        output.extend_from_slice(&line);
        output.extend_from_slice(b"\r\n");
    }
    output.extend_from_slice(b"\r\n");
    (output, framing)
}

fn split_crlf(data: &[u8]) -> Vec<&[u8]> {
    let mut lines = Vec::new();
    let mut start = 0;
    let mut i = 0;
    while i + 1 < data.len() {
        if data[i] == b'\r' && data[i + 1] == b'\n' {
            lines.push(&data[start..i]);
            i += 2;
            start = i;
        } else {
            i += 1;
        }
    }
    if start <= data.len() {
        lines.push(&data[start..]);
    }
    lines
}

fn reorder_header_lines(
    request_line: &[u8],
    header_lines: &[&[u8]],
    desired: &[String],
) -> Vec<Vec<u8>> {
    let mut used = vec![false; header_lines.len()];
    let mut ordered = Vec::with_capacity(header_lines.len() + 1);
    ordered.push(request_line.to_vec());
    for name in desired {
        for (idx, line) in header_lines.iter().enumerate() {
            if used[idx] || !header_line_named(line, name) {
                continue;
            }
            ordered.push(rewrite_header_name(line, name));
            used[idx] = true;
        }
    }
    for (idx, line) in header_lines.iter().enumerate() {
        if !used[idx] {
            ordered.push((*line).to_vec());
        }
    }
    ordered
}

fn header_line_named(line: &[u8], name: &str) -> bool {
    let Some(colon) = line.iter().position(|&b| b == b':') else {
        return false;
    };
    colon > 0
        && std::str::from_utf8(&line[..colon])
            .is_ok_and(|header_name| header_name.eq_ignore_ascii_case(name))
}

fn rewrite_header_name(line: &[u8], name: &str) -> Vec<u8> {
    let Some(colon) = line.iter().position(|&b| b == b':') else {
        return line.to_vec();
    };
    if colon == 0 || name.is_empty() {
        return line.to_vec();
    }
    let mut out = Vec::with_capacity(name.len() + line.len() - colon);
    out.extend_from_slice(name.as_bytes());
    out.extend_from_slice(&line[colon..]);
    out
}

fn content_length(lines: &[&[u8]]) -> u64 {
    for line in lines {
        if !header_line_named(line, "Content-Length") {
            continue;
        }
        if let Some(colon) = line.iter().position(|&b| b == b':')
            && let Ok(text) = std::str::from_utf8(&line[colon + 1..])
            && let Ok(length) = text.trim().parse::<u64>()
        {
            return length;
        }
        return 0;
    }
    0
}

fn uses_chunked_encoding(lines: &[&[u8]]) -> bool {
    for line in lines {
        if !header_line_named(line, "Transfer-Encoding") {
            continue;
        }
        if let Some(colon) = line.iter().position(|&b| b == b':')
            && let Ok(text) = std::str::from_utf8(&line[colon + 1..])
            && text
                .split(',')
                .any(|part| part.trim().eq_ignore_ascii_case("chunked"))
        {
            return true;
        }
    }
    false
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum ChunkedState {
    Size,
    Data,
    DataCrlf,
    Trailers,
}

#[derive(Debug, Clone)]
pub struct ChunkedTracker {
    state: ChunkedState,
    line: Vec<u8>,
    data_remaining: u64,
    crlf_pos: usize,
    trailers: Vec<u8>,
}

impl Default for ChunkedTracker {
    fn default() -> Self {
        Self::new()
    }
}

impl ChunkedTracker {
    pub const fn new() -> Self {
        Self {
            state: ChunkedState::Size,
            line: Vec::new(),
            data_remaining: 0,
            crlf_pos: 0,
            trailers: Vec::new(),
        }
    }

    pub fn consume(&mut self, data: &[u8]) -> Result<(usize, bool), io::Error> {
        let mut consumed = 0;
        while consumed < data.len() {
            match self.state {
                ChunkedState::Size => {
                    self.consume_size(data[consumed])?;
                    consumed += 1;
                }
                ChunkedState::Data => {
                    let avail = data.len() - consumed;
                    let take = usize::try_from(self.data_remaining)
                        .unwrap_or(usize::MAX)
                        .min(avail);
                    consumed += take;
                    self.data_remaining -= take as u64;
                    if self.data_remaining == 0 {
                        self.crlf_pos = 0;
                        self.state = ChunkedState::DataCrlf;
                    }
                }
                ChunkedState::DataCrlf => {
                    let expected = b"\r\n"[self.crlf_pos];
                    if data[consumed] != expected {
                        return Err(io::Error::new(
                            io::ErrorKind::InvalidData,
                            "httpwire: chunk data is missing CRLF terminator",
                        ));
                    }
                    consumed += 1;
                    self.crlf_pos += 1;
                    if self.crlf_pos == 2 {
                        self.state = ChunkedState::Size;
                    }
                }
                ChunkedState::Trailers => {
                    let done = self.consume_trailer(data[consumed])?;
                    consumed += 1;
                    if done {
                        return Ok((consumed, true));
                    }
                }
            }
        }
        Ok((consumed, false))
    }

    fn consume_size(&mut self, byte: u8) -> Result<(), io::Error> {
        self.line.push(byte);
        if self.line.len() > MAX_BUFFERED_REQUEST_HEADER {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "httpwire: chunk size line exceeds header limit",
            ));
        }
        if self.line.ends_with(b"\r\n") {
            let raw = std::str::from_utf8(&self.line[..self.line.len() - 2]).map_err(|_| {
                io::Error::new(io::ErrorKind::InvalidData, "httpwire: invalid chunk size")
            })?;
            let size_text = raw.split(';').next().unwrap_or("").trim();
            let size = u64::from_str_radix(size_text, 16).map_err(|_| {
                io::Error::new(io::ErrorKind::InvalidData, "httpwire: invalid chunk size")
            })?;
            self.line.clear();
            if size == 0 {
                self.state = ChunkedState::Trailers;
            } else {
                self.data_remaining = size;
                self.state = ChunkedState::Data;
            }
        }
        Ok(())
    }

    fn consume_trailer(&mut self, byte: u8) -> Result<bool, io::Error> {
        self.trailers.push(byte);
        if self.trailers.len() > MAX_BUFFERED_REQUEST_HEADER {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "httpwire: chunk trailers exceed header limit",
            ));
        }
        Ok(self.trailers == b"\r\n" || self.trailers.ends_with(b"\r\n\r\n"))
    }
}

pub struct OrderedRequestStream<S> {
    inner: S,
    order: Arc<dyn RequestHeaderOrder>,
    header_buf: Vec<u8>,
    out_buf: Vec<u8>,
    out_offset: usize,
    body_remaining: u64,
    chunked: Option<ChunkedTracker>,
}

impl<S> OrderedRequestStream<S> {
    pub fn new(inner: S, order: Arc<dyn RequestHeaderOrder>) -> Self {
        Self {
            inner,
            order,
            header_buf: Vec::new(),
            out_buf: Vec::new(),
            out_offset: 0,
            body_remaining: 0,
            chunked: None,
        }
    }

    pub fn into_inner(self) -> S {
        self.inner
    }

    fn ingest(&mut self, mut remaining: &[u8]) -> io::Result<()> {
        while !remaining.is_empty() {
            if self.body_remaining > 0 {
                let take = usize::try_from(self.body_remaining)
                    .unwrap_or(usize::MAX)
                    .min(remaining.len());
                self.out_buf.extend_from_slice(&remaining[..take]);
                self.body_remaining -= take as u64;
                remaining = &remaining[take..];
                continue;
            }
            if let Some(ref mut tracker) = self.chunked {
                let (consumed, completed) = tracker.consume(remaining)?;
                self.out_buf.extend_from_slice(&remaining[..consumed]);
                remaining = &remaining[consumed..];
                if completed {
                    self.chunked = None;
                }
                continue;
            }
            self.header_buf.extend_from_slice(remaining);
            if let Some(pos) = find_header_end(&self.header_buf) {
                let end = pos + 4;
                let (ordered, framing) =
                    order_http1_request_header(&self.header_buf[..end], self.order.as_ref());
                self.out_buf.extend_from_slice(&ordered);
                match framing {
                    BodyFraming::Chunked => self.chunked = Some(ChunkedTracker::new()),
                    BodyFraming::ContentLength(len) => self.body_remaining = len,
                }
                let trailing = self.header_buf.split_off(end);
                self.header_buf.clear();
                if trailing.is_empty() {
                    break;
                }
                self.ingest(&trailing)?;
                break;
            }
            if self.header_buf.len() > MAX_BUFFERED_REQUEST_HEADER {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "httpwire: request header exceeds 1 MiB",
                ));
            }
            break;
        }
        Ok(())
    }

    fn poll_flush_out(&mut self, cx: &mut Context<'_>) -> Poll<io::Result<()>>
    where
        S: AsyncWrite + Unpin,
    {
        while self.out_offset < self.out_buf.len() {
            let written =
                match Pin::new(&mut self.inner).poll_write(cx, &self.out_buf[self.out_offset..]) {
                    Poll::Ready(Ok(0)) => {
                        return Poll::Ready(Err(io::Error::new(
                            io::ErrorKind::WriteZero,
                            "failed to write ordered request bytes",
                        )));
                    }
                    Poll::Ready(Ok(n)) => n,
                    Poll::Ready(Err(err)) => return Poll::Ready(Err(err)),
                    Poll::Pending => return Poll::Pending,
                };
            self.out_offset += written;
        }
        self.out_buf.clear();
        self.out_offset = 0;
        Poll::Ready(Ok(()))
    }
}

fn find_header_end(buf: &[u8]) -> Option<usize> {
    buf.windows(4).position(|w| w == b"\r\n\r\n")
}

impl<S: AsyncRead + Unpin> AsyncRead for OrderedRequestStream<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_read(cx, buf)
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for OrderedRequestStream<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        if self.out_offset < self.out_buf.len() {
            match self.poll_flush_out(cx) {
                Poll::Ready(Ok(())) => {}
                Poll::Ready(Err(err)) => return Poll::Ready(Err(err)),
                Poll::Pending => return Poll::Pending,
            }
        }
        self.ingest(buf)?;
        match self.poll_flush_out(cx) {
            Poll::Ready(Ok(())) | Poll::Pending => Poll::Ready(Ok(buf.len())),
            Poll::Ready(Err(err)) => Poll::Ready(Err(err)),
        }
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        match self.poll_flush_out(cx) {
            Poll::Ready(Ok(())) => Pin::new(&mut self.inner).poll_flush(cx),
            other => other,
        }
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        match self.poll_flush_out(cx) {
            Poll::Ready(Ok(())) => Pin::new(&mut self.inner).poll_shutdown(cx),
            other => other,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::AsyncWriteExt;

    #[tokio::test]
    async fn reorders_http1_headers_with_exact_casing_across_pipelined_and_chunked_requests() {
        let order: Arc<dyn RequestHeaderOrder> = Arc::new(|_method: &str, _target: &str| {
            vec![
                "Host".to_owned(),
                "X-Api-Key".to_owned(),
                "Content-Type".to_owned(),
            ]
        });
        let raw = concat!(
            "POST /v1/messages HTTP/1.1\r\n",
            "content-type: application/json\r\n",
            "x-extra: keep\r\n",
            "host: api.example.com\r\n",
            "transfer-encoding: chunked\r\n",
            "x-api-key: tok\r\n",
            "\r\n",
            "4\r\nbody\r\n0\r\n\r\n",
            "GET /health HTTP/1.1\r\n",
            "x-api-key: tok2\r\n",
            "host: api.example.com\r\n",
            "\r\n"
        );
        let mut sink = Vec::new();
        let mut stream = OrderedRequestStream::new(&mut sink, order);
        assert!(stream.write_all(&raw.as_bytes()[..20]).await.is_ok());
        assert!(stream.write_all(&raw.as_bytes()[20..]).await.is_ok());
        assert!(stream.flush().await.is_ok());

        let expected = concat!(
            "POST /v1/messages HTTP/1.1\r\n",
            "Host: api.example.com\r\n",
            "X-Api-Key: tok\r\n",
            "Content-Type: application/json\r\n",
            "x-extra: keep\r\n",
            "transfer-encoding: chunked\r\n",
            "\r\n",
            "4\r\nbody\r\n0\r\n\r\n",
            "GET /health HTTP/1.1\r\n",
            "Host: api.example.com\r\n",
            "X-Api-Key: tok2\r\n",
            "\r\n"
        );
        assert_eq!(String::from_utf8_lossy(&sink), expected);
    }
}
