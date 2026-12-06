use std::collections::BTreeMap;
use std::sync::Arc;

use olp_domain::oif::{Identity, Kind, OifResult, Request};
use serde_json::json;

use crate::operations::value::{
    error, int_val, invalid as base_invalid, member, object_schema, optional, raw_json, string_val,
    violation,
};
use crate::operations::{
    Address, Dialect, OperationError, OperationView, REVISION, Text, TransportShape,
};

mod mapping;
mod output;
mod requests;

pub use mapping::mappings;

pub const PERPLEXITY: &str = "perplexity-search";
pub const TAVILY: &str = "tavily-search";
pub const EXA: &str = "exa-search";
pub const PARALLEL: &str = "parallel-search";
pub const BRAVE: &str = "brave-search";

pub(crate) const MAX_ROWS: usize = 20;
pub(crate) const MAX_ROWS_I64: i64 = 20;

pub(crate) fn identity(id: &str) -> Identity {
    Identity::new(id, REVISION)
}

pub(crate) fn invalid(path: &str) -> OperationError {
    base_invalid(
        path,
        "The field is outside the frozen native search contract.",
    )
}

pub(crate) fn conflict(path: &str) -> OperationError {
    error(
        "policy_conflict",
        path,
        "output_policy_coverage",
        "The output policy cannot inspect this native search result.",
    )
}

#[derive(Debug, Clone)]
pub struct SearchRequest {
    pub source: Request,
    pub max: i64,
    pub domains: Vec<String>,
    pub deny: bool,
    pub web_only: bool,
}

#[derive(Debug, Clone)]
pub struct SearchResult {
    pub source: OifResult,
}

pub fn definitions() -> Vec<Dialect> {
    vec![
        search_dialect(
            PERPLEXITY,
            "openai",
            "https://docs.perplexity.ai/api-reference/search-post",
            "search",
            TransportShape::Json,
            object_schema(
                &json!({
                    "query": {"type": "string"},
                    "max_results": {"type": "integer", "minimum": 1, "maximum": MAX_ROWS},
                }),
                &["query"],
            ),
            object_schema(
                &json!({"id": {"type": "string"}, "results": {"type": "array"}}),
                &["id", "results"],
            ),
        ),
        search_dialect(
            TAVILY,
            "native",
            "https://docs.tavily.com/api-reference/endpoint/search",
            "search",
            TransportShape::Json,
            object_schema(
                &json!({"query": {"type": "string"}, "max_results": {"type": "integer"}}),
                &["query", "max_results"],
            ),
            object_schema(&json!({"results": {"type": "array"}}), &["results"]),
        ),
        search_dialect(
            EXA,
            "native",
            "https://docs.exa.ai/reference/search",
            "search",
            TransportShape::Json,
            object_schema(
                &json!({
                    "query": {"type": "string"},
                    "numResults": {"type": "integer"},
                    "contents": {"type": "object"},
                }),
                &["query", "numResults", "contents"],
            ),
            object_schema(&json!({"results": {"type": "array"}}), &["results"]),
        ),
        search_dialect(
            PARALLEL,
            "native",
            "https://docs.parallel.ai/api-reference/search",
            "search",
            TransportShape::Json,
            object_schema(
                &json!({
                    "search_queries": {"type": "array"},
                    "advanced_settings": {"type": "object"},
                }),
                &["search_queries", "advanced_settings"],
            ),
            object_schema(&json!({"results": {"type": "array"}}), &["results"]),
        ),
        search_dialect(
            BRAVE,
            "native",
            "https://api-dashboard.search.brave.com/api-reference/web/search/get",
            "res/v1/web/search",
            TransportShape::GetQuery {
                query: Arc::new(requests::brave_query),
            },
            object_schema(
                &json!({
                    "q": {"type": "string"},
                    "count": {"type": "integer", "minimum": 1, "maximum": MAX_ROWS},
                }),
                &["q", "count"],
            ),
            object_schema(&json!({"web": {"type": "object"}}), &["web"]),
        ),
    ]
}

fn search_dialect(
    id: &'static str,
    surface: &'static str,
    documentation: &'static str,
    relative_path: &'static str,
    transport: TransportShape,
    request_schema: Vec<u8>,
    result_schema: Vec<u8>,
) -> Dialect {
    Dialect {
        identity: identity(id),
        operation: identity("search"),
        surface: surface.to_owned(),
        label: format!("{id} web search"),
        documentation: documentation.to_owned(),
        address: Address::relative(relative_path),
        transport,
        request_schema,
        result_schema,
        defaults: BTreeMap::new(),
        request: Arc::new(move |src| requests::parse_request(src, id)),
        result: Arc::new(move |req, res| parse_result(req, res, id)),
        validate_route: None,
        bind_model: None,
        bind_result_model: None,
        estimate: None,
        usage: None,
        required_client: None,
        input_text: Some(Arc::new(move |req| input_text(req, id))),
        output_text: Some(Arc::new(move |res| output::output_text(res, id))),
        document_location: None,
        fetched_document: None,
        probe: Arc::new(move |_| probe_body(id)),
        evidence: format!("{id}-results/1"),
    }
}

fn probe_body(id: &str) -> Vec<u8> {
    match id {
        EXA => raw_json(&json!({
            "query": "OLP certification probe",
            "numResults": 1,
            "contents": {"highlights": true},
        })),
        PARALLEL => raw_json(&json!({
            "search_queries": ["OLP certification probe"],
            "advanced_settings": {"max_results": 1},
        })),
        BRAVE => raw_json(&json!({
            "q": "OLP certification probe",
            "count": 1,
            "result_filter": "web",
        })),
        _ => raw_json(&json!({"query": "OLP certification probe", "max_results": 1})),
    }
}

fn parse_result(
    request: &Request,
    source: &OifResult,
    id: &str,
) -> Result<OperationView, OperationError> {
    let _ = requests::parse_request(request, id)?;
    let root = source.source().root();
    if id == BRAVE {
        if root.kind() != Kind::Object {
            return Err(violation("/result", "search_result_object"));
        }
        let web = member(&root, "web");
        if optional(&web) {
            return Ok(OperationView::SearchResult(SearchResult {
                source: source.clone(),
            }));
        }
        let rows = member(&web, "results");
        if rows.kind() != Kind::Array {
            return Err(violation("/web/results", "search_results"));
        }
        let count = int_val(&member(&request.document().root(), "count"));
        if count.is_none_or(|c| i64::try_from(rows.len()).unwrap_or(i64::MAX) > c) {
            return Err(violation("/web/results", "search_result_count"));
        }
        for (i, row) in rows.elements().iter().enumerate() {
            if member(row, "url").kind() != Kind::String {
                return Err(violation(
                    format!("/web/results/{i}/url"),
                    "search_result_url",
                ));
            }
        }
        return Ok(OperationView::SearchResult(SearchResult {
            source: source.clone(),
        }));
    }
    let results = member(&root, "results");
    if results.kind() != Kind::Array {
        return Err(violation("/results", "search_results"));
    }
    if id == PERPLEXITY {
        if member(&root, "id").kind() != Kind::String {
            return Err(violation("/id", "search_id"));
        }
        let want = request_limit(request);
        if i64::try_from(results.len()).unwrap_or(i64::MAX) > want {
            return Err(violation("/results", "search_result_count"));
        }
        for (i, row) in results.elements().iter().enumerate() {
            for name in ["title", "url", "snippet"] {
                if member(row, name).kind() != Kind::String {
                    return Err(violation(
                        format!("/results/{i}/{name}"),
                        "search_result_fields",
                    ));
                }
            }
        }
    } else {
        for (i, row) in results.elements().iter().enumerate() {
            if member(row, "url").kind() != Kind::String {
                return Err(violation(format!("/results/{i}/url"), "search_result_url"));
            }
        }
    }
    Ok(OperationView::SearchResult(SearchResult {
        source: source.clone(),
    }))
}

pub(crate) fn request_limit(request: &Request) -> i64 {
    int_val(&member(&request.document().root(), "max_results"))
        .filter(|&v| (1..=MAX_ROWS_I64).contains(&v))
        .unwrap_or(10)
}

fn input_text(request: &Request, id: &str) -> Result<Vec<Text>, OperationError> {
    let _ = requests::parse_request(request, id)?;
    let root = request.document().root();
    if id == BRAVE {
        return Ok(vec![Text {
            pointer: "/q".to_owned(),
            value: string_val(&member(&root, "q")),
        }]);
    }
    if id == PARALLEL {
        return Ok(member(&root, "search_queries")
            .elements()
            .iter()
            .enumerate()
            .map(|(i, q)| Text {
                pointer: format!("/search_queries/{i}"),
                value: string_val(q),
            })
            .collect());
    }
    Ok(vec![Text {
        pointer: "/query".to_owned(),
        value: string_val(&member(&root, "query")),
    }])
}
