use std::collections::BTreeMap;

use chrono::Utc;
use olp_domain::ids::{RETRIEVAL_AZURE, RETRIEVAL_BEDROCK, RETRIEVAL_VERTEX};
use olp_resources::retrieval::{
    RetrievalBinding, RetrievalBindingInput, RetrievalFields, decode_results, encode_query,
    normalize_input, provider_kind, valid_field_path,
};
use serde_json::{Value, json};
use uuid::Uuid;

#[test]
fn retrieval_binding_normalization_and_tenant_authorization() {
    let project_id = Uuid::now_v7().to_string();
    let target_id = Uuid::now_v7().to_string();
    let key_b = Uuid::now_v7().to_string();
    let key_a = Uuid::now_v7().to_string();

    let mut metadata = BTreeMap::new();
    metadata.insert("tenant".to_owned(), "meta/tenant_id".to_owned());

    let input = RetrievalBindingInput {
        project_id: project_id.clone(),
        name: "  docs-index  ".to_owned(),
        route: "  retrieval-route  ".to_owned(),
        target_id,
        backend: RETRIEVAL_AZURE.to_owned(),
        backend_resource: "docs-index".to_owned(),
        fields: RetrievalFields {
            text: "content/body".to_owned(),
            id: "doc_id".to_owned(),
            title: "title".to_owned(),
            url: "url".to_owned(),
            search: vec!["title".to_owned(), "content/body".to_owned()],
            metadata,
        },
        key_grants: vec![key_b.clone(), key_a.clone(), key_b.clone()],
        enabled: true,
    };

    let normalized = match normalize_input(&input) {
        Ok(n) => n,
        Err(err) => panic!("normalize_input failed: {err}"),
    };
    assert_eq!(normalized.name, "docs-index");
    assert_eq!(normalized.route, "retrieval-route");
    assert_eq!(normalized.key_grants.len(), 2);
    assert!(normalized.key_grants[0] < normalized.key_grants[1]);

    let binding = RetrievalBinding {
        input: normalized,
        provider_id: Uuid::now_v7().to_string(),
        id: Uuid::now_v7().to_string(),
        revision_id: Uuid::now_v7().to_string(),
        revision: 1,
        etag: Uuid::now_v7().to_string(),
        retired_at: None,
    };
    assert!(binding.allows_caller(&key_a, Some(&project_id)));
    assert!(!binding.allows_caller(&key_a, Some("wrong-project")));
    assert!(!binding.allows_caller("ungranted-key", Some(&project_id)));

    let mut disabled = binding.clone();
    disabled.input.enabled = false;
    assert!(!disabled.allows_caller(&key_a, Some(&project_id)));

    let mut retired = binding;
    retired.retired_at = Some(Utc::now());
    assert!(!retired.allows_caller(&key_a, Some(&project_id)));

    let mut missing_azure_fields = input.clone();
    missing_azure_fields.fields.text.clear();
    assert!(normalize_input(&missing_azure_fields).is_err());

    let mut non_azure_with_text = input;
    non_azure_with_text.backend = RETRIEVAL_BEDROCK.to_owned();
    non_azure_with_text.backend_resource = "KB12345678".to_owned();
    assert!(normalize_input(&non_azure_with_text).is_err());

    assert_eq!(provider_kind(RETRIEVAL_BEDROCK), "bedrock");
    assert_eq!(provider_kind(RETRIEVAL_VERTEX), "vertex_ai");
    assert_eq!(provider_kind(RETRIEVAL_AZURE), RETRIEVAL_AZURE);
    assert!(valid_field_path("a/b_1/c"));
    assert!(!valid_field_path("1invalid"));
    assert!(!valid_field_path("a//b"));
}

#[test]
fn bedrock_vertex_and_azure_query_encoding() {
    let mut bedrock_meta = BTreeMap::new();
    bedrock_meta.insert("dept".to_owned(), "department".to_owned());
    bedrock_meta.insert("score".to_owned(), "priority".to_owned());
    let bedrock_fields = RetrievalFields {
        metadata: bedrock_meta,
        ..RetrievalFields::default()
    };
    let bedrock_query = json!({
        "query": "quarterly revenue",
        "max_num_results": 5,
        "filters": {
            "type": "and",
            "filters": [
                { "type": "eq", "key": "dept", "value": "finance" },
                { "type": "gte", "key": "score", "value": 3 }
            ]
        }
    });
    let encoded = match encode_query(
        RETRIEVAL_BEDROCK,
        "KB12345678",
        &bedrock_fields,
        bedrock_query.to_string().as_bytes(),
    ) {
        Ok(b) => b,
        Err(err) => panic!("bedrock encode failed: {err}"),
    };
    let val: Value = serde_json::from_slice(&encoded).unwrap_or(Value::Null);
    assert_eq!(val["retrievalQuery"]["text"], "quarterly revenue");
    assert_eq!(
        val["retrievalConfiguration"]["vectorSearchConfiguration"]["filter"]["andAll"][0]["equals"]
            ["key"],
        "department"
    );

    let unmapped = json!({
        "query": "test",
        "filters": { "type": "eq", "key": "unknown", "value": "x" }
    });
    assert!(
        encode_query(
            RETRIEVAL_BEDROCK,
            "KB12345678",
            &bedrock_fields,
            unmapped.to_string().as_bytes(),
        )
        .is_err()
    );

    let vertex_corpus = "projects/p1/locations/us-central1/ragCorpora/12345";
    let vertex_ok = json!({
        "query": "rag test",
        "max_num_results": 4,
        "vector_distance_threshold": 0.4
    });
    let v_encoded = match encode_query(
        RETRIEVAL_VERTEX,
        vertex_corpus,
        &RetrievalFields::default(),
        vertex_ok.to_string().as_bytes(),
    ) {
        Ok(b) => b,
        Err(err) => panic!("vertex encode failed: {err}"),
    };
    let v_val: Value = serde_json::from_slice(&v_encoded).unwrap_or(Value::Null);
    assert_eq!(v_val["query"]["ragRetrievalConfig"]["topK"], 4);
    assert_eq!(
        v_val["query"]["ragRetrievalConfig"]["filter"]["vectorDistanceThreshold"],
        0.4
    );

    let vertex_both = json!({
        "query": "rag test",
        "vector_distance_threshold": 0.4,
        "vector_similarity_threshold": 0.7
    });
    assert!(
        encode_query(
            RETRIEVAL_VERTEX,
            vertex_corpus,
            &RetrievalFields::default(),
            vertex_both.to_string().as_bytes(),
        )
        .is_err()
    );
}

#[test]
fn azure_query_encoding_with_odata_escaping() {
    let mut azure_meta = BTreeMap::new();
    azure_meta.insert("author".to_owned(), "meta/author".to_owned());
    let azure_fields = RetrievalFields {
        text: "body/text".to_owned(),
        id: "id".to_owned(),
        title: "title".to_owned(),
        url: "url".to_owned(),
        search: vec!["title".to_owned()],
        metadata: azure_meta,
    };
    let azure_query = json!({
        "query": "search terms",
        "filters": {
            "type": "in",
            "key": "author",
            "value": ["O'Brien", "Smith"]
        }
    });
    let az_encoded = match encode_query(
        RETRIEVAL_AZURE,
        "docs-index",
        &azure_fields,
        azure_query.to_string().as_bytes(),
    ) {
        Ok(b) => b,
        Err(err) => panic!("azure encode failed: {err}"),
    };
    let az_val: Value = serde_json::from_slice(&az_encoded).unwrap_or(Value::Null);
    assert_eq!(
        az_val["filter"],
        "(meta/author eq 'O''Brien' or meta/author eq 'Smith')"
    );
    assert_eq!(az_val["select"], "body/text,id,meta/author,title,url");
}

#[test]
fn bedrock_vertex_and_azure_result_decoding() {
    let bedrock_resp = json!({
        "retrievalResults": [{
            "content": { "text": "Bedrock passage" },
            "score": 0.91,
            "location": { "type": "S3" },
            "metadata": { "department": "finance" }
        }]
    });
    let b_res = match decode_results(
        RETRIEVAL_BEDROCK,
        &RetrievalFields::default(),
        bedrock_resp.to_string().as_bytes(),
    ) {
        Ok(r) => r,
        Err(err) => panic!("bedrock decode failed: {err}"),
    };
    assert_eq!(b_res.len(), 1);
    assert_eq!(b_res[0].text, "Bedrock passage");
    assert_eq!(b_res[0].score_kind, "score");

    let vertex_resp = json!({
        "contexts": {
            "contexts": [{
                "text": "Vertex passage",
                "distance": 0.12,
                "sourceUri": "gs://bucket/a.pdf"
            }]
        }
    });
    let v_res = match decode_results(
        RETRIEVAL_VERTEX,
        &RetrievalFields::default(),
        vertex_resp.to_string().as_bytes(),
    ) {
        Ok(r) => r,
        Err(err) => panic!("vertex decode failed: {err}"),
    };
    assert_eq!(v_res.len(), 1);
    assert_eq!(v_res[0].score_kind, "distance");

    let empty_vertex = json!({});
    let empty_res = match decode_results(
        RETRIEVAL_VERTEX,
        &RetrievalFields::default(),
        empty_vertex.to_string().as_bytes(),
    ) {
        Ok(r) => r,
        Err(err) => panic!("empty vertex decode failed: {err}"),
    };
    assert_eq!(empty_res.len(), 0);

    let mut azure_meta = BTreeMap::new();
    azure_meta.insert("author".to_owned(), "meta/author".to_owned());
    let azure_fields = RetrievalFields {
        text: "body/text".to_owned(),
        id: "id".to_owned(),
        title: "title".to_owned(),
        url: "url".to_owned(),
        search: Vec::new(),
        metadata: azure_meta,
    };
    let azure_resp = json!({
        "value": [{
            "@search.score": 4.2,
            "id": "doc-1",
            "title": "Handbook",
            "url": "https://example.com/1",
            "body": { "text": "Azure passage" },
            "meta": { "author": "Ada" }
        }]
    });
    let az_res = match decode_results(
        RETRIEVAL_AZURE,
        &azure_fields,
        azure_resp.to_string().as_bytes(),
    ) {
        Ok(r) => r,
        Err(err) => panic!("azure decode failed: {err}"),
    };
    assert_eq!(az_res.len(), 1);
    assert_eq!(az_res[0].text, "Azure passage");
    assert_eq!(az_res[0].attributes.get("author"), Some(&json!("Ada")));

    let missing_score = json!({ "value": [{ "body": { "text": "no score" } }] });
    assert!(
        decode_results(
            RETRIEVAL_AZURE,
            &azure_fields,
            missing_score.to_string().as_bytes()
        )
        .is_err()
    );
}
