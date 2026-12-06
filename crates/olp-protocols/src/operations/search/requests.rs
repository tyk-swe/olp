use std::collections::BTreeMap;

use olp_domain::oif::{Kind, Request, Value};

use crate::operations::value::{int_val, member, optional, parse_iso_date, string_val};
use crate::operations::{OperationError, OperationView};

use super::{
    BRAVE, EXA, MAX_ROWS, MAX_ROWS_I64, PARALLEL, PERPLEXITY, SearchRequest, TAVILY, invalid,
};

const MAX_BRAVE_QUERY_CHARS: usize = 600;

const DATE_FILTERS: &[&str] = &[
    "search_after_date_filter",
    "search_before_date_filter",
    "last_updated_after_filter",
    "last_updated_before_filter",
    "search_recency_filter",
];

pub(crate) fn parse_request(source: &Request, id: &str) -> Result<OperationView, OperationError> {
    let root = source.document().root();
    if root.kind() != Kind::Object {
        return Err(invalid("request"));
    }
    let mut req = SearchRequest {
        source: source.clone(),
        max: 0,
        domains: Vec::new(),
        deny: false,
        web_only: true,
    };
    match id {
        PERPLEXITY => perplexity_request(&mut req, &root)?,
        TAVILY => {
            for m in root.members() {
                if !matches!(m.name.as_str(), "query" | "max_results") {
                    return Err(invalid(&m.name));
                }
            }
            bounded_query(&root, "max_results")?;
        }
        EXA => exa_request(&root)?,
        PARALLEL => parallel_request(&root)?,
        BRAVE => brave_request(&root)?,
        _ => {}
    }
    Ok(OperationView::SearchRequest(req))
}

fn domains(root: &Value) -> Result<(Vec<String>, bool), OperationError> {
    let filter = member(root, "search_domain_filter");
    if optional(&filter) {
        return Ok((Vec::new(), false));
    }
    if filter.kind() != Kind::Array || filter.is_empty() || filter.len() > MAX_ROWS {
        return Err(invalid("search_domain_filter"));
    }
    let mut entries = Vec::with_capacity(filter.len());
    let mut deny = false;
    for (i, e) in filter.elements().iter().enumerate() {
        if e.kind() != Kind::String {
            return Err(invalid("search_domain_filter"));
        }
        let raw = string_val(e);
        let (denied, entry) = match raw.strip_prefix('-') {
            Some(rest) => (true, rest),
            None => (false, raw.as_str()),
        };
        if i == 0 {
            deny = denied;
        } else if denied != deny {
            return Err(invalid("search_domain_filter"));
        }
        if entry.is_empty() {
            return Err(invalid("search_domain_filter"));
        }
        entries.push(entry.to_owned());
    }
    Ok((entries, deny))
}

fn exa_request(root: &Value) -> Result<(), OperationError> {
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "query" | "numResults" | "contents" | "includeDomains" | "excludeDomains"
        ) {
            return Err(invalid(&m.name));
        }
    }
    bounded_query(root, "numResults")?;
    let c = member(root, "contents");
    if c.kind() != Kind::Object {
        return Err(invalid("contents"));
    }
    for m in c.members() {
        if m.name != "highlights" || m.value.raw() != "true" {
            return Err(invalid(&format!("contents.{}", m.name)));
        }
    }
    for name in ["includeDomains", "excludeDomains"] {
        let v = member(root, name);
        if !optional(&v) {
            if v.kind() != Kind::Array || v.len() > 2 * MAX_ROWS {
                return Err(invalid(name));
            }
            for e in v.elements() {
                if e.kind() != Kind::String {
                    return Err(invalid(name));
                }
            }
        }
    }
    Ok(())
}

fn parallel_request(root: &Value) -> Result<(), OperationError> {
    for m in root.members() {
        if !matches!(m.name.as_str(), "search_queries" | "advanced_settings") {
            return Err(invalid(&m.name));
        }
    }
    let queries = member(root, "search_queries");
    if queries.kind() != Kind::Array || queries.is_empty() || queries.len() > MAX_ROWS {
        return Err(invalid("search_queries"));
    }
    for e in queries.elements() {
        if e.kind() != Kind::String {
            return Err(invalid("search_queries"));
        }
    }
    let settings = member(root, "advanced_settings");
    if settings.kind() != Kind::Object {
        return Err(invalid("advanced_settings"));
    }
    for m in settings.members() {
        match m.name.as_str() {
            "max_results" => {
                if int_val(&m.value).is_none_or(|n| !(1..=MAX_ROWS_I64).contains(&n)) {
                    return Err(invalid("advanced_settings.max_results"));
                }
            }
            "source_policy" => {
                if m.value.kind() != Kind::Object {
                    return Err(invalid("advanced_settings.source_policy"));
                }
                for p in m.value.members() {
                    if !matches!(p.name.as_str(), "include_domains" | "exclude_domains")
                        || p.value.kind() != Kind::Array
                        || p.value.len() > MAX_ROWS
                    {
                        return Err(invalid(&format!(
                            "advanced_settings.source_policy.{}",
                            p.name
                        )));
                    }
                    for e in p.value.elements() {
                        if e.kind() != Kind::String {
                            return Err(invalid(&format!(
                                "advanced_settings.source_policy.{}",
                                p.name
                            )));
                        }
                    }
                }
            }
            _ => return Err(invalid(&format!("advanced_settings.{}", m.name))),
        }
    }
    if member(&settings, "max_results").kind() != Kind::Number {
        return Err(invalid("advanced_settings.max_results"));
    }
    Ok(())
}

fn brave_request(root: &Value) -> Result<(), OperationError> {
    for m in root.members() {
        if !matches!(
            m.name.as_str(),
            "q" | "count" | "offset" | "freshness" | "result_filter"
        ) {
            return Err(invalid(&m.name));
        }
    }
    let q = member(root, "q");
    let q_str = string_val(&q);
    if q.kind() != Kind::String || q_str.is_empty() || q_str.chars().count() > MAX_BRAVE_QUERY_CHARS
    {
        return Err(invalid("q"));
    }
    if int_val(&member(root, "count")).is_none_or(|n| !(1..=MAX_ROWS_I64).contains(&n)) {
        return Err(invalid("count"));
    }
    let offset = member(root, "offset");
    if !optional(&offset) && int_val(&offset).is_none_or(|n| !(0..=9).contains(&n)) {
        return Err(invalid("offset"));
    }
    let freshness = member(root, "freshness");
    if !optional(&freshness)
        && (freshness.kind() != Kind::String || !valid_freshness(&string_val(&freshness)))
    {
        return Err(invalid("freshness"));
    }
    let filter = member(root, "result_filter");
    if !optional(&filter) && (filter.kind() != Kind::String || string_val(&filter) != "web") {
        return Err(invalid("result_filter"));
    }
    Ok(())
}

fn valid_freshness(value: &str) -> bool {
    if matches!(value, "pd" | "pw" | "pm" | "py") {
        return true;
    }
    let Some((start, end)) = value.split_once("to") else {
        return false;
    };
    match (parse_iso_date(start), parse_iso_date(end)) {
        (Some(from), Some(to)) => from <= to,
        _ => false,
    }
}

pub(crate) fn brave_query(request: &Request) -> Result<BTreeMap<String, String>, OperationError> {
    let _ = parse_request(request, BRAVE)?;
    let root = request.document().root();
    let mut values = BTreeMap::new();
    values.insert("q".to_owned(), string_val(&member(&root, "q")));
    let count = int_val(&member(&root, "count")).unwrap_or(0);
    values.insert("count".to_owned(), count.to_string());
    let offset = member(&root, "offset");
    if !optional(&offset)
        && let Some(n) = int_val(&offset)
    {
        values.insert("offset".to_owned(), n.to_string());
    }
    let freshness = member(&root, "freshness");
    if !optional(&freshness) {
        values.insert("freshness".to_owned(), string_val(&freshness));
    }
    values.insert("result_filter".to_owned(), "web".to_owned());
    values.insert("text_decorations".to_owned(), "false".to_owned());
    Ok(values)
}

fn bounded_query(root: &Value, maximum: &str) -> Result<(), OperationError> {
    if member(root, "query").kind() != Kind::String {
        return Err(invalid("query"));
    }
    if int_val(&member(root, maximum)).is_none_or(|n| !(1..=MAX_ROWS_I64).contains(&n)) {
        return Err(invalid(maximum));
    }
    Ok(())
}

fn perplexity_request(r: &mut SearchRequest, root: &Value) -> Result<(), OperationError> {
    for m in root.members() {
        let allowed = matches!(
            m.name.as_str(),
            "query"
                | "max_results"
                | "search_type"
                | "max_tokens"
                | "max_tokens_per_page"
                | "country"
                | "search_language_filter"
                | "search_domain_filter"
        ) || DATE_FILTERS.contains(&m.name.as_str());
        if !allowed {
            return Err(invalid(&m.name));
        }
    }
    if member(root, "query").kind() != Kind::String {
        return Err(invalid("query"));
    }
    r.max = 10;
    let max_res = member(root, "max_results");
    if !optional(&max_res) {
        let Some(n) = int_val(&max_res).filter(|&n| (1..=MAX_ROWS_I64).contains(&n)) else {
            return Err(invalid("max_results"));
        };
        r.max = n;
    }
    let search_type = member(root, "search_type");
    if !optional(&search_type) {
        if search_type.kind() != Kind::String {
            return Err(invalid("search_type"));
        }
        r.web_only = string_val(&search_type) == "web";
    }
    for name in ["max_tokens", "max_tokens_per_page"] {
        let v = member(root, name);
        if !optional(&v) && int_val(&v).is_none_or(|n| !(1..=1_000_000).contains(&n)) {
            return Err(invalid(name));
        }
    }
    let country = member(root, "country");
    if !optional(&country) && (country.kind() != Kind::String || string_val(&country).len() != 2) {
        return Err(invalid("country"));
    }
    let lang = member(root, "search_language_filter");
    if !optional(&lang) {
        if lang.kind() != Kind::Array || lang.len() > MAX_ROWS {
            return Err(invalid("search_language_filter"));
        }
        for e in lang.elements() {
            if e.kind() != Kind::String || string_val(&e).len() != 2 {
                return Err(invalid("search_language_filter"));
            }
        }
    }
    for name in DATE_FILTERS {
        let v = member(root, name);
        if !optional(&v) && v.kind() != Kind::String {
            return Err(invalid(name));
        }
    }
    let (entries, deny) = domains(root)?;
    r.domains = entries;
    r.deny = deny;
    Ok(())
}
