use std::collections::HashSet;

use serde_json::json;

use crate::operations::value::{member, raw_json, string_val};
use crate::wire::{
    Completion, ProtocolError, RequestError, Usage as WireUsage, WireError, WireFormat, WireRequest,
};

const BEDROCK_RERANK_SOURCES_PER_QUERY: usize = 100;

pub fn encode_bedrock_rerank(body: &[u8], model_arn: &str) -> Result<Vec<u8>, WireError> {
    let value: serde_json::Value = serde_json::from_slice(body).map_err(|_| {
        RequestError::new(
            "invalid_request",
            "Bedrock reranks a text query against text documents.",
            "documents",
        )
    })?;
    let query = value.get("query").and_then(serde_json::Value::as_str);
    let docs = value
        .get("documents")
        .and_then(serde_json::Value::as_array)
        .and_then(|arr| {
            arr.iter()
                .map(|v| v.as_str().map(str::to_owned))
                .collect::<Option<Vec<String>>>()
        });
    let (Some(query), Some(documents)) = (query, docs) else {
        return Err(RequestError::new(
            "invalid_request",
            "Bedrock reranks a text query against text documents.",
            "documents",
        )
        .into());
    };
    let sources: Vec<serde_json::Value> = documents
        .iter()
        .map(|doc| {
            json!({
                "type": "INLINE",
                "inlineDocumentSource": {
                    "type": "TEXT",
                    "textDocument": {"text": doc},
                },
            })
        })
        .collect();
    let mut cfg = serde_json::Map::new();
    cfg.insert(
        "modelConfiguration".to_owned(),
        json!({"modelArn": model_arn}),
    );
    if let Some(top_n) = value.get("top_n").filter(|v| !v.is_null()) {
        cfg.insert("numberOfResults".to_owned(), top_n.clone());
    }
    Ok(raw_json(&json!({
        "queries": [{"type": "TEXT", "textQuery": {"text": query}}],
        "sources": sources,
        "rerankingConfiguration": {
            "type": "BEDROCK_RERANKING_MODEL",
            "bedrockRerankingConfiguration": cfg,
        },
    })))
}

pub fn decode_bedrock_rerank(
    body: &[u8],
    route: &str,
    request: Option<&WireRequest>,
) -> Result<Completion, WireError> {
    let parsed: serde_json::Value =
        serde_json::from_slice(body).map_err(|_| ProtocolError::new("invalid rerank result"))?;
    let Some(obj) = parsed.as_object() else {
        return Err(ProtocolError::new("invalid rerank result").into());
    };
    if obj.get("nextToken").is_some_and(|v| !v.is_null()) {
        return Err(ProtocolError::new("Bedrock paginated a rerank result").into());
    }
    let Some(items) = obj.get("results").and_then(serde_json::Value::as_array) else {
        return Err(ProtocolError::new("missing rerank results").into());
    };
    if items.is_empty() {
        return Err(ProtocolError::new("missing rerank results").into());
    }
    let texts = bedrock_rerank_texts(request);
    let doc_count = texts.as_ref().map(Vec::len);
    let want_docs = request
        .and_then(|r| r.field("return_documents"))
        .and_then(|raw| serde_json::from_str::<bool>(raw).ok())
        .unwrap_or(false);
    let mut seen = HashSet::with_capacity(items.len());
    let mut results = Vec::with_capacity(items.len());
    for item in items {
        let Some(entry) = item.as_object() else {
            return Err(ProtocolError::new("invalid rerank result").into());
        };
        let Some(idx_u64) = entry.get("index").and_then(serde_json::Value::as_u64) else {
            return Err(ProtocolError::new("invalid rerank index").into());
        };
        let Ok(index) = usize::try_from(idx_u64) else {
            return Err(ProtocolError::new("invalid rerank index").into());
        };
        if !seen.insert(index) || doc_count.is_some_and(|n| index >= n) {
            return Err(ProtocolError::new("invalid rerank index").into());
        }
        let Some(score) = entry
            .get("relevanceScore")
            .and_then(serde_json::Value::as_f64)
            .filter(|s| s.is_finite() && (0.0..=1.0).contains(s))
        else {
            return Err(ProtocolError::new("invalid rerank relevance score").into());
        };
        let mut out_entry = serde_json::Map::new();
        out_entry.insert("index".to_owned(), json!(index));
        out_entry.insert("relevance_score".to_owned(), json!(score));
        if want_docs && let Some(doc) = texts.as_ref().and_then(|t| t.get(index)) {
            out_entry.insert("document".to_owned(), json!(doc));
        }
        results.push(serde_json::Value::Object(out_entry));
    }
    let queries = doc_count
        .unwrap_or(1)
        .max(1)
        .div_ceil(BEDROCK_RERANK_SOURCES_PER_QUERY);
    Ok(Completion {
        finish_reason: "stop".to_owned(),
        usage: Some(WireUsage {
            media_units: Some(queries.to_string()),
            ..WireUsage::default()
        }),
        body: raw_json(&json!({
            "object": "list",
            "model": route,
            "results": results,
        })),
        ..Completion::default()
    })
}

fn bedrock_rerank_texts(request: Option<&WireRequest>) -> Option<Vec<String>> {
    let req = request?;
    if req.family == WireFormat::BedrockRerank {
        let sources = req.oif().document().lookup("/sources")?;
        let docs = sources
            .elements()
            .into_iter()
            .map(|src| {
                let inline = member(&src, "inlineDocumentSource");
                let doc = member(&inline, "textDocument");
                string_val(&member(&doc, "text"))
            })
            .collect();
        return Some(docs);
    }
    let raw = req.field("documents")?;
    serde_json::from_str::<Vec<String>>(raw).ok()
}
