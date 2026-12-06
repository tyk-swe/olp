use std::collections::HashMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use axum::Router;
use axum::body::Body;
use axum::extract::Request;
use axum::response::{IntoResponse, Response};
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use sha2::{Digest, Sha256};
use thiserror::Error;

const UNAVAILABLE_MESSAGE: &str =
    "Console assets are unavailable; build the console or use Vite.\n";

#[derive(Debug, Error, PartialEq, Eq)]
pub enum ConsoleError {
    #[error("cannot open OLP_CONSOLE_DIR")]
    OpenRootFailed,
    #[error("OLP_CONSOLE_DIR has no readable index.html")]
    MissingIndex,
    #[error("cannot read compressed console index")]
    InvalidCompressedIndex,
}

#[derive(Clone)]
pub struct ConsoleHandler {
    inner: Arc<ConsoleState>,
}

enum ConsoleState {
    Unavailable,
    Ready(Box<ReadyConsole>),
}

struct ReadyConsole {
    root: PathBuf,
    index: Vec<u8>,
    index_br: Option<Vec<u8>>,
    index_gz: Option<Vec<u8>>,
    csp: HeaderValue,
}

impl ConsoleHandler {
    pub fn unavailable() -> Self {
        Self {
            inner: Arc::new(ConsoleState::Unavailable),
        }
    }

    pub fn from_dir(directory: impl AsRef<Path>) -> Result<Self, ConsoleError> {
        let path = directory.as_ref();
        match fs::metadata(path) {
            Ok(meta) if meta.is_dir() => {}
            Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(Self::unavailable()),
            _ => return Err(ConsoleError::OpenRootFailed),
        }
        let root = fs::canonicalize(path).map_err(|_| ConsoleError::OpenRootFailed)?;
        let index = read_confined_file(&root, "index.html")
            .ok()
            .flatten()
            .ok_or(ConsoleError::MissingIndex)?;
        let index_br = read_optional_compressed(&root, "index.html.br")?;
        let index_gz = read_optional_compressed(&root, "index.html.gz")?;
        let csp_str = build_csp_header(&index);
        let csp = HeaderValue::from_str(&csp_str).map_err(|_| ConsoleError::MissingIndex)?;
        Ok(Self {
            inner: Arc::new(ConsoleState::Ready(Box::new(ReadyConsole {
                root,
                index,
                index_br,
                index_gz,
                csp,
            }))),
        })
    }

    pub fn into_router(self) -> Router {
        let handler = self;
        Router::new().fallback(move |req: Request| {
            let handler = handler.clone();
            async move { handler.serve(req.method(), req.uri().path(), req.headers()) }
        })
    }

    pub fn serve(&self, method: &Method, raw_path: &str, headers: &HeaderMap) -> Response {
        let ConsoleState::Ready(ready) = self.inner.as_ref() else {
            return (StatusCode::SERVICE_UNAVAILABLE, UNAVAILABLE_MESSAGE).into_response();
        };
        if *method != Method::GET && *method != Method::HEAD {
            let mut resp = StatusCode::METHOD_NOT_ALLOWED.into_response();
            resp.headers_mut()
                .insert(header::ALLOW, HeaderValue::from_static("GET, HEAD"));
            return resp;
        }
        let is_head = *method == Method::HEAD;
        let Some(cleaned) = clean_request_path(raw_path) else {
            return not_found_response(&ready.csp);
        };
        let rel = if cleaned.is_empty() || cleaned == "." {
            "index.html".to_owned()
        } else {
            cleaned
        };
        if rel != "index.html"
            && let Some(asset_path) = resolve_confined_file(&ready.root, &rel)
        {
            return serve_asset(ready, &rel, &asset_path, headers, is_head);
        }
        if rel != "index.html" && (has_extension(&rel) || rel.starts_with("_app/")) {
            return not_found_response(&ready.csp);
        }
        serve_index(ready, headers, is_head)
    }
}

fn serve_asset(
    ready: &ReadyConsole,
    rel: &str,
    asset_path: &Path,
    headers: &HeaderMap,
    is_head: bool,
) -> Response {
    let cache_control = if rel.starts_with("_app/immutable/") {
        HeaderValue::from_static("public, max-age=31536000, immutable")
    } else {
        HeaderValue::from_static("no-cache")
    };
    let br_path = resolve_confined_file(&ready.root, &format!("{rel}.br"));
    let gz_path = resolve_confined_file(&ready.root, &format!("{rel}.gz"));
    let has_variants = br_path.is_some() || gz_path.is_some();
    let accept_encoding = headers
        .get(header::ACCEPT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let chosen_coding = if has_variants {
        accepted_coding(accept_encoding, br_path.is_some(), gz_path.is_some())
    } else {
        None
    };
    let (file_path, content_encoding) = match chosen_coding {
        Some("br") => match br_path {
            Some(path) => (path, Some("br")),
            None => (asset_path.to_path_buf(), None),
        },
        Some("gzip") => match gz_path {
            Some(path) => (path, Some("gzip")),
            None => (asset_path.to_path_buf(), None),
        },
        _ => (asset_path.to_path_buf(), None),
    };
    let Ok(bytes) = fs::read(&file_path) else {
        return not_found_response(&ready.csp);
    };
    build_file_response(
        &ready.csp,
        cache_control,
        content_type_for_path(rel),
        content_encoding,
        has_variants,
        bytes,
        is_head,
    )
}

fn serve_index(ready: &ReadyConsole, headers: &HeaderMap, is_head: bool) -> Response {
    let has_variants = ready.index_br.is_some() || ready.index_gz.is_some();
    let accept_encoding = headers
        .get(header::ACCEPT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let chosen = if has_variants {
        accepted_coding(
            accept_encoding,
            ready.index_br.is_some(),
            ready.index_gz.is_some(),
        )
    } else {
        None
    };
    let (bytes, encoding) = match chosen {
        Some("br") => match &ready.index_br {
            Some(buf) => (buf.clone(), Some("br")),
            None => (ready.index.clone(), None),
        },
        Some("gzip") => match &ready.index_gz {
            Some(buf) => (buf.clone(), Some("gzip")),
            None => (ready.index.clone(), None),
        },
        _ => (ready.index.clone(), None),
    };
    build_file_response(
        &ready.csp,
        HeaderValue::from_static("no-cache"),
        "text/html; charset=utf-8",
        encoding,
        has_variants,
        bytes,
        is_head,
    )
}

fn build_file_response(
    csp: &HeaderValue,
    cache_control: HeaderValue,
    content_type: &'static str,
    content_encoding: Option<&'static str>,
    vary_accept_encoding: bool,
    bytes: Vec<u8>,
    is_head: bool,
) -> Response {
    let len = bytes.len();
    let body = if is_head {
        Body::empty()
    } else {
        Body::from(bytes)
    };
    let mut response = Response::new(body);
    *response.status_mut() = StatusCode::OK;
    let headers = response.headers_mut();
    headers.insert(header::CONTENT_SECURITY_POLICY, csp.clone());
    headers.insert(header::CACHE_CONTROL, cache_control);
    headers.insert(header::CONTENT_TYPE, HeaderValue::from_static(content_type));
    if let Ok(len_val) = HeaderValue::from_str(&len.to_string()) {
        headers.insert(header::CONTENT_LENGTH, len_val);
    }
    if vary_accept_encoding {
        headers.insert(header::VARY, HeaderValue::from_static("Accept-Encoding"));
    }
    if let Some(encoding) = content_encoding {
        headers.insert(header::CONTENT_ENCODING, HeaderValue::from_static(encoding));
    }
    response
}

fn not_found_response(csp: &HeaderValue) -> Response {
    let mut response = (StatusCode::NOT_FOUND, "404 page not found\n").into_response();
    response
        .headers_mut()
        .insert(header::CONTENT_SECURITY_POLICY, csp.clone());
    response
}

fn read_optional_compressed(root: &Path, name: &str) -> Result<Option<Vec<u8>>, ConsoleError> {
    read_confined_file(root, name).map_err(|_| ConsoleError::InvalidCompressedIndex)
}

fn read_confined_file(root: &Path, rel: &str) -> io::Result<Option<Vec<u8>>> {
    let candidate = root.join(rel);
    match fs::symlink_metadata(&candidate) {
        Ok(_) => {}
        Err(err) if err.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(err) => return Err(err),
    }
    let canonical = fs::canonicalize(&candidate)?;
    if !canonical.starts_with(root) || !canonical.is_file() {
        return Err(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "path escapes console root",
        ));
    }
    fs::read(&canonical).map(Some)
}

fn resolve_confined_file(root: &Path, rel: &str) -> Option<PathBuf> {
    let candidate = root.join(rel);
    let canonical = fs::canonicalize(&candidate).ok()?;
    if !canonical.starts_with(root) || !canonical.is_file() {
        return None;
    }
    Some(canonical)
}

pub fn build_csp_header(index_html: &[u8]) -> String {
    let mut script_policy = String::from("'self'");
    for script_body in extract_inline_scripts(index_html) {
        let digest = Sha256::digest(script_body);
        script_policy.push_str(" 'sha256-");
        script_policy.push_str(&STANDARD.encode(digest));
        script_policy.push('\'');
    }
    format!(
        "default-src 'self'; script-src {script_policy}; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'"
    )
}

fn extract_inline_scripts(html: &[u8]) -> Vec<&[u8]> {
    let open_prefix = b"<script";
    let close_tag = b"</script>";
    let mut results = Vec::new();
    let mut pos = 0;
    while pos + open_prefix.len() <= html.len() {
        let Some(rel_start) = find_subslice(&html[pos..], open_prefix) else {
            break;
        };
        let tag_start = pos + rel_start;
        let after_prefix = tag_start + open_prefix.len();
        let Some(&next_byte) = html.get(after_prefix) else {
            break;
        };
        if next_byte != b'>' && !matches!(next_byte, b' ' | b'\t' | b'\n' | b'\r' | 0x0c) {
            pos = after_prefix;
            continue;
        }
        let Some(rel_open_end) = html[after_prefix..].iter().position(|&b| b == b'>') else {
            break;
        };
        let content_start = after_prefix + rel_open_end + 1;
        let Some(rel_close) = find_subslice(&html[content_start..], close_tag) else {
            break;
        };
        let content_end = content_start + rel_close;
        results.push(&html[content_start..content_end]);
        pos = content_end + close_tag.len();
    }
    results
}

fn find_subslice(haystack: &[u8], needle: &[u8]) -> Option<usize> {
    haystack.windows(needle.len()).position(|win| win == needle)
}

fn clean_request_path(raw: &str) -> Option<String> {
    let decoded = percent_decode_path(raw)?;
    if decoded.contains('\0') || decoded.contains('\\') {
        return None;
    }
    let mut segments: Vec<&str> = Vec::new();
    for part in decoded.split('/') {
        match part {
            "" | "." => {}
            ".." => {
                segments.pop();
            }
            seg => segments.push(seg),
        }
    }
    Some(segments.join("/"))
}

fn percent_decode_path(input: &str) -> Option<String> {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' {
            if i + 2 >= bytes.len() {
                return None;
            }
            let hi = hex_nibble(bytes[i + 1])?;
            let lo = hex_nibble(bytes[i + 2])?;
            out.push((hi << 4) | lo);
            i += 3;
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

fn has_extension(rel: &str) -> bool {
    let file_name = rel.rsplit('/').next().unwrap_or(rel);
    file_name.contains('.')
}

fn content_type_for_path(rel: &str) -> &'static str {
    let ext = rel
        .rsplit('/')
        .next()
        .and_then(|name| name.rsplit_once('.'))
        .map(|(_, ext)| ext)
        .unwrap_or_default();
    if ext.eq_ignore_ascii_case("html") || ext.eq_ignore_ascii_case("htm") {
        "text/html; charset=utf-8"
    } else if ext.eq_ignore_ascii_case("js") || ext.eq_ignore_ascii_case("mjs") {
        "text/javascript; charset=utf-8"
    } else if ext.eq_ignore_ascii_case("css") {
        "text/css; charset=utf-8"
    } else if ext.eq_ignore_ascii_case("json") || ext.eq_ignore_ascii_case("map") {
        "application/json"
    } else if ext.eq_ignore_ascii_case("svg") {
        "image/svg+xml"
    } else if ext.eq_ignore_ascii_case("png") {
        "image/png"
    } else if ext.eq_ignore_ascii_case("jpg") || ext.eq_ignore_ascii_case("jpeg") {
        "image/jpeg"
    } else if ext.eq_ignore_ascii_case("gif") {
        "image/gif"
    } else if ext.eq_ignore_ascii_case("webp") {
        "image/webp"
    } else if ext.eq_ignore_ascii_case("avif") {
        "image/avif"
    } else if ext.eq_ignore_ascii_case("ico") {
        "image/x-icon"
    } else if ext.eq_ignore_ascii_case("woff2") {
        "font/woff2"
    } else if ext.eq_ignore_ascii_case("woff") {
        "font/woff"
    } else if ext.eq_ignore_ascii_case("wasm") {
        "application/wasm"
    } else if ext.eq_ignore_ascii_case("txt") {
        "text/plain; charset=utf-8"
    } else {
        "application/octet-stream"
    }
}

pub fn accepted_coding(header_value: &str, has_br: bool, has_gzip: bool) -> Option<&'static str> {
    let mut qualities: HashMap<String, f64> = HashMap::new();
    for entry in header_value.split(',') {
        let (raw_coding, params) = entry.split_once(';').unwrap_or((entry, ""));
        let coding = raw_coding.trim().to_ascii_lowercase();
        if coding.is_empty() {
            continue;
        }
        let mut quality = 1.0_f64;
        for param in params.split(';') {
            if let Some((key, value)) = param.split_once('=')
                && key.trim().eq_ignore_ascii_case("q")
                && let Ok(parsed) = value.trim().parse::<f64>()
            {
                quality = parsed;
            }
        }
        qualities.insert(coding, quality);
    }
    let mut preferred: Option<&'static str> = None;
    let mut preferred_quality = 0.0_f64;
    for (coding, exists) in [("br", has_br), ("gzip", has_gzip)] {
        if !exists {
            continue;
        }
        let quality = qualities
            .get(coding)
            .copied()
            .unwrap_or_else(|| qualities.get("*").copied().unwrap_or(0.0));
        if quality > preferred_quality {
            preferred = Some(coding);
            preferred_quality = quality;
        }
    }
    preferred
}
