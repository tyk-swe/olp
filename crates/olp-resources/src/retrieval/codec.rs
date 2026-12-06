use std::collections::BTreeMap;

use olp_domain::ids::{
    RETRIEVAL_AZURE, RETRIEVAL_BEDROCK, RETRIEVAL_VERTEX, valid_retrieval_resource,
};
use olp_domain::oif::{Kind, Limits, parse_json};
use serde_json::{Map, Value};

use crate::retrieval::{
    RetrievalError, RetrievalFields, RetrievalFilter, RetrievalQuery, RetrievalResult,
    validate_fields,
};

pub fn encode_query(
    backend: &str,
    resource: &str,
    fields: &RetrievalFields,
    raw: &[u8],
) -> Result<Vec<u8>, RetrievalError> {
    let doc = parse_json(
        raw,
        Limits {
            max_bytes: 1 << 20,
            ..Limits::default()
        },
    )
    .map_err(|_| {
        RetrievalError::InvalidQuery("one unambiguous JSON query object required".to_owned())
    })?;
    if doc.root().kind() != Kind::Object {
        return Err(RetrievalError::InvalidQuery(
            "one unambiguous JSON query object required".to_owned(),
        ));
    }
    if !valid_retrieval_resource(backend, resource) {
        return Err(RetrievalError::InvalidQuery(
            "invalid backend resource".to_owned(),
        ));
    }
    validate_fields(backend, fields)?;
    let query: RetrievalQuery = serde_json::from_slice(raw)
        .map_err(|e| RetrievalError::InvalidQuery(format!("invalid retrieval query: {e}")))?;
    if query.query.trim().is_empty() || query.query.len() > 20_000 {
        return Err(RetrievalError::InvalidQuery(
            "query must contain 1-20000 bytes".to_owned(),
        ));
    }
    let limit = query.max_num_results.unwrap_or(10);
    if !(1..=100).contains(&limit) {
        return Err(RetrievalError::InvalidQuery(
            "max_num_results must be between 1 and 100".to_owned(),
        ));
    }
    let has_thresholds =
        query.vector_distance_threshold.is_some() || query.vector_similarity_threshold.is_some();
    if has_thresholds
        && (backend != RETRIEVAL_VERTEX
            || (query.vector_distance_threshold.is_some()
                && query.vector_similarity_threshold.is_some()))
    {
        return Err(RetrievalError::InvalidQuery(
            "vector thresholds require Vertex and exactly one threshold".to_owned(),
        ));
    }

    let body = match backend {
        RETRIEVAL_BEDROCK => encode_bedrock_query(&query, fields, limit)?,
        RETRIEVAL_VERTEX => encode_vertex_query(&query, resource, limit)?,
        RETRIEVAL_AZURE => encode_azure_query(&query, fields, limit)?,
        _ => {
            return Err(RetrievalError::InvalidQuery(
                "unsupported retrieval backend".to_owned(),
            ));
        }
    };
    Ok(serde_json::to_vec(&body)?)
}

fn encode_bedrock_query(
    query: &RetrievalQuery,
    fields: &RetrievalFields,
    limit: i64,
) -> Result<Value, RetrievalError> {
    let mut cfg = Map::new();
    cfg.insert("numberOfResults".to_owned(), Value::from(limit));
    if let Some(ref filter) = query.filters {
        cfg.insert(
            "filter".to_owned(),
            encode_bedrock_filter(filter, fields, 0)?,
        );
    }
    Ok(serde_json::json!({
        "retrievalQuery": { "text": query.query },
        "retrievalConfiguration": { "vectorSearchConfiguration": Value::Object(cfg) }
    }))
}

fn encode_vertex_query(
    query: &RetrievalQuery,
    resource: &str,
    limit: i64,
) -> Result<Value, RetrievalError> {
    if query.filters.is_some() {
        return Err(RetrievalError::InvalidQuery(
            "Vertex metadata filters are not supported by this binding; use a supported vector threshold".to_owned(),
        ));
    }
    let mut cfg = Map::new();
    cfg.insert("topK".to_owned(), Value::from(limit));
    if let Some(ref dist) = query.vector_distance_threshold {
        cfg.insert(
            "filter".to_owned(),
            serde_json::json!({ "vectorDistanceThreshold": dist }),
        );
    }
    if let Some(ref sim) = query.vector_similarity_threshold {
        cfg.insert(
            "filter".to_owned(),
            serde_json::json!({ "vectorSimilarityThreshold": sim }),
        );
    }
    Ok(serde_json::json!({
        "query": {
            "text": query.query,
            "ragRetrievalConfig": Value::Object(cfg)
        },
        "vertexRagStore": {
            "ragResources": [{ "ragCorpus": resource }]
        }
    }))
}

fn encode_azure_query(
    query: &RetrievalQuery,
    fields: &RetrievalFields,
    limit: i64,
) -> Result<Value, RetrievalError> {
    let mut cfg = Map::new();
    cfg.insert("search".to_owned(), Value::String(query.query.clone()));
    cfg.insert("top".to_owned(), Value::from(limit));
    if !fields.search.is_empty() {
        cfg.insert(
            "searchFields".to_owned(),
            Value::String(fields.search.join(",")),
        );
    }
    let mut selected = vec![fields.text.clone(), fields.id.clone()];
    for opt in [&fields.title, &fields.url] {
        if !opt.is_empty() {
            selected.push(opt.clone());
        }
    }
    for mapped in fields.metadata.values() {
        selected.push(mapped.clone());
    }
    selected.sort();
    selected.dedup();
    cfg.insert("select".to_owned(), Value::String(selected.join(",")));
    if let Some(ref filter) = query.filters {
        let expr = encode_azure_filter(filter, fields, 0)?;
        cfg.insert("filter".to_owned(), Value::String(expr));
    }
    Ok(Value::Object(cfg))
}

fn validate_filter_leaf<'a>(
    filter: &'a RetrievalFilter,
    fields: &'a RetrievalFields,
    depth: usize,
) -> Result<Option<(&'a str, &'a Value)>, RetrievalError> {
    if depth > 8 {
        return Err(RetrievalError::InvalidQuery(
            "filter nesting exceeds eight levels".to_owned(),
        ));
    }
    if matches!(filter.kind.as_str(), "and" | "or") {
        if !filter.key.is_empty()
            || filter.value.is_some()
            || !(2..=16).contains(&filter.filters.len())
        {
            return Err(RetrievalError::InvalidQuery(
                "compound filters require 2-16 filters".to_owned(),
            ));
        }
        return Ok(None);
    }
    let Some(mapped) = fields.metadata.get(&filter.key) else {
        return Err(RetrievalError::InvalidQuery(
            "unsupported filter or unmapped metadata key".to_owned(),
        ));
    };
    if !filter.filters.is_empty()
        || !matches!(
            filter.kind.as_str(),
            "eq" | "ne" | "gt" | "gte" | "lt" | "lte" | "in" | "nin"
        )
    {
        return Err(RetrievalError::InvalidQuery(
            "unsupported filter or unmapped metadata key".to_owned(),
        ));
    }
    let Some(ref val) = filter.value else {
        return Err(RetrievalError::InvalidQuery(
            "invalid filter value".to_owned(),
        ));
    };
    if matches!(filter.kind.as_str(), "in" | "nin") {
        let Some(items) = val.as_array() else {
            return Err(RetrievalError::InvalidQuery(
                "membership filters require 1-100 values".to_owned(),
            ));
        };
        if !(1..=100).contains(&items.len()) {
            return Err(RetrievalError::InvalidQuery(
                "membership filters require 1-100 values".to_owned(),
            ));
        }
        if !items.iter().all(is_scalar_value) {
            return Err(RetrievalError::InvalidQuery(
                "membership values must be scalar".to_owned(),
            ));
        }
    } else if !is_scalar_value(val) {
        return Err(RetrievalError::InvalidQuery(
            "filter value must be scalar".to_owned(),
        ));
    }
    if val.is_boolean() && !matches!(filter.kind.as_str(), "eq" | "ne") {
        return Err(RetrievalError::InvalidQuery(
            "boolean filters require equality".to_owned(),
        ));
    }
    Ok(Some((mapped.as_str(), val)))
}

const fn is_scalar_value(v: &Value) -> bool {
    matches!(v, Value::String(_) | Value::Number(_) | Value::Bool(_))
}

fn encode_bedrock_filter(
    filter: &RetrievalFilter,
    fields: &RetrievalFields,
    depth: usize,
) -> Result<Value, RetrievalError> {
    let Some((name, val)) = validate_filter_leaf(filter, fields, depth)? else {
        let mut children = Vec::with_capacity(filter.filters.len());
        for child in &filter.filters {
            children.push(encode_bedrock_filter(child, fields, depth + 1)?);
        }
        let op = if filter.kind == "or" {
            "orAll"
        } else {
            "andAll"
        };
        let mut out = Map::new();
        out.insert(op.to_owned(), Value::Array(children));
        return Ok(Value::Object(out));
    };
    let op = match filter.kind.as_str() {
        "eq" => "equals",
        "ne" => "notEquals",
        "gt" => "greaterThan",
        "gte" => "greaterThanOrEquals",
        "lt" => "lessThan",
        "lte" => "lessThanOrEquals",
        "in" => "in",
        _ => "notIn",
    };
    let mut out = Map::new();
    out.insert(
        op.to_owned(),
        serde_json::json!({ "key": name, "value": val }),
    );
    Ok(Value::Object(out))
}

fn odata_literal(v: &Value) -> String {
    match v {
        Value::String(s) => format!("'{}'", s.replace('\'', "''")),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => n.to_string(),
        _ => String::new(),
    }
}

fn encode_azure_filter(
    filter: &RetrievalFilter,
    fields: &RetrievalFields,
    depth: usize,
) -> Result<String, RetrievalError> {
    let Some((name, val)) = validate_filter_leaf(filter, fields, depth)? else {
        let mut parts = Vec::with_capacity(filter.filters.len());
        for child in &filter.filters {
            parts.push(encode_azure_filter(child, fields, depth + 1)?);
        }
        return Ok(format!("({})", parts.join(&format!(" {} ", filter.kind))));
    };
    if matches!(filter.kind.as_str(), "in" | "nin") {
        let (op, joiner) = if filter.kind == "nin" {
            ("ne", " and ")
        } else {
            ("eq", " or ")
        };
        let parts: Vec<String> = val
            .as_array()
            .into_iter()
            .flatten()
            .map(|item| format!("{name} {op} {}", odata_literal(item)))
            .collect();
        return Ok(format!("({})", parts.join(joiner)));
    }
    let op = match filter.kind.as_str() {
        "eq" => "eq",
        "ne" => "ne",
        "gt" => "gt",
        "gte" => "ge",
        "lt" => "lt",
        _ => "le",
    };
    Ok(format!("({name} {op} {})", odata_literal(val)))
}

pub fn decode_results(
    backend: &str,
    fields: &RetrievalFields,
    raw: &[u8],
) -> Result<Vec<RetrievalResult>, RetrievalError> {
    let doc = parse_json(
        raw,
        Limits {
            max_bytes: 32 << 20,
            ..Limits::default()
        },
    )
    .map_err(|_| {
        RetrievalError::InvalidResponse("invalid unambiguous retrieval response".to_owned())
    })?;
    if doc.root().kind() != Kind::Object {
        return Err(RetrievalError::InvalidResponse(
            "invalid unambiguous retrieval response".to_owned(),
        ));
    }
    let envelope: Value = serde_json::from_slice(raw)
        .map_err(|_| RetrievalError::InvalidResponse("invalid retrieval response".to_owned()))?;
    let obj = envelope
        .as_object()
        .ok_or_else(|| RetrievalError::InvalidResponse("invalid retrieval response".to_owned()))?;
    let entries: &[Value] = match backend {
        RETRIEVAL_BEDROCK => obj
            .get("retrievalResults")
            .and_then(Value::as_array)
            .ok_or_else(|| {
                RetrievalError::InvalidResponse("missing retrieval results".to_owned())
            })?,
        RETRIEVAL_VERTEX => match obj.get("contexts") {
            None => return Ok(Vec::new()),
            Some(ctx) => {
                let ctx_obj = ctx.as_object().ok_or_else(|| {
                    RetrievalError::InvalidResponse("invalid Vertex contexts".to_owned())
                })?;
                match ctx_obj.get("contexts") {
                    None => return Ok(Vec::new()),
                    Some(list) => list.as_array().ok_or_else(|| {
                        RetrievalError::InvalidResponse("invalid Vertex contexts".to_owned())
                    })?,
                }
            }
        },
        RETRIEVAL_AZURE => obj
            .get("value")
            .and_then(Value::as_array)
            .ok_or_else(|| RetrievalError::InvalidResponse("missing search results".to_owned()))?,
        _ => {
            return Err(RetrievalError::InvalidResponse(
                "unsupported retrieval backend".to_owned(),
            ));
        }
    };
    if entries.len() > 1000 {
        return Err(RetrievalError::InvalidResponse(
            "too many retrieval results".to_owned(),
        ));
    }
    let mut results = Vec::with_capacity(entries.len());
    for entry in entries {
        let item = entry.as_object().ok_or_else(|| {
            RetrievalError::InvalidResponse("invalid retrieval result".to_owned())
        })?;
        results.push(decode_result_item(backend, fields, item)?);
    }
    Ok(results)
}

fn decode_result_item(
    backend: &str,
    fields: &RetrievalFields,
    item: &Map<String, Value>,
) -> Result<RetrievalResult, RetrievalError> {
    let mut score_kind = "score".to_owned();
    let (text, score, citation, attributes) = match backend {
        RETRIEVAL_BEDROCK => {
            let text = item
                .get("content")
                .and_then(|c| c.get("text"))
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            let score = item.get("score").and_then(Value::as_number).cloned();
            let citation = item.get("location").cloned().unwrap_or(Value::Null);
            let attrs = item
                .get("metadata")
                .and_then(Value::as_object)
                .map(|m| m.iter().map(|(k, v)| (k.clone(), v.clone())).collect())
                .unwrap_or_default();
            (text, score, citation, attrs)
        }
        RETRIEVAL_VERTEX => {
            let text = item
                .get("text")
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            let mut score = item.get("score").and_then(Value::as_number).cloned();
            if let Some(dist) = item.get("distance").and_then(Value::as_number).cloned() {
                score = Some(dist);
                "distance".clone_into(&mut score_kind);
            }
            let citation = serde_json::json!({
                "source_uri": item.get("sourceUri").cloned().unwrap_or(Value::Null),
                "source_display_name": item.get("sourceDisplayName").cloned().unwrap_or(Value::Null),
                "source_name": item.get("sourceName").cloned().unwrap_or(Value::Null),
                "chunk": item.get("chunk").cloned().unwrap_or(Value::Null),
            });
            (text, score, citation, BTreeMap::new())
        }
        RETRIEVAL_AZURE => {
            let text = field_value(item, &fields.text)
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            let score = item
                .get("@search.score")
                .and_then(Value::as_number)
                .cloned();
            let citation = serde_json::json!({
                "id": field_value(item, &fields.id).cloned().unwrap_or(Value::Null),
                "url": field_value(item, &fields.url).cloned().unwrap_or(Value::Null),
                "title": field_value(item, &fields.title).cloned().unwrap_or(Value::Null),
            });
            let mut attrs = BTreeMap::new();
            for (key, path) in &fields.metadata {
                if let Some(val) = field_value(item, path) {
                    attrs.insert(key.clone(), val.clone());
                }
            }
            (text, score, citation, attrs)
        }
        _ => {
            return Err(RetrievalError::InvalidResponse(
                "unsupported retrieval backend".to_owned(),
            ));
        }
    };
    let Some(score) = score else {
        return Err(RetrievalError::InvalidResponse(
            "retrieval result omitted text or native score".to_owned(),
        ));
    };
    if text.is_empty() {
        return Err(RetrievalError::InvalidResponse(
            "retrieval result omitted text or native score".to_owned(),
        ));
    }
    Ok(RetrievalResult {
        text,
        score,
        score_kind,
        citation,
        attributes,
    })
}

fn field_value<'a>(item: &'a Map<String, Value>, path: &str) -> Option<&'a Value> {
    if path.is_empty() {
        return None;
    }
    let mut parts = path.split('/');
    let first = parts.next()?;
    let mut current = item.get(first)?;
    for segment in parts {
        current = current.as_object()?.get(segment)?;
    }
    Some(current)
}
