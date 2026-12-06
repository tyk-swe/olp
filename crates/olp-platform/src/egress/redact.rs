use std::collections::HashSet;

use http::HeaderMap;
use url::Url;

pub const REDACTED_PLACEHOLDER: &str = "[REDACTED]";

#[derive(Debug, Clone, Default)]
pub struct Sensitive {
    values: Vec<String>,
}

impl Sensitive {
    pub fn add(&mut self, value: &str) {
        let trimmed = value.trim_matches([' ', '\t']);
        if !trimmed.is_empty() {
            self.values.push(trimmed.to_owned());
        }
    }

    pub fn add_all<'a>(&mut self, values: impl IntoIterator<Item = &'a str>) {
        for value in values {
            self.add(value);
        }
    }

    pub fn include(&mut self, other: &Self) {
        self.values.extend(other.values.iter().cloned());
    }

    pub fn values(&self) -> Vec<String> {
        self.values.clone()
    }

    pub fn redact(&self, text: &str) -> String {
        if self.values.is_empty() || text.is_empty() {
            return text.to_owned();
        }
        let mut forms = Vec::with_capacity(self.values.len() * 4);
        let mut seen = HashSet::new();
        for value in &self.values {
            for candidate in secret_forms(value) {
                if !candidate.is_empty() && seen.insert(candidate.clone()) {
                    forms.push(candidate);
                }
            }
        }
        forms.sort_by_key(|a| std::cmp::Reverse(a.len()));

        let mut output = text.to_owned();
        for form in &forms {
            if output.contains(form.as_str()) {
                output = output.replace(form.as_str(), REDACTED_PLACEHOLDER);
            }
        }
        output
    }

    pub fn contains(&self, text: &str) -> bool {
        self.redact(text) != text
    }
}

fn secret_forms(value: &str) -> Vec<String> {
    let mut forms = vec![value.to_owned()];
    if let Ok(json_encoded) = serde_json::to_string(value)
        && json_encoded.len() >= 2
    {
        let inner = &json_encoded[1..json_encoded.len() - 1];
        forms.push(inner.to_owned());
        let html_escaped = inner
            .replace('<', "\\u003c")
            .replace('>', "\\u003e")
            .replace('&', "\\u0026");
        forms.push(html_escaped);
    }
    let query_encoded = url::form_urlencoded::byte_serialize(value.as_bytes()).collect::<String>();
    forms.push(query_encoded);
    forms
}

pub fn redact_headers(headers: &HeaderMap, sensitive_names: &[&str]) -> Vec<(String, String)> {
    let lowered: HashSet<String> = sensitive_names
        .iter()
        .map(|name| name.to_ascii_lowercase())
        .collect();
    headers
        .iter()
        .map(|(name, value)| {
            let key = name.as_str().to_owned();
            let val = if lowered.contains(&key)
                || matches!(
                    key.as_str(),
                    "authorization"
                        | "proxy-authorization"
                        | "cookie"
                        | "set-cookie"
                        | "x-api-key"
                        | "api-key"
                ) {
                REDACTED_PLACEHOLDER.to_owned()
            } else {
                value.to_str().unwrap_or("<binary>").to_owned()
            };
            (key, val)
        })
        .collect()
}

pub fn redact_url_query(raw_url: &str, sensitive_params: &[&str]) -> String {
    let Ok(mut parsed) = Url::parse(raw_url) else {
        return raw_url.to_owned();
    };
    if parsed.query().is_none() {
        return raw_url.to_owned();
    }
    let lowered: HashSet<String> = sensitive_params
        .iter()
        .map(|p| p.to_ascii_lowercase())
        .collect();
    let pairs: Vec<(String, String)> = parsed
        .query_pairs()
        .map(|(k, v)| {
            let key_lower = k.to_ascii_lowercase();
            let is_sensitive = lowered.contains(&key_lower)
                || matches!(
                    key_lower.as_str(),
                    "key" | "api_key" | "apikey" | "token" | "access_token" | "secret"
                );
            if is_sensitive {
                (k.into_owned(), REDACTED_PLACEHOLDER.to_owned())
            } else {
                (k.into_owned(), v.into_owned())
            }
        })
        .collect();
    {
        let mut serializer = parsed.query_pairs_mut();
        serializer.clear();
        for (k, v) in pairs {
            serializer.append_pair(&k, &v);
        }
    }
    parsed.into()
}

#[cfg(test)]
mod tests {
    use super::*;
    use http::header::{HeaderName, HeaderValue};

    #[test]
    fn redacts_raw_json_html_escaped_and_query_encoded_secrets_longest_first() {
        let mut sensitive = Sensitive::default();
        sensitive.add("  sk-short  ");
        sensitive.add("sk-short-and-longer<tag>&v=1");

        let raw = "header: sk-short-and-longer<tag>&v=1 and sk-short";
        assert_eq!(sensitive.redact(raw), "header: [REDACTED] and [REDACTED]");

        let json_escaped = r#"{"err":"sk-short-and-longer\u003ctag\u003e\u0026v=1"}"#;
        assert_eq!(sensitive.redact(json_escaped), r#"{"err":"[REDACTED]"}"#);
        assert!(sensitive.contains(json_escaped));
    }

    #[test]
    fn redacts_sensitive_headers_and_url_query_params() {
        let mut headers = HeaderMap::new();
        headers.insert(
            HeaderName::from_static("authorization"),
            HeaderValue::from_static("Bearer top-secret"),
        );
        headers.insert(
            HeaderName::from_static("x-custom-secret"),
            HeaderValue::from_static("hidden"),
        );
        headers.insert(
            HeaderName::from_static("content-type"),
            HeaderValue::from_static("application/json"),
        );

        let redacted = redact_headers(&headers, &["X-Custom-Secret"]);
        assert!(redacted.contains(&("authorization".to_owned(), "[REDACTED]".to_owned())));
        assert!(redacted.contains(&("x-custom-secret".to_owned(), "[REDACTED]".to_owned())));
        assert!(redacted.contains(&("content-type".to_owned(), "application/json".to_owned())));

        let url = redact_url_query(
            "https://api.example.com/v1/models?key=AIzaSecret&beta=true&custom=val",
            &["custom"],
        );
        assert!(!url.contains("AIzaSecret"));
        assert!(!url.contains("custom=val"));
        assert!(url.contains("beta=true"));
    }
}
