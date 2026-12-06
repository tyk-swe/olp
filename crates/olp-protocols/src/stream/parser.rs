use std::io::Read;

use olp_domain::oif::{
    Event as OifEvent, Kind, Limits, OifDocument, Value as OifValue, parse_json_str,
};

use crate::codec::openai::{decode_chat_usage, decode_responses_usage, parse_error_body};
use crate::jsonshape::sorted_object;
use crate::sse::{SseDecoder, SseError};
use crate::wire::{Completion, ProtocolError, UpstreamError, WireError, WireFormat};

use super::parser_providers::{stream_anthropic, stream_bedrock, stream_cohere, stream_gemini};
use super::translator::StreamTranslator;

pub type ObserveFn<'a> = Option<&'a mut dyn FnMut(OifEvent) -> Result<(), WireError>>;

pub struct StreamContext<'a> {
    pub source: WireFormat,
    pub target: WireFormat,
    pub route: &'a str,
    pub max_event: usize,
    pub include_usage: bool,
    pub show_reasoning: bool,
    pub native: bool,
}

pub fn run_stream<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    mut observe: ObserveFn<'_>,
) -> Result<Completion, WireError> {
    if ctx.source.surface() == "native" && !ctx.native {
        return Err(ProtocolError::new("a native generation dialect is never translated").into());
    }
    let mut translator = (!ctx.native).then(|| {
        StreamTranslator::new(
            ctx.source,
            ctx.target,
            ctx.route,
            ctx.max_event,
            ctx.include_usage,
            ctx.show_reasoning,
        )
    });
    let completion = match ctx.source {
        WireFormat::Chat | WireFormat::Completions | WireFormat::MistralFim => {
            stream_openai_chat(ctx, reader, translator.as_mut(), emit, &mut observe)?
        }
        WireFormat::Responses => {
            stream_openai_responses(ctx, reader, translator.as_mut(), emit, &mut observe)?
        }
        WireFormat::Anthropic => {
            stream_anthropic(ctx, reader, translator.as_mut(), emit, &mut observe)?
        }
        WireFormat::Gemini | WireFormat::GeminiStream => {
            stream_gemini(ctx, reader, translator.as_mut(), emit, &mut observe)?
        }
        WireFormat::Bedrock => {
            stream_bedrock(ctx, reader, translator.as_mut(), emit, &mut observe)?
        }
        WireFormat::CohereChat => stream_cohere(ctx, reader, emit, &mut observe)?,
        _ => return Err(ProtocolError::new("unknown stream family").into()),
    };
    if let Some(tr) = translator.as_mut() {
        return tr.finish(&completion, emit);
    }
    Ok(completion)
}

pub(super) fn map_sse_err(err: SseError) -> WireError {
    match err {
        SseError::EventTooLarge => WireError::EventTooLarge,
        other => ProtocolError::new(other.to_string()).into(),
    }
}

pub(super) fn emit_oif_event(
    format: WireFormat,
    doc: OifDocument,
    name: &str,
    seq: u64,
    observe: &mut ObserveFn<'_>,
) -> Result<(), WireError> {
    if let Some(cb) = observe.as_mut() {
        let ev = OifEvent::new(format.descriptor(true), doc, name, seq)?;
        cb(ev)?;
    }
    Ok(())
}

pub(super) fn rewrite_sse_frame(
    event_name: Option<&str>,
    doc: &OifDocument,
    field: &str,
    route: &str,
) -> Vec<u8> {
    let quoted = serde_json::to_string(route).unwrap_or_else(|_| format!(r#""{route}""#));
    let body = if field.is_empty() {
        doc.bytes().to_vec()
    } else {
        sorted_object(doc.raw(), &doc.root(), Some(field), &quoted, false, None)
    };
    let mut out = Vec::with_capacity(body.len() + 32);
    if let Some(ev) = event_name {
        out.extend_from_slice(b"event: ");
        out.extend_from_slice(ev.as_bytes());
        out.push(b'\n');
    }
    out.extend_from_slice(b"data: ");
    out.extend_from_slice(&body);
    out.extend_from_slice(b"\n\n");
    out
}

fn stream_openai_chat<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    mut translator: Option<&mut StreamTranslator>,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut decoder = SseDecoder::new(reader, ctx.max_event).map_err(map_sse_err)?;
    let mut c = Completion::default();
    let mut seq = 0u64;
    let mut done = false;
    while let Some(frame) = decoder.next_event().map_err(map_sse_err)? {
        if frame.data == "[DONE]" {
            done = true;
            c.terminal = true;
            if ctx.native {
                emit(b"data: [DONE]\n\n")?;
            }
            break;
        }
        let doc = parse_json_str(
            &frame.data,
            Limits {
                max_bytes: ctx.max_event,
                ..Limits::default()
            },
        )
        .map_err(|e| ProtocolError::new(e.to_string()))?;
        let root = doc.root();
        if root
            .lookup("error")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null))
            && let Some(err) = parse_error_body(doc.bytes())
        {
            return Err(err.into());
        }
        accumulate_chat_chunk(&mut c, &root)?;
        emit_oif_event(ctx.source, doc.clone(), "", seq, observe)?;
        seq += 1;
        if let Some(tr) = translator.as_deref_mut() {
            tr.push_doc(&root, "", emit)?;
        } else {
            let out = rewrite_sse_frame(frame.event.as_deref(), &doc, "model", ctx.route);
            emit(&out)?;
        }
    }
    if !done {
        return Err(ProtocolError::truncated("OpenAI stream ended before [DONE]").into());
    }
    if c.finish_reason.is_empty() {
        "stop".clone_into(&mut c.finish_reason);
    }
    Ok(c)
}

fn accumulate_chat_chunk(c: &mut Completion, root: &OifValue) -> Result<(), WireError> {
    if let Some(id) = root.lookup("id").and_then(|v| v.text())
        && c.upstream_id.is_empty()
    {
        c.upstream_id = id;
    }
    if let Some(m) = root.lookup("model").and_then(|v| v.text())
        && c.provider_model.is_empty()
    {
        c.provider_model = m;
    }
    if let Some(choices) = root.lookup("choices")
        && let Some(ch) = choices.elem(0)
    {
        if let Some(fin) = ch.lookup("finish_reason").and_then(|v| v.text())
            && !fin.is_empty()
        {
            c.finish_reason = fin;
        }
        if let Some(delta) = ch.lookup("delta").filter(|v| v.kind() == Kind::Object) {
            if let Some(t) = delta.lookup("content").and_then(|v| v.text()) {
                c.output_text.push_str(&t);
            }
            if let Some(r) = delta.lookup("reasoning_content").and_then(|v| v.text()) {
                c.reasoning_text.push_str(&r);
            }
            if let Some(rf) = delta.lookup("refusal").and_then(|v| v.text()) {
                c.refusal.push_str(&rf);
            }
        } else if let Some(t) = ch.lookup("text").and_then(|v| v.text()) {
            c.output_text.push_str(&t);
        }
    }
    if let Some(u) = root.lookup("usage")
        && let Some(parsed) = decode_chat_usage(&u)?
    {
        c.usage = Some(parsed);
        c.usage_complete = true;
    }
    Ok(())
}

fn stream_openai_responses<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    mut translator: Option<&mut StreamTranslator>,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut decoder = SseDecoder::new(reader, ctx.max_event).map_err(map_sse_err)?;
    let mut c = Completion::default();
    let mut seq = 0u64;
    while let Some(frame) = decoder.next_event().map_err(map_sse_err)? {
        let doc = parse_json_str(
            &frame.data,
            Limits {
                max_bytes: ctx.max_event,
                ..Limits::default()
            },
        )
        .map_err(|e| ProtocolError::new(e.to_string()))?;
        let root = doc.root();
        let kind = root
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        accumulate_responses_event(&mut c, &root, &kind)?;
        emit_oif_event(ctx.source, doc.clone(), &kind, seq, observe)?;
        seq += 1;
        if let Some(tr) = translator.as_deref_mut() {
            tr.push_doc(&root, &kind, emit)?;
        } else {
            let out = rewrite_sse_frame(frame.event.as_deref(), &doc, "", ctx.route);
            emit(&out)?;
        }
    }
    if !c.terminal {
        return Err(
            ProtocolError::truncated("Responses stream ended before terminal event").into(),
        );
    }
    Ok(c)
}

fn accumulate_responses_event(
    c: &mut Completion,
    root: &OifValue,
    kind: &str,
) -> Result<(), WireError> {
    if let Some(resp) = root.lookup("response").filter(|v| v.kind() == Kind::Object) {
        if let Some(id) = resp.lookup("id").and_then(|v| v.text())
            && c.upstream_id.is_empty()
        {
            c.upstream_id = id;
        }
        if let Some(m) = resp.lookup("model").and_then(|v| v.text())
            && c.provider_model.is_empty()
        {
            c.provider_model = m;
        }
        if let Some(u) = resp.lookup("usage")
            && let Some(parsed) = decode_responses_usage(&u)?
        {
            c.usage = Some(parsed);
        }
    }
    match kind {
        "response.output_text.delta" => {
            if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                c.output_text.push_str(&d);
            }
        }
        "response.reasoning_summary_text.delta" => {
            if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                c.reasoning_text.push_str(&d);
            }
        }
        "response.refusal.delta" => {
            if let Some(d) = root.lookup("delta").and_then(|v| v.text()) {
                c.refusal.push_str(&d);
            }
        }
        "response.completed" => {
            c.terminal = true;
            c.usage_complete = c.usage.is_some();
            "stop".clone_into(&mut c.finish_reason);
        }
        "response.incomplete" => {
            c.terminal = true;
            c.usage_complete = c.usage.is_some();
            let reason = root
                .lookup("response")
                .and_then(|r| r.lookup("incomplete_details"))
                .and_then(|d| d.lookup("reason"))
                .and_then(|v| v.text())
                .unwrap_or_default();
            let mapped = if reason == "content_filter" {
                "content_filter"
            } else {
                "length"
            };
            mapped.clone_into(&mut c.finish_reason);
        }
        "response.failed" => {
            c.terminal = true;
            let msg = root
                .lookup("response")
                .and_then(|r| r.lookup("error"))
                .and_then(|e| e.lookup("message"))
                .and_then(|v| v.text())
                .unwrap_or_else(|| "response failed".to_owned());
            c.failure = Some(UpstreamError {
                kind: "response.failed".to_owned(),
                code: String::new(),
                message: msg,
            });
        }
        _ => {}
    }
    Ok(())
}
