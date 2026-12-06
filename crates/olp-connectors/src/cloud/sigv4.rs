use std::collections::BTreeMap;
use std::fmt::Write as _;

use base64::Engine as _;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Utc};
use hmac::{Hmac, KeyInit, Mac};
use http::header::{AUTHORIZATION, HOST, HeaderName, HeaderValue};
use http::{HeaderMap, Method};
use sha2::{Digest, Sha256};
use url::Url;

use super::CloudAuthError;
pub use super::aws_creds::parse_static_aws_credentials;

type HmacSha256 = Hmac<Sha256>;

pub const AWS_IMDS_BASE: &str = "http://169.254.169.254";
pub const EMPTY_SHA256: &str = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855";
pub const UNSIGNED_PAYLOAD: &str = "UNSIGNED-PAYLOAD";
pub const STREAMING_PAYLOAD: &str = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD";
pub const SAGEMAKER_TOKEN_LIFETIME_SECS: u64 = 15 * 60;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwsCredentials {
    pub access_key_id: String,
    pub secret_access_key: String,
    pub session_token: Option<String>,
}

#[derive(Debug, Clone, Copy, Default)]
pub struct SigV4Options {
    pub disable_uri_path_escaping: bool,
    pub include_content_sha256: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SignedRequest {
    pub authorization: String,
    pub signature: String,
    pub amz_date: String,
    pub scope: String,
    pub signing_key: [u8; 32],
}

pub fn sha256_hex(data: &[u8]) -> String {
    hex::encode(Sha256::digest(data))
}

#[derive(Debug, Clone, Copy)]
pub struct SigV4Params<'a> {
    pub creds: &'a AwsCredentials,
    pub region: &'a str,
    pub service: &'a str,
    pub now: DateTime<Utc>,
    pub options: SigV4Options,
}

pub fn sign_http(
    method: &Method,
    url: &Url,
    headers: &mut HeaderMap,
    payload_hash: &str,
    params: SigV4Params<'_>,
) -> Result<SignedRequest, CloudAuthError> {
    let creds = params.creds;
    let region = params.region;
    let service = params.service;
    let now = params.now;
    let options = params.options;
    let amz_date = now.format("%Y%m%dT%H%M%SZ").to_string();
    let date_stamp = now.format("%Y%m%d").to_string();
    let scope = format!("{date_stamp}/{region}/{service}/aws4_request");

    ensure_host_header(url, headers)?;
    insert_header(headers, "x-amz-date", &amz_date)?;
    if let Some(token) = creds.session_token.as_deref().filter(|t| !t.is_empty()) {
        insert_header(headers, "x-amz-security-token", token)?;
    }
    if options.include_content_sha256 {
        insert_header(headers, "x-amz-content-sha256", payload_hash)?;
    }
    headers.remove(AUTHORIZATION);

    let canonical_uri = canonical_uri(url.path(), options.disable_uri_path_escaping);
    let canonical_query = canonical_query_string(url.query().unwrap_or(""));
    let (canonical_headers, signed_headers) = canonicalize_headers(headers)?;

    let canonical_request = format!(
        "{}\n{}\n{}\n{}\n{}\n{}",
        method.as_str(),
        canonical_uri,
        canonical_query,
        canonical_headers,
        signed_headers,
        payload_hash
    );
    let string_to_sign = format!(
        "AWS4-HMAC-SHA256\n{amz_date}\n{scope}\n{}",
        sha256_hex(canonical_request.as_bytes())
    );
    let signing_key = derive_signing_key(&creds.secret_access_key, &date_stamp, region, service)?;
    let signature = hex::encode(hmac_sha256(&signing_key, string_to_sign.as_bytes())?);
    let authorization = format!(
        "AWS4-HMAC-SHA256 Credential={}/{scope}, SignedHeaders={signed_headers}, Signature={signature}",
        creds.access_key_id
    );
    insert_header(headers, "authorization", &authorization)?;

    Ok(SignedRequest {
        authorization,
        signature,
        amz_date,
        scope,
        signing_key,
    })
}

pub fn presign_http(
    method: &Method,
    url: &Url,
    payload_hash: &str,
    params: SigV4Params<'_>,
    expires_secs: u64,
) -> Result<Url, CloudAuthError> {
    let creds = params.creds;
    let region = params.region;
    let service = params.service;
    let now = params.now;
    let amz_date = now.format("%Y%m%dT%H%M%SZ").to_string();
    let date_stamp = now.format("%Y%m%d").to_string();
    let scope = format!("{date_stamp}/{region}/{service}/aws4_request");
    let host_value = host_header_value(url)?;

    let mut params: Vec<(String, String)> = parse_raw_query(url.query().unwrap_or(""));
    params.retain(|(k, _)| {
        !matches!(
            k.as_str(),
            "X-Amz-Algorithm"
                | "X-Amz-Credential"
                | "X-Amz-Date"
                | "X-Amz-Expires"
                | "X-Amz-SignedHeaders"
                | "X-Amz-Security-Token"
                | "X-Amz-Signature"
        )
    });
    params.push(("X-Amz-Algorithm".to_owned(), "AWS4-HMAC-SHA256".to_owned()));
    params.push((
        "X-Amz-Credential".to_owned(),
        format!("{}/{scope}", creds.access_key_id),
    ));
    params.push(("X-Amz-Date".to_owned(), amz_date.clone()));
    params.push(("X-Amz-Expires".to_owned(), expires_secs.to_string()));
    params.push(("X-Amz-SignedHeaders".to_owned(), "host".to_owned()));
    if let Some(token) = creds.session_token.as_deref().filter(|t| !t.is_empty()) {
        params.push(("X-Amz-Security-Token".to_owned(), token.to_owned()));
    }

    let canonical_query = encode_and_sort_query(&params);
    let canonical_uri = canonical_uri(url.path(), service == "s3");
    let canonical_headers = format!("host:{host_value}\n");
    let canonical_request = format!(
        "{}\n{}\n{}\n{}\nhost\n{}",
        method.as_str(),
        canonical_uri,
        canonical_query,
        canonical_headers,
        payload_hash
    );
    let string_to_sign = format!(
        "AWS4-HMAC-SHA256\n{amz_date}\n{scope}\n{}",
        sha256_hex(canonical_request.as_bytes())
    );
    let signing_key = derive_signing_key(&creds.secret_access_key, &date_stamp, region, service)?;
    let signature = hex::encode(hmac_sha256(&signing_key, string_to_sign.as_bytes())?);

    let mut out = url.clone();
    out.set_query(Some(&format!(
        "{canonical_query}&X-Amz-Signature={signature}"
    )));
    Ok(out)
}

pub fn sagemaker_bearer_token(
    creds: &AwsCredentials,
    region: &str,
    now: DateTime<Utc>,
) -> Result<String, CloudAuthError> {
    let base = Url::parse("https://sagemaker.amazonaws.com/?Action=CallWithBearerToken")
        .map_err(|_| CloudAuthError::Unavailable)?;
    let presigned = presign_http(
        &Method::POST,
        &base,
        EMPTY_SHA256,
        SigV4Params {
            creds,
            region,
            service: "sagemaker",
            now,
            options: SigV4Options::default(),
        },
        SAGEMAKER_TOKEN_LIFETIME_SECS,
    )?;
    let stripped = presigned
        .as_str()
        .strip_prefix("https://")
        .unwrap_or(presigned.as_str());
    Ok(format!(
        "sagemaker-api-key-{}",
        STANDARD.encode(format!("{stripped}&Version=1"))
    ))
}

#[derive(Debug, Clone)]
pub struct ChunkSigner {
    signing_key: [u8; 32],
    amz_date: String,
    scope: String,
    prev_signature: String,
}

impl ChunkSigner {
    pub fn from_signed(signed: &SignedRequest) -> Self {
        Self {
            signing_key: signed.signing_key,
            amz_date: signed.amz_date.clone(),
            scope: signed.scope.clone(),
            prev_signature: signed.signature.clone(),
        }
    }

    pub fn sign_chunk(&mut self, chunk: &[u8]) -> Result<(String, Vec<u8>), CloudAuthError> {
        let chunk_hash = sha256_hex(chunk);
        let string_to_sign = format!(
            "AWS4-HMAC-SHA256-PAYLOAD\n{}\n{}\n{}\n{EMPTY_SHA256}\n{chunk_hash}",
            self.amz_date, self.scope, self.prev_signature
        );
        let signature = hex::encode(hmac_sha256(&self.signing_key, string_to_sign.as_bytes())?);
        let mut frame = Vec::with_capacity(chunk.len() + 128);
        let header = format!("{:x};chunk-signature={signature}\r\n", chunk.len());
        frame.extend_from_slice(header.as_bytes());
        frame.extend_from_slice(chunk);
        frame.extend_from_slice(b"\r\n");
        self.prev_signature.clone_from(&signature);
        Ok((signature, frame))
    }

    pub fn finish(&mut self) -> Result<(String, Vec<u8>), CloudAuthError> {
        self.sign_chunk(&[])
    }
}

pub fn sigv4_signature_from_header(authorization: &str) -> &str {
    let Some((_, rest)) = authorization.split_once("Signature=") else {
        return "";
    };
    rest.split(',').next().unwrap_or("")
}

fn derive_signing_key(
    secret: &str,
    date_stamp: &str,
    region: &str,
    service: &str,
) -> Result<[u8; 32], CloudAuthError> {
    let mut k_secret = Vec::with_capacity(4 + secret.len());
    k_secret.extend_from_slice(b"AWS4");
    k_secret.extend_from_slice(secret.as_bytes());
    let k_date = hmac_sha256(&k_secret, date_stamp.as_bytes())?;
    let k_region = hmac_sha256(&k_date, region.as_bytes())?;
    let k_service = hmac_sha256(&k_region, service.as_bytes())?;
    hmac_sha256(&k_service, b"aws4_request")
}

fn hmac_sha256(key: &[u8], data: &[u8]) -> Result<[u8; 32], CloudAuthError> {
    let mut mac = HmacSha256::new_from_slice(key).map_err(|_| CloudAuthError::Unavailable)?;
    mac.update(data);
    let bytes = mac.finalize().into_bytes();
    bytes
        .as_slice()
        .try_into()
        .map_err(|_| CloudAuthError::Unavailable)
}

fn canonical_uri(path: &str, disable_uri_path_escaping: bool) -> String {
    if path.is_empty() {
        return "/".to_owned();
    }
    if disable_uri_path_escaping {
        return path.to_owned();
    }
    let normalized = normalize_path(path);
    normalized
        .split('/')
        .map(|segment| aws_uri_encode(segment, true))
        .collect::<Vec<_>>()
        .join("/")
}

fn normalize_path(path: &str) -> String {
    let trailing_slash = path.ends_with('/');
    let mut segments: Vec<&str> = Vec::new();
    for seg in path.split('/') {
        match seg {
            "" | "." => {}
            ".." => {
                segments.pop();
            }
            other => segments.push(other),
        }
    }
    if segments.is_empty() {
        return "/".to_owned();
    }
    let mut out = format!("/{}", segments.join("/"));
    if trailing_slash {
        out.push('/');
    }
    out
}

fn canonical_query_string(raw_query: &str) -> String {
    if raw_query.is_empty() {
        return String::new();
    }
    let pairs = parse_raw_query(raw_query);
    encode_and_sort_query(&pairs)
}

fn parse_raw_query(raw_query: &str) -> Vec<(String, String)> {
    raw_query
        .split('&')
        .filter(|part| !part.is_empty())
        .map(|part| match part.split_once('=') {
            Some((k, v)) => (percent_decode_strict(k), percent_decode_strict(v)),
            None => (percent_decode_strict(part), String::new()),
        })
        .collect()
}

fn encode_and_sort_query(pairs: &[(String, String)]) -> String {
    let mut encoded: Vec<(String, String)> = pairs
        .iter()
        .map(|(k, v)| (aws_uri_encode(k, true), aws_uri_encode(v, true)))
        .collect();
    encoded.sort();
    encoded
        .into_iter()
        .map(|(k, v)| format!("{k}={v}"))
        .collect::<Vec<_>>()
        .join("&")
}

fn canonicalize_headers(headers: &HeaderMap) -> Result<(String, String), CloudAuthError> {
    let mut grouped: BTreeMap<String, Vec<String>> = BTreeMap::new();
    for (name, value) in headers {
        let lower = name.as_str().to_ascii_lowercase();
        let text = value.to_str().map_err(|_| CloudAuthError::Unavailable)?;
        let normalized = collapse_whitespace(text);
        grouped.entry(lower).or_default().push(normalized);
    }
    let mut canonical = String::new();
    let mut names = Vec::with_capacity(grouped.len());
    for (name, values) in grouped {
        let joined = values.join(",");
        let _ = writeln!(canonical, "{name}:{joined}");
        names.push(name);
    }
    Ok((canonical, names.join(";")))
}

fn collapse_whitespace(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    let mut in_space = false;
    for ch in input.trim().chars() {
        if ch == ' ' || ch == '\t' {
            if !in_space {
                out.push(' ');
                in_space = true;
            }
        } else {
            out.push(ch);
            in_space = false;
        }
    }
    out
}

fn aws_uri_encode(input: &str, encode_slash: bool) -> String {
    let mut out = String::with_capacity(input.len());
    for byte in input.bytes() {
        let unreserved = byte.is_ascii_alphanumeric()
            || matches!(byte, b'-' | b'_' | b'.' | b'~')
            || (!encode_slash && byte == b'/');
        if unreserved {
            out.push(char::from(byte));
        } else {
            let _ = write!(out, "%{byte:02X}");
        }
    }
    out
}

fn percent_decode_strict(input: &str) -> String {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%'
            && i + 2 < bytes.len()
            && let (Some(h), Some(l)) = (hex_nibble(bytes[i + 1]), hex_nibble(bytes[i + 2]))
        {
            out.push((h << 4) | l);
            i += 3;
            continue;
        }
        out.push(bytes[i]);
        i += 1;
    }
    String::from_utf8(out).unwrap_or_else(|_| input.to_owned())
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'A'..=b'F' => Some(b - b'A' + 10),
        b'a'..=b'f' => Some(b - b'a' + 10),
        _ => None,
    }
}

fn ensure_host_header(url: &Url, headers: &mut HeaderMap) -> Result<(), CloudAuthError> {
    if headers.contains_key(HOST) {
        return Ok(());
    }
    let host = host_header_value(url)?;
    let val = HeaderValue::from_str(&host).map_err(|_| CloudAuthError::Unavailable)?;
    headers.insert(HOST, val);
    Ok(())
}

fn host_header_value(url: &Url) -> Result<String, CloudAuthError> {
    let host = url.host_str().ok_or(CloudAuthError::Unavailable)?;
    Ok(match url.port() {
        Some(port) => format!("{host}:{port}"),
        None => host.to_owned(),
    })
}

fn insert_header(
    headers: &mut HeaderMap,
    name: &'static str,
    value: &str,
) -> Result<(), CloudAuthError> {
    let header_name = HeaderName::from_static(name);
    let header_val = HeaderValue::from_str(value).map_err(|_| CloudAuthError::Unavailable)?;
    headers.insert(header_name, header_val);
    Ok(())
}
