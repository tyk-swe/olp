use std::collections::HashSet;

use http::HeaderMap;

pub const HOP_BY_HOP_HEADERS: &[&str] = &[
    "connection",
    "proxy-connection",
    "keep-alive",
    "proxy-authenticate",
    "proxy-authorization",
    "te",
    "trailer",
    "transfer-encoding",
    "upgrade",
];

pub const PROXY_LEAK_HEADERS: &[&str] = &[
    "x-forwarded-for",
    "x-forwarded-host",
    "x-forwarded-proto",
    "x-forwarded-port",
    "forwarded",
    "x-real-ip",
    "via",
];

pub fn forward_headers(dst: &mut HeaderMap, src: &HeaderMap, extra_strip: &[&str]) {
    forward_with_connection_source(dst, src, src, extra_strip);
}

pub fn forward_trailers(
    dst: &mut HeaderMap,
    src: &HeaderMap,
    headers: &HeaderMap,
    extra_strip: &[&str],
) {
    forward_with_connection_source(dst, src, headers, extra_strip);
}

fn forward_with_connection_source(
    dst: &mut HeaderMap,
    src: &HeaderMap,
    connection_source: &HeaderMap,
    extra_strip: &[&str],
) {
    if src.is_empty() {
        return;
    }
    let stripped = build_strip_set(connection_source, extra_strip);
    for (name, value) in src {
        if stripped.contains(name.as_str()) {
            continue;
        }
        dst.append(name.clone(), value.clone());
    }
}

fn build_strip_set(connection_source: &HeaderMap, extra_strip: &[&str]) -> HashSet<String> {
    let mut stripped = HashSet::with_capacity(
        HOP_BY_HOP_HEADERS.len() + PROXY_LEAK_HEADERS.len() + extra_strip.len() + 4,
    );
    for &name in HOP_BY_HOP_HEADERS {
        stripped.insert(name.to_owned());
    }
    for &name in PROXY_LEAK_HEADERS {
        stripped.insert(name.to_owned());
    }
    for &name in extra_strip {
        let trimmed = name.trim();
        if !trimmed.is_empty() {
            stripped.insert(trimmed.to_ascii_lowercase());
        }
    }
    for value in connection_source.get_all("connection") {
        if let Ok(text) = value.to_str() {
            for token in text.split(',') {
                let trimmed = token.trim();
                if !trimmed.is_empty() {
                    stripped.insert(trimmed.to_ascii_lowercase());
                }
            }
        }
    }
    stripped
}

#[cfg(test)]
mod tests {
    use super::*;
    use http::header::{HeaderName, HeaderValue};

    #[test]
    fn strips_hop_by_hop_connection_tokens_proxy_leak_and_extra_headers() {
        let mut src = HeaderMap::new();
        src.insert(
            HeaderName::from_static("connection"),
            HeaderValue::from_static("keep-alive, X-Custom-Hop"),
        );
        src.insert(
            HeaderName::from_static("x-custom-hop"),
            HeaderValue::from_static("drop-me"),
        );
        src.insert(
            HeaderName::from_static("x-forwarded-for"),
            HeaderValue::from_static("1.2.3.4"),
        );
        src.insert(
            HeaderName::from_static("authorization"),
            HeaderValue::from_static("Bearer secret"),
        );
        src.insert(
            HeaderName::from_static("x-request-id"),
            HeaderValue::from_static("req-123"),
        );

        let mut dst = HeaderMap::new();
        forward_headers(&mut dst, &src, &["Authorization"]);

        assert!(!dst.contains_key("connection"));
        assert!(!dst.contains_key("x-custom-hop"));
        assert!(!dst.contains_key("x-forwarded-for"));
        assert!(!dst.contains_key("authorization"));
        assert_eq!(
            dst.get("x-request-id").and_then(|v| v.to_str().ok()),
            Some("req-123")
        );
    }
}
