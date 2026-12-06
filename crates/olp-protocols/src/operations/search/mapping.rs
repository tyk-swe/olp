use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use olp_domain::oif::{Document, Kind, Limits, OifResult, Provenance, Request, Value, parse_json};
use serde_json::{Map, json};
use sha2::{Digest, Sha256};

use crate::operations::value::{
    format_iso_date, member, optional, parse_iso_date, parse_us_date, raw_json, string_val,
    violation,
};
use crate::operations::{Mapping, OperationError, OperationView};

use super::{BRAVE, EXA, PARALLEL, PERPLEXITY, TAVILY, identity, invalid, request_limit};

pub fn mappings() -> Vec<Mapping> {
    [
        (TAVILY, "search-perplexity-tavily/1"),
        (EXA, "search-perplexity-exa/1"),
        (PARALLEL, "search-perplexity-parallel/1"),
        (BRAVE, "search-perplexity-brave/1"),
    ]
    .into_iter()
    .map(|(target, evidence)| Mapping {
        source: identity(PERPLEXITY),
        target: identity(target),
        lower: Arc::new(move |s, v| lower(s, v, target)),
        validate_effective: None,
        project: Arc::new(project),
        evidence: evidence.to_owned(),
    })
    .collect()
}

fn parse_document(v: &serde_json::Value) -> Result<Document, OperationError> {
    parse_json(&raw_json(v), Limits::default()).map_err(|e| OperationError::Oif(e.into()))
}

fn root_domain(entry: &str) -> bool {
    if entry.starts_with('.')
        || entry
            .chars()
            .any(|c| matches!(c, '/' | ' ' | ':' | '\\' | '@'))
    {
        return false;
    }
    for label in entry.split('.') {
        if label.is_empty()
            || !label
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        {
            return false;
        }
    }
    entry.contains('.')
}

fn lower(
    source: &Request,
    view: &OperationView,
    target: &str,
) -> Result<(Document, Vec<Provenance>), OperationError> {
    let OperationView::SearchRequest(r) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let root = source.document().root();
    for m in root.members() {
        match m.name.as_str() {
            "query" | "max_results" | "search_type" | "search_domain_filter" => {}
            "search_after_date_filter" | "search_before_date_filter" => {
                if target != BRAVE {
                    return Err(invalid(&m.name));
                }
            }
            _ => return Err(invalid(&m.name)),
        }
    }
    if !r.web_only {
        return Err(invalid("search_type"));
    }
    let query = string_val(&member(&root, "query"));
    let out = match target {
        TAVILY => {
            if !r.domains.is_empty() {
                return Err(invalid("search_domain_filter"));
            }
            json!({"query": query, "max_results": r.max})
        }
        EXA => {
            let mut obj = Map::new();
            obj.insert("query".to_owned(), json!(query));
            obj.insert("numResults".to_owned(), json!(r.max));
            obj.insert("contents".to_owned(), json!({"highlights": true}));
            if !r.domains.is_empty() {
                let name = if r.deny {
                    "excludeDomains"
                } else {
                    "includeDomains"
                };
                let mut list = Vec::with_capacity(r.domains.len() * 2);
                for d in &r.domains {
                    if !root_domain(d) {
                        return Err(invalid("search_domain_filter"));
                    }
                    list.push(json!(d));
                    list.push(json!(format!("*.{d}")));
                }
                obj.insert(name.to_owned(), serde_json::Value::Array(list));
            }
            serde_json::Value::Object(obj)
        }
        PARALLEL => {
            let mut settings = Map::new();
            settings.insert("max_results".to_owned(), json!(r.max));
            if !r.domains.is_empty() {
                let name = if r.deny {
                    "exclude_domains"
                } else {
                    "include_domains"
                };
                let mut list = Vec::with_capacity(r.domains.len());
                for d in &r.domains {
                    if !d.contains('.')
                        || d.chars().any(|c| matches!(c, ' ' | '\\' | '@'))
                        || d.contains("://")
                    {
                        return Err(invalid("search_domain_filter"));
                    }
                    list.push(json!(d));
                }
                settings.insert("source_policy".to_owned(), json!({name: list}));
            }
            json!({"search_queries": [query], "advanced_settings": settings})
        }
        BRAVE => {
            if !r.domains.is_empty() {
                return Err(invalid("search_domain_filter"));
            }
            let freshness = brave_freshness(&root)?;
            let mut obj = Map::new();
            obj.insert("q".to_owned(), json!(query));
            obj.insert("count".to_owned(), json!(r.max));
            obj.insert("result_filter".to_owned(), json!("web"));
            if !freshness.is_empty() {
                obj.insert("freshness".to_owned(), json!(freshness));
            }
            serde_json::Value::Object(obj)
        }
        _ => json!({}),
    };
    let doc = parse_document(&out)?;
    Ok((doc, Vec::new()))
}

fn brave_freshness(root: &Value) -> Result<String, OperationError> {
    let after = member(root, "search_after_date_filter");
    let before = member(root, "search_before_date_filter");
    let after_set = !optional(&after);
    let before_set = !optional(&before);
    if !after_set && !before_set {
        return Ok(String::new());
    }
    if !after_set {
        return Err(invalid("search_before_date_filter"));
    }
    if !before_set {
        return Err(invalid("search_after_date_filter"));
    }
    let Some(from) = parse_us_date(&string_val(&after)) else {
        return Err(invalid("search_after_date_filter"));
    };
    let Some(to) = parse_us_date(&string_val(&before)) else {
        return Err(invalid("search_before_date_filter"));
    };
    if from > to {
        return Err(invalid("search_after_date_filter"));
    }
    Ok(format!(
        "{}to{}",
        format_iso_date(from),
        format_iso_date(to)
    ))
}

fn search_id() -> String {
    static SEQ: AtomicU64 = AtomicU64::new(1);
    let seq = SEQ.fetch_add(1, Ordering::Relaxed);
    let nanos = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0u128, |d| d.as_nanos());
    let mut hasher = Sha256::new();
    hasher.update(nanos.to_le_bytes());
    hasher.update(std::process::id().to_le_bytes());
    hasher.update(seq.to_le_bytes());
    let digest = hasher.finalize();
    format!("search_{}", hex::encode(&digest[..16]))
}

fn date_prefix(v: &Value) -> serde_json::Value {
    if v.kind() != Kind::String {
        return serde_json::Value::Null;
    }
    let s = string_val(v);
    if s.len() >= 10
        && let Some(prefix) = s.get(..10)
        && parse_iso_date(prefix).is_some()
    {
        return json!(prefix);
    }
    serde_json::Value::Null
}

fn project(
    source: &Request,
    result: &OifResult,
    view: &OperationView,
    _route: &str,
) -> Result<Document, OperationError> {
    let OperationView::SearchResult(projected) = view else {
        return Err(violation("/view", "operation_view"));
    };
    let root = result.source().root();
    let dialect = projected.source.descriptor().dialect.id.as_str();
    let rows = if dialect == BRAVE {
        member(&member(&root, "web"), "results")
    } else {
        member(&root, "results")
    };
    let max = request_limit(source);
    let mut out = Vec::new();
    for (i, row) in rows.elements().iter().enumerate() {
        if i64::try_from(i).unwrap_or(i64::MAX) >= max {
            return Err(violation("/results", "search_result_count"));
        }
        let snippet = match dialect {
            TAVILY => {
                let v = member(row, "content");
                if v.kind() == Kind::String {
                    string_val(&v)
                } else {
                    String::new()
                }
            }
            EXA => join_texts(&member(row, "highlights")),
            PARALLEL => join_texts(&member(row, "excerpts")),
            BRAVE => {
                let v = member(row, "description");
                if v.kind() == Kind::String {
                    string_val(&v)
                } else {
                    String::new()
                }
            }
            _ => String::new(),
        };
        let date = match dialect {
            EXA => date_prefix(&member(row, "publishedDate")),
            PARALLEL => date_prefix(&member(row, "publish_date")),
            BRAVE => date_prefix(&member(row, "page_age")),
            _ => serde_json::Value::Null,
        };
        let title_val = member(row, "title");
        let title = if title_val.kind() == Kind::String {
            string_val(&title_val)
        } else {
            String::new()
        };
        out.push(json!({
            "title": title,
            "url": string_val(&member(row, "url")),
            "snippet": snippet,
            "date": date,
            "last_updated": serde_json::Value::Null,
        }));
    }
    parse_document(&json!({"id": search_id(), "results": out}))
}

fn join_texts(v: &Value) -> String {
    v.elements()
        .iter()
        .filter(|e| e.kind() == Kind::String)
        .map(string_val)
        .collect::<Vec<String>>()
        .join("\n...\n")
}
