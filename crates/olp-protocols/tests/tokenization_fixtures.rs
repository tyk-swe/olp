use std::collections::BTreeMap;
use std::fs;
use std::path::PathBuf;

use olp_domain::oif::{Descriptor, Identity, Limits, OifResult, Outcome, Request, parse_json_str};
use olp_protocols::operations::registry::{Policy, catalog, lookup, policy_for, validate};
use olp_protocols::operations::rerank::{decode_bedrock_rerank, encode_bedrock_rerank};
use olp_protocols::operations::tokenization::{
    CL100K_BASE, Counter, EXACT_BYTES, Family, O200K_BASE, Prompt, Provenance, encoding_by_name,
    estimate_request, estimate_request_with_breakdown, family_of, preload,
};
use olp_protocols::operations::{
    PollState, RAW_VECTOR_CLIENT, REVISION, Transport, TransportShape,
};
use olp_protocols::wire::{WireFormat, WireRequest};
use serde::Deserialize;

#[derive(Debug, Deserialize)]
struct TokenFixture {
    name: String,
    encoding: String,
    text: String,
    tokens: Vec<u32>,
}

fn fixture_path(file: &str) -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../tests/fixtures/tokens")
        .join(file)
}

fn make_request(operation: &str, dialect: &str, json: &str) -> Request {
    let Ok(doc) = parse_json_str(json, Limits::default()) else {
        panic!("invalid fixture request json: {json}");
    };
    let desc = Descriptor {
        operation: Identity::new(operation, REVISION),
        dialect: Identity::new(dialect, REVISION),
        ..Descriptor::default()
    };
    let Ok(req) = Request::new(desc, doc) else {
        panic!("failed to construct request for {operation}/{dialect}");
    };
    req
}

fn make_result(operation: &str, dialect: &str, json: &str) -> OifResult {
    let Ok(doc) = parse_json_str(json, Limits::default()) else {
        panic!("invalid fixture result json: {json}");
    };
    let desc = Descriptor {
        operation: Identity::new(operation, REVISION),
        dialect: Identity::new(dialect, REVISION),
        ..Descriptor::default()
    };
    let Ok(res) = OifResult::new(desc, doc, Outcome::Complete) else {
        panic!("failed to construct result for {operation}/{dialect}");
    };
    res
}

fn make_wire_request(family: WireFormat, json: &str) -> WireRequest {
    let Ok(doc) = parse_json_str(json, Limits::default()) else {
        panic!("invalid wire json: {json}");
    };
    let Ok(req) = WireRequest::new(family, "test-route", false, doc) else {
        panic!("failed to build wire request");
    };
    req
}

#[test]
fn bpe_oracle_fixtures_exact_ids_and_counts() {
    preload().expect("preload embedded BPE ranks");
    for file in ["cl100k_base.json", "o200k_base.json"] {
        let raw = fs::read_to_string(fixture_path(file)).expect("read token fixture file");
        let fixtures: Vec<TokenFixture> =
            serde_json::from_str(&raw).expect("parse token fixture json");
        assert!(
            fixtures.len() >= 400,
            "{file} holds {} fixtures, expected >= 400",
            fixtures.len()
        );
        for fixture in &fixtures {
            let enc = encoding_by_name(&fixture.encoding).expect("registered encoding");
            let ids = enc.encode(&fixture.text);
            assert_eq!(
                ids, fixture.tokens,
                "token ID mismatch for {}/{}",
                fixture.encoding, fixture.name
            );
            let count = enc.count(&fixture.text);
            assert_eq!(
                count,
                fixture.tokens.len(),
                "token count mismatch for {}/{}",
                fixture.encoding,
                fixture.name
            );
        }
    }
    assert_eq!(O200K_BASE.name(), "o200k_base");
    assert_eq!(CL100K_BASE.name(), "cl100k_base");
}

#[test]
fn bpe_large_pieces_and_calibrated_metering() {
    preload().expect("preload");
    let repeated_word = "supercalifragilisticexpialidocious".repeat(12);
    let ids = O200K_BASE.encode(&repeated_word);
    assert_eq!(ids.len(), O200K_BASE.count(&repeated_word));
    assert!(ids.len() > 20);

    let big_text = "The quick brown fox jumps over the lazy dog. ".repeat(EXACT_BYTES / 20);
    let counter = Counter::for_model("gpt-4o", &BTreeMap::new());
    let (estimated, provenance) = counter.count(&big_text);
    assert_eq!(provenance, Provenance::Calibrated);
    let exact = i64::try_from(O200K_BASE.count(&big_text)).expect("i64");
    let diff = (estimated - exact).abs();
    assert!(
        diff <= exact / 20 + 10,
        "calibrated estimate {estimated} drifted too far from exact {exact}"
    );
}

#[test]
fn prompt_estimation_dialects_and_breakdown() {
    assert_eq!(family_of("gpt-4o-mini"), Family::OpenAiO200k);
    assert_eq!(family_of("openai/gpt-4.1"), Family::OpenAiO200k);
    assert_eq!(family_of("ft:gpt-4-0613:org:custom"), Family::OpenAiCl100k);
    assert_eq!(family_of("claude-3-7-sonnet"), Family::Anthropic);
    assert_eq!(family_of("models/gemini-2.5-pro"), Family::Gemini);
    assert_eq!(family_of("llama-3.3-70b"), Family::Other);

    let chat_req = make_wire_request(
        WireFormat::Chat,
        r#"{
            "model": "gpt-4o",
            "messages": [
                {"role": "system", "content": "You are helpful."},
                {"role": "user", "name": "alice", "content": "Hello world!"}
            ],
            "max_completion_tokens": 256
        }"#,
    );
    let est =
        estimate_request_with_breakdown(&chat_req, "gpt-4o", &BTreeMap::new(), &BTreeMap::new());
    assert_eq!(est.family, Family::OpenAiO200k);
    assert_eq!(est.provenance, Provenance::Tokenizer);
    assert_eq!(est.output, Some(256));
    assert_eq!(est.reply(), 256);
    assert!(est.input > 10);
    let bd = est.breakdown.expect("breakdown");
    assert!(bd.instructions > 0);
    assert!(bd.conversation > 0);
    assert_eq!(
        bd.instructions
            + bd.conversation
            + bd.tool_schemas
            + bd.tool_calls_results
            + bd.media
            + bd.unclassified,
        est.context_input
    );

    let prompt = Prompt::walk(Some(chat_req)).with_retained_input_tokens(50);
    let counter = Counter::for_model("gpt-4o", &BTreeMap::new());
    let with_retained = prompt.input(counter);
    assert_eq!(with_retained.tokens, est.input + 50);

    let batch_comp = make_wire_request(
        WireFormat::Completions,
        r#"{"model":"davinci-002","prompt":["hello world","second prompt"],"n":2,"max_tokens":64}"#,
    );
    let comp_est = estimate_request(
        &batch_comp,
        "davinci-002",
        &BTreeMap::new(),
        &BTreeMap::new(),
    );
    assert_eq!(comp_est.family, Family::OpenAiCl100k);
    assert_eq!(comp_est.candidates, 4);
    assert_eq!(comp_est.reply(), 256);
    assert_eq!(comp_est.input_exposure(), comp_est.input * 2);

    let anthropic_req = make_wire_request(
        WireFormat::Anthropic,
        r#"{
            "model": "claude-sonnet-4",
            "system": "Be brief.",
            "messages": [{"role": "user", "content": [{"type": "text", "text": "Hi"}, {"type": "image", "source": {"type": "base64"}}]}],
            "max_tokens": 128
        }"#,
    );
    let mut factors = BTreeMap::new();
    factors.insert(Family::Anthropic, 1.25);
    let est_anth = estimate_request(
        &anthropic_req,
        "claude-sonnet-4",
        &factors,
        &BTreeMap::new(),
    );
    assert_eq!(est_anth.family, Family::Anthropic);
    assert_eq!(est_anth.provenance, Provenance::Calibrated);
    assert!(est_anth.input >= 1000);
    assert_eq!(est_anth.output, Some(128));

    let gemini_req = make_wire_request(
        WireFormat::Gemini,
        r#"{
            "contents": [{"role": "user", "parts": [{"text": "Explain Rust."}]}],
            "generationConfig": {"maxOutputTokens": 512, "candidateCount": 2}
        }"#,
    );
    let est_gem = estimate_request(
        &gemini_req,
        "gemini-2.5-pro",
        &BTreeMap::new(),
        &BTreeMap::new(),
    );
    assert_eq!(est_gem.family, Family::Gemini);
    assert_eq!(est_gem.output, Some(512));
    assert_eq!(est_gem.candidates, 2);
}

#[test]
fn registry_validates_all_builtin_dialects_and_mappings() {
    validate().expect("builtin registry must validate");
    let reg = catalog();
    assert_eq!(reg.dialects().len(), 33);
    for op in [
        "embeddings",
        "rerank",
        "moderation",
        "classification",
        "scoring",
        "token_count",
        "decision",
        "ocr",
        "search",
    ] {
        assert!(reg.has_operation(op), "missing operation {op}");
    }
    assert!(reg.supports("embeddings", "openai", "unary"));
    assert!(!reg.supports("embeddings", "openai", "streaming"));
    assert!(reg.supports_target(
        &Identity::new("voyage-embeddings", REVISION),
        "openai",
        "unary"
    ));
    assert!(reg.supports_target(&Identity::new("tavily-search", REVISION), "openai", "unary"));
    assert_eq!(
        policy_for("decision"),
        Policy {
            transformed_unary: true,
            cache_eligible: false,
            bounded_work: false,
        }
    );
    assert_eq!(
        policy_for("search"),
        Policy {
            transformed_unary: true,
            cache_eligible: false,
            bounded_work: true,
        }
    );
    assert_eq!(
        policy_for("embeddings"),
        Policy {
            transformed_unary: false,
            cache_eligible: true,
            bounded_work: true,
        }
    );
    for dialect in reg.dialects() {
        let probe = (dialect.probe)("test-model");
        assert!(
            parse_json_str(
                std::str::from_utf8(&probe).expect("utf8 probe"),
                Limits::default()
            )
            .is_ok(),
            "probe for {} must be valid JSON",
            dialect.identity.id
        );
    }
}

#[test]
fn classification_moderation_predict_and_scoring_codecs() {
    let moderation = lookup("openai-moderation").expect("openai-moderation");
    let mod_request = make_request(
        "moderation",
        "openai-moderation",
        r#"{"model":"omni-moderation-latest","input":["hello","world"]}"#,
    );
    let _view = (moderation.request)(&mod_request).expect("moderation req");
    let mod_outcome = make_result(
        "moderation",
        "openai-moderation",
        r#"{"id":"modr-1","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"hate":0.01}},{"flagged":true,"categories":{"hate":true},"category_scores":{"hate":0.99}}]}"#,
    );
    let _rview = (moderation.result)(&mod_request, &mod_outcome).expect("moderation res");
    let texts = (moderation.input_text.as_ref().expect("input_text"))(&mod_request).expect("texts");
    assert_eq!(texts.len(), 2);

    let bad_mod_outcome = make_result(
        "moderation",
        "openai-moderation",
        r#"{"id":"modr-1","model":"omni-moderation-latest","results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"hate":0.01}}]}"#,
    );
    assert!((moderation.result)(&mod_request, &bad_mod_outcome).is_err());

    let mm_request = make_request(
        "moderation",
        "openai-moderation",
        r#"{"model":"omni-moderation-latest","input":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}"#,
    );
    let _ = (moderation.request)(&mm_request).expect("multimodal req");
    assert!((moderation.input_text.as_ref().expect("input_text"))(&mm_request).is_err());

    let predict = lookup("tei-classification").expect("tei-classification");
    let predict_request = make_request(
        "classification",
        "tei-classification",
        r#"{"inputs":[["a","b"],["c"]],"raw_scores":true}"#,
    );
    let predict_outcome = make_result(
        "classification",
        "tei-classification",
        r#"[[{"label":"pos","score":0.9}],[{"label":"neg","score":0.1}]]"#,
    );
    let _ = (predict.result)(&predict_request, &predict_outcome).expect("predict res");

    let scoring = lookup("tei-scoring").expect("tei-scoring");
    let scoring_request = make_request(
        "scoring",
        "tei-scoring",
        r#"{"inputs":{"source_sentence":"hi","sentences":["one","two"]}}"#,
    );
    let scoring_outcome = make_result("scoring", "tei-scoring", "[0.85, 0.12]");
    let _ = (scoring.result)(&scoring_request, &scoring_outcome).expect("scoring res");
}

#[test]
fn decision_openai_systemone_gemini_and_mapping() {
    let openai = lookup("openai-decisions").expect("openai-decisions");
    let sysone = lookup("systemone").expect("systemone");
    let gemini = lookup("gemini-decisions").expect("gemini-decisions");

    let openai_request = make_request(
        "decision",
        "openai-decisions",
        r#"{
            "model": "gpt-4o",
            "input": "The sky is blue.",
            "questions": [
                {"name": "is_sky", "type": "predicate", "instructions": "About the sky?"},
                {"name": "color", "type": "choice", "instructions": "Pick color", "choices": [{"value": "blue"}, {"value": "red"}]}
            ]
        }"#,
    );
    let oview = (openai.request)(&openai_request).expect("openai decision req");
    let mapping = catalog()
        .mapping(
            &Identity::new("openai-decisions", REVISION),
            &Identity::new("systemone", REVISION),
        )
        .expect("decision mapping");
    let (lowered_doc, _) = (mapping.lower)(&openai_request, &oview).expect("lower to systemone");
    let sys_request = Request::new(
        Descriptor {
            operation: Identity::new("decision", REVISION),
            dialect: Identity::new("systemone", REVISION),
            ..Descriptor::default()
        },
        lowered_doc,
    )
    .expect("sys_request");
    let _ = (sysone.request)(&sys_request).expect("systemone req valid");

    let sys_outcome = make_result(
        "decision",
        "systemone",
        r#"{
            "model": "sys-1",
            "answers": {
                "q0": {"type": "noul", "noul": 0.99},
                "q1": {"type": "choice", "choice": "blue", "confidence": 0.95, "probabilities": {"blue": 0.95, "red": 0.05}}
            },
            "usage": {"input_tokens": 12, "output_tokens": 3}
        }"#,
    );
    let sys_view = (sysone.result)(&sys_request, &sys_outcome).expect("systemone res valid");
    let projected = (mapping.project)(&openai_request, &sys_outcome, &sys_view, "route-decision")
        .expect("project to openai");
    let openai_outcome = OifResult::new(
        Descriptor {
            operation: Identity::new("decision", REVISION),
            dialect: Identity::new("openai-decisions", REVISION),
            ..Descriptor::default()
        },
        projected,
        Outcome::Complete,
    )
    .expect("openai_outcome");
    let openai_view =
        (openai.result)(&openai_request, &openai_outcome).expect("projected openai res");
    let usage = (openai.usage.as_ref().expect("usage"))(&openai_view).expect("usage present");
    assert_eq!(usage.total_tokens, Some(15));

    let gemini_request = make_request(
        "decision",
        "gemini-decisions",
        r#"{
            "model": "gemini-2.5-flash",
            "input": "Sample text",
            "questions": {"q1": {"type": "noul", "instructions": "Check text"}}
        }"#,
    );
    let _ = (gemini.request)(&gemini_request).expect("gemini decision req");
    let gemini_outcome = make_result(
        "decision",
        "gemini-decisions",
        r#"{
            "answers": {"q1": {"type": "noul", "noul": 1e-500, "confidence": 0.9}},
            "usage": {"total_input_tokens": 10, "total_output_tokens": 0, "total_tokens": 10}
        }"#,
    );
    let _ = (gemini.result)(&gemini_request, &gemini_outcome).expect("tiny exact probability");

    let bad_prob_outcome = make_result(
        "decision",
        "gemini-decisions",
        r#"{
            "answers": {"q1": {"type": "noul", "noul": 1.00000000000000000001, "confidence": 0.9}},
            "usage": {"total_input_tokens": 10, "total_output_tokens": 0, "total_tokens": 10}
        }"#,
    );
    assert!((gemini.result)(&gemini_request, &bad_prob_outcome).is_err());
}

#[test]
fn embeddings_openai_voyage_mapping_and_raw_vector_client() {
    let openai = lookup("openai-embeddings").expect("openai-embeddings");
    let voyage = lookup("voyage-embeddings").expect("voyage-embeddings");

    let emb_request = make_request(
        "embeddings",
        "openai-embeddings",
        r#"{"model":"text-embedding-3-small","input":["alpha","beta"],"dimensions":2,"encoding_format":"float"}"#,
    );
    let view = (openai.request)(&emb_request).expect("openai emb req");
    let mapping = catalog()
        .mapping(
            &Identity::new("openai-embeddings", REVISION),
            &Identity::new("voyage-embeddings", REVISION),
        )
        .expect("emb mapping");
    let (lowered_doc, _) = (mapping.lower)(&emb_request, &view).expect("lower to voyage");
    assert!(lowered_doc.lookup("/output_dimension").is_some());
    assert!(lowered_doc.lookup("/dimensions").is_none());

    let voyage_request = Request::new(
        Descriptor {
            operation: Identity::new("embeddings", REVISION),
            dialect: Identity::new("voyage-embeddings", REVISION),
            ..Descriptor::default()
        },
        lowered_doc,
    )
    .expect("voyage_request");
    let voyage_outcome = make_result(
        "embeddings",
        "voyage-embeddings",
        r#"{"model":"voyage-3","data":[{"index":0,"embedding":[0.1,0.2]},{"index":1,"embedding":[0.3,0.4]}],"usage":{"total_tokens":8}}"#,
    );
    let voyage_view = (voyage.result)(&voyage_request, &voyage_outcome).expect("voyage res");
    let proj = (mapping.project)(&emb_request, &voyage_outcome, &voyage_view, "route-emb")
        .expect("proj emb");
    assert_eq!(
        proj.lookup("/usage/prompt_tokens").and_then(|v| v.as_i64()),
        Some(8)
    );

    let bin_request = make_request(
        "embeddings",
        "voyage-embeddings",
        r#"{"model":"voyage-3","input":"hi","output_dtype":"binary","output_dimension":16}"#,
    );
    let bin_view = (voyage.request)(&bin_request).expect("binary voyage req");
    assert_eq!(
        (voyage.required_client.as_ref().expect("req client"))(&bin_view),
        RAW_VECTOR_CLIENT
    );
    assert!(
        (mapping.validate_effective.as_ref().expect("val eff"))(&emb_request, &bin_request)
            .is_err()
    );
}

#[test]
fn embeddings_cohere_gemini_bedrock_and_tei() {
    let cohere = lookup("cohere-embed-v2").expect("cohere-embed-v2");
    let gemini = lookup("gemini-embeddings").expect("gemini-embeddings");
    let bedrock = lookup("bedrock-embeddings").expect("bedrock-embeddings");
    let tei_sparse = lookup("tei-sparse-embeddings").expect("tei-sparse-embeddings");

    let cohere_request = make_request(
        "embeddings",
        "cohere-embed-v2",
        r#"{"model":"embed-v4.0","input_type":"search_document","texts":["hello"],"embedding_types":["float","int8"]}"#,
    );
    let cohere_outcome = make_result(
        "embeddings",
        "cohere-embed-v2",
        r#"{"embeddings":{"float":[[0.1,0.2]],"int8":[[1,-2]]},"texts":["hello"],"meta":{"billed_units":{"input_tokens":3}}}"#,
    );
    let cview = (cohere.result)(&cohere_request, &cohere_outcome).expect("cohere res");
    assert_eq!(
        (cohere.usage.as_ref().expect("usage"))(&cview).and_then(|u| u.input_tokens),
        Some(3)
    );

    let gemini_request = make_request(
        "embeddings",
        "gemini-embeddings",
        r#"{"model":"models/text-embedding-004","content":{"parts":[{"text":"hi"}]}}"#,
    );
    (gemini.validate_route.as_ref().expect("validate_route"))(
        &gemini_request,
        "text-embedding-004",
    )
    .expect("route matches");
    let gemini_outcome = make_result(
        "embeddings",
        "gemini-embeddings",
        r#"{"embedding":{"values":[0.1,0.2,0.3]},"usageMetadata":{"promptTokenCount":4}}"#,
    );
    let _ = (gemini.result)(&gemini_request, &gemini_outcome).expect("gemini emb res");

    let bedrock_request = make_request(
        "embeddings",
        "bedrock-embeddings",
        r#"{"inputText":"hello","embeddingTypes":["float","binary"],"dimensions":2}"#,
    );
    let bedrock_outcome = make_result(
        "embeddings",
        "bedrock-embeddings",
        r#"{"embeddingsByType":{"float":[0.5,0.25],"binary":[0,1]},"inputTextTokenCount":2}"#,
    );
    let _ = (bedrock.result)(&bedrock_request, &bedrock_outcome).expect("bedrock emb res");

    let sparse_request = make_request(
        "embeddings",
        "tei-sparse-embeddings",
        r#"{"inputs":"hello"}"#,
    );
    let sparse_outcome = make_result(
        "embeddings",
        "tei-sparse-embeddings",
        r#"[[{"index":12,"value":0.75}]]"#,
    );
    let _ = (tei_sparse.result)(&sparse_request, &sparse_outcome).expect("tei sparse res");
}

#[test]
fn ocr_mistral_vertex_azure_and_mappings() {
    let mistral = lookup("mistral-ocr").expect("mistral-ocr");
    let vertex = lookup("vertex-document-processing-ocr").expect("vertex ocr");
    let azure = lookup("azure-document-intelligence-ocr").expect("azure ocr");
    assert_eq!(azure.transport_kind(), Transport::Poll202);

    let mistral_request = make_request(
        "ocr",
        "mistral-ocr",
        r#"{"model":"mistral-ocr-latest","document":{"type":"image_url","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="},"pages":[0,1,2]}"#,
    );
    let mview = (mistral.request)(&mistral_request).expect("mistral req");

    let vmap = catalog()
        .mapping(
            &Identity::new("mistral-ocr", REVISION),
            &Identity::new("vertex-document-processing-ocr", REVISION),
        )
        .expect("vertex mapping");
    let (vdoc, _) = (vmap.lower)(&mistral_request, &mview).expect("lower vertex");
    let vertex_request = Request::new(
        Descriptor {
            operation: Identity::new("ocr", REVISION),
            dialect: Identity::new("vertex-document-processing-ocr", REVISION),
            ..Descriptor::default()
        },
        vdoc,
    )
    .expect("vertex_request");
    let vertex_outcome = make_result(
        "ocr",
        "vertex-document-processing-ocr",
        r#"{"document":{"text":"Hello world","pages":[{"pageNumber":1,"layout":{"textAnchor":{"textSegments":[{"startIndex":"0","endIndex":"11"}]}}}]}}"#,
    );
    let vertex_view = (vertex.result)(&vertex_request, &vertex_outcome).expect("vertex res");
    let projected =
        (vmap.project)(&mistral_request, &vertex_outcome, &vertex_view, "route-ocr").expect("proj");
    assert_eq!(
        projected
            .lookup("/pages/0/markdown")
            .and_then(|v| v.text())
            .as_deref(),
        Some("Hello world")
    );

    let amap = catalog()
        .mapping(
            &Identity::new("mistral-ocr", REVISION),
            &Identity::new("azure-document-intelligence-ocr", REVISION),
        )
        .expect("azure mapping");
    let (adoc, _) = (amap.lower)(&mistral_request, &mview).expect("lower azure");
    assert_eq!(
        adoc.lookup("/pages").and_then(|v| v.text()).as_deref(),
        Some("1-3")
    );
    let azure_request = Request::new(
        Descriptor {
            operation: Identity::new("ocr", REVISION),
            dialect: Identity::new("azure-document-intelligence-ocr", REVISION),
            ..Descriptor::default()
        },
        adoc,
    )
    .expect("azure_request");
    let aview = (azure.request)(&azure_request).expect("azure req");
    if let TransportShape::Poll202 { wire, poll, .. } = &azure.transport {
        let wreq = wire(&aview).expect("azure wire");
        assert_eq!(wreq.query.get("pages").map(String::as_str), Some("1-3"));
        let pending = parse_json_str(r#"{"status":"running"}"#, Limits::default()).expect("doc");
        assert_eq!(poll(&pending).expect("poll"), PollState::Pending);
    } else {
        panic!("expected Poll202 transport");
    }
    let azure_outcome = make_result(
        "ocr",
        "azure-document-intelligence-ocr",
        r#"{"status":"succeeded","analyzeResult":{"modelId":"prebuilt-read","stringIndexType":"utf16CodeUnit","content":"Page1Page2","pages":[{"pageNumber":1,"spans":[{"offset":0,"length":5}]},{"pageNumber":2,"spans":[{"offset":5,"length":5}]}]}}"#,
    );
    let azure_view = (azure.result)(&azure_request, &azure_outcome).expect("azure res");
    let aproj = (amap.project)(&mistral_request, &azure_outcome, &azure_view, "route-ocr")
        .expect("proj azure");
    assert_eq!(
        aproj
            .lookup("/pages/1/markdown")
            .and_then(|v| v.text())
            .as_deref(),
        Some("Page2")
    );
}

#[test]
fn rerank_dialects_mapping_and_bedrock_rerank() {
    let rerank = lookup("rerank").expect("rerank");
    let voyage = lookup("voyage-rerank").expect("voyage-rerank");
    let cohere = lookup("cohere-rerank-v2").expect("cohere-rerank-v2");

    let rerank_request = make_request(
        "rerank",
        "rerank",
        r#"{"model":"rerank-3","query":"weather","documents":["sunny","rain"],"top_n":2,"return_documents":true}"#,
    );
    let view = (rerank.request)(&rerank_request).expect("rerank req");
    let mapping = catalog()
        .mapping(
            &Identity::new("rerank", REVISION),
            &Identity::new("voyage-rerank", REVISION),
        )
        .expect("rerank mapping");
    let (vdoc, _) = (mapping.lower)(&rerank_request, &view).expect("lower voyage rerank");
    assert_eq!(vdoc.lookup("/top_k").and_then(|v| v.as_i64()), Some(2));
    let voyage_request = Request::new(
        Descriptor {
            operation: Identity::new("rerank", REVISION),
            dialect: Identity::new("voyage-rerank", REVISION),
            ..Descriptor::default()
        },
        vdoc,
    )
    .expect("voyage_request");
    let voyage_outcome = make_result(
        "rerank",
        "voyage-rerank",
        r#"{"model":"rerank-2","data":[{"index":1,"relevance_score":0.9,"document":"rain"},{"index":0,"relevance_score":0.1,"document":"sunny"}],"usage":{"total_tokens":14}}"#,
    );
    let voyage_view = (voyage.result)(&voyage_request, &voyage_outcome).expect("voyage rerank res");
    let proj = (mapping.project)(
        &rerank_request,
        &voyage_outcome,
        &voyage_view,
        "route-rerank",
    )
    .expect("proj");
    assert!(proj.lookup("/results").is_some());
    assert!(proj.lookup("/data").is_none());

    let cohere_request = make_request(
        "rerank",
        "cohere-rerank-v2",
        r#"{"model":"rerank-v3.5","query":"rust","documents":["fast","safe"],"top_n":1}"#,
    );
    let cohere_outcome = make_result(
        "rerank",
        "cohere-rerank-v2",
        r#"{"results":[{"index":0,"relevance_score":0.95}],"meta":{"billed_units":{"search_units":1}}}"#,
    );
    let cview = (cohere.result)(&cohere_request, &cohere_outcome).expect("cohere rerank res");
    assert_eq!(
        (cohere.usage.as_ref().expect("usage"))(&cview)
            .and_then(|u| u.media_units)
            .as_deref(),
        Some("1")
    );

    let encoded = encode_bedrock_rerank(
        br#"{"query":"weather","documents":["sunny","rain"],"top_n":2}"#,
        "arn:aws:bedrock:us-east-1::foundation-model/cohere.rerank-v3-5:0",
    )
    .expect("encode bedrock rerank");
    let wreq = make_wire_request(
        WireFormat::Rerank,
        r#"{"model":"r","query":"weather","documents":["sunny","rain"],"return_documents":true}"#,
    );
    let completion = decode_bedrock_rerank(
        br#"{"results":[{"index":1,"relevanceScore":0.8},{"index":0,"relevanceScore":0.2}]}"#,
        "team-rerank",
        Some(&wreq),
    )
    .expect("decode bedrock rerank");
    assert!(
        std::str::from_utf8(&encoded)
            .expect("utf8")
            .contains("BEDROCK_RERANKING_MODEL")
    );
    assert_eq!(
        completion.usage.and_then(|u| u.media_units).as_deref(),
        Some("1")
    );
    assert!(
        decode_bedrock_rerank(
            br#"{"results":[{"index":0,"relevanceScore":0.5}],"nextToken":"more"}"#,
            "team-rerank",
            Some(&wreq),
        )
        .is_err()
    );
}

#[test]
fn search_perplexity_and_brave_query_and_mapping() {
    let perplexity = lookup("perplexity-search").expect("perplexity");
    let brave = lookup("brave-search").expect("brave");
    let exa = lookup("exa-search").expect("exa");
    assert_eq!(brave.transport_kind(), Transport::GetQuery);

    let perp_request = make_request(
        "search",
        "perplexity-search",
        r#"{"query":"rust language","max_results":2,"search_after_date_filter":"01/01/2025","search_before_date_filter":"01/31/2025"}"#,
    );
    let pview = (perplexity.request)(&perp_request).expect("perplexity req");
    let mapping = catalog()
        .mapping(
            &Identity::new("perplexity-search", REVISION),
            &Identity::new("brave-search", REVISION),
        )
        .expect("brave mapping");
    let (bdoc, _) = (mapping.lower)(&perp_request, &pview).expect("lower brave");
    assert_eq!(
        bdoc.lookup("/freshness").and_then(|v| v.text()).as_deref(),
        Some("2025-01-01to2025-01-31")
    );
    let brave_request = Request::new(
        Descriptor {
            operation: Identity::new("search", REVISION),
            dialect: Identity::new("brave-search", REVISION),
            ..Descriptor::default()
        },
        bdoc,
    )
    .expect("brave_request");
    if let TransportShape::GetQuery { query } = &brave.transport {
        let q = query(&brave_request).expect("brave query");
        assert_eq!(q.get("q").map(String::as_str), Some("rust language"));
        assert_eq!(q.get("count").map(String::as_str), Some("2"));
        assert_eq!(q.get("text_decorations").map(String::as_str), Some("false"));
    } else {
        panic!("expected GetQuery transport");
    }
    let brave_outcome = make_result(
        "search",
        "brave-search",
        r#"{"type":"search","web":{"results":[{"title":"Rust","url":"https://www.rust-lang.org","description":"Systems language","page_age":"2025-01-15T12:00:00"}]}}"#,
    );
    let brave_view = (brave.result)(&brave_request, &brave_outcome).expect("brave res");
    let proj = (mapping.project)(&perp_request, &brave_outcome, &brave_view, "route-search")
        .expect("proj");
    assert_eq!(
        proj.lookup("/results/0/date")
            .and_then(|v| v.text())
            .as_deref(),
        Some("2025-01-15")
    );

    let domain_request = make_request(
        "search",
        "perplexity-search",
        r#"{"query":"rust","max_results":2,"search_domain_filter":["rust-lang.org"]}"#,
    );
    let dview = (perplexity.request)(&domain_request).expect("domain req");
    let exa_map = catalog()
        .mapping(
            &Identity::new("perplexity-search", REVISION),
            &Identity::new("exa-search", REVISION),
        )
        .expect("exa mapping");
    let (edoc, _) = (exa_map.lower)(&domain_request, &dview).expect("lower exa");
    let exa_request = Request::new(
        Descriptor {
            operation: Identity::new("search", REVISION),
            dialect: Identity::new("exa-search", REVISION),
            ..Descriptor::default()
        },
        edoc,
    )
    .expect("exa_request");
    let _ = (exa.request)(&exa_request).expect("exa valid");
}

#[test]
fn tokenization_count_and_tei_tokenize_codecs() {
    let openai = lookup("openai-input-tokens").expect("openai-input-tokens");
    let anthropic = lookup("anthropic-count-tokens").expect("anthropic-count-tokens");
    let gemini = lookup("gemini-count-tokens").expect("gemini-count-tokens");
    let bedrock = lookup("bedrock-count-tokens").expect("bedrock-count-tokens");
    let tei = lookup("tei-tokenize").expect("tei-tokenize");

    let openai_request = make_request(
        "token_count",
        "openai-input-tokens",
        r#"{"model":"gpt-4o","input":"Hello world"}"#,
    );
    let openai_outcome = make_result(
        "token_count",
        "openai-input-tokens",
        r#"{"object":"response.input_tokens","input_tokens":3}"#,
    );
    let _ = (openai.result)(&openai_request, &openai_outcome).expect("openai count res");

    let ref_request = make_request(
        "token_count",
        "openai-input-tokens",
        r#"{"model":"gpt-4o","previous_response_id":"resp_123"}"#,
    );
    assert!((openai.request)(&ref_request).is_err());

    let anth_request = make_request(
        "token_count",
        "anthropic-count-tokens",
        r#"{"model":"claude-3-7-sonnet","messages":[{"role":"user","content":"Hello"}]}"#,
    );
    let anth_outcome = make_result(
        "token_count",
        "anthropic-count-tokens",
        r#"{"input_tokens":5}"#,
    );
    let _ = (anthropic.result)(&anth_request, &anth_outcome).expect("anthropic count res");

    let gem_request = make_request(
        "token_count",
        "gemini-count-tokens",
        r#"{"generateContentRequest":{"model":"models/gemini-2.5-pro","contents":[{"role":"user","parts":[{"text":"hi"}]}]}}"#,
    );
    (gemini.validate_route.as_ref().expect("validate_route"))(&gem_request, "gemini-2.5-pro")
        .expect("gemini route matches");
    let gem_outcome = make_result(
        "token_count",
        "gemini-count-tokens",
        r#"{"totalTokens":4e0,"promptTokensDetails":[{"modality":"TEXT","tokenCount":4}]}"#,
    );
    let _ = (gemini.result)(&gem_request, &gem_outcome).expect("gemini count res");

    let bed_request = make_request(
        "token_count",
        "bedrock-count-tokens",
        r#"{"input":{"converse":{"messages":[{"role":"user","content":[{"text":"hi"}]}]}}}"#,
    );
    let bed_outcome = make_result(
        "token_count",
        "bedrock-count-tokens",
        r#"{"inputTokens":7}"#,
    );
    let _ = (bedrock.result)(&bed_request, &bed_outcome).expect("bedrock count res");

    let tei_request = make_request(
        "token_count",
        "tei-tokenize",
        r#"{"inputs":["hello"],"add_special_tokens":true}"#,
    );
    let tei_outcome = make_result(
        "token_count",
        "tei-tokenize",
        r#"[[{"id":101,"text":"hello","special":false,"start":0,"stop":5}]]"#,
    );
    let _ = (tei.result)(&tei_request, &tei_outcome).expect("tei tokenize res");
}
