use std::io::Read;

use olp_domain::oif::{Kind, Limits, Value as OifValue, parse_json_str};

use crate::awsframe::{EventStreamError, read_message};
use crate::codec::anthropic::{anthropic_finish, decode_anthropic_usage};
use crate::codec::bedrock::{bedrock_finish, decode_bedrock_usage};
use crate::codec::gemini::{decode_gemini_usage, gemini_finish};
use crate::codec::openai::parse_error_body;
use crate::sse::SseDecoder;
use crate::wire::{
    Completion, ProtocolError, ToolCall, UpstreamError, Usage, WireError, WireFormat,
};

use super::parser::{ObserveFn, StreamContext, emit_oif_event, map_sse_err, rewrite_sse_frame};
use super::translator::StreamTranslator;

pub(super) fn stream_anthropic<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    mut translator: Option<&mut StreamTranslator>,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut decoder = SseDecoder::new(reader, ctx.max_event).map_err(map_sse_err)?;
    let mut c = Completion::default();
    let mut seq = 0u64;
    let mut saw_stop = false;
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
        if kind == "error" {
            return Err(parse_error_body(doc.bytes())
                .unwrap_or_else(|| UpstreamError {
                    kind: "error".to_owned(),
                    code: String::new(),
                    message: "Anthropic stream error".to_owned(),
                })
                .into());
        }
        accumulate_anthropic_event(&mut c, &root, &kind, &mut saw_stop)?;
        emit_oif_event(ctx.source, doc.clone(), &kind, seq, observe)?;
        seq += 1;
        if let Some(tr) = translator.as_deref_mut() {
            tr.push_doc(&root, &kind, emit)?;
        } else {
            let out = rewrite_sse_frame(frame.event.as_deref(), &doc, "", ctx.route);
            emit(&out)?;
        }
    }
    if !saw_stop {
        return Err(ProtocolError::truncated("Anthropic stream ended before message_stop").into());
    }
    if c.finish_reason.is_empty() {
        "stop".clone_into(&mut c.finish_reason);
    }
    Ok(c)
}

fn accumulate_anthropic_event(
    c: &mut Completion,
    root: &OifValue,
    kind: &str,
    saw_stop: &mut bool,
) -> Result<(), WireError> {
    match kind {
        "message_start" => {
            if let Some(msg) = root.lookup("message").filter(|v| v.kind() == Kind::Object) {
                c.upstream_id = msg.lookup("id").and_then(|v| v.text()).unwrap_or_default();
                c.provider_model = msg
                    .lookup("model")
                    .and_then(|v| v.text())
                    .unwrap_or_default();
                if let Some(u) = msg.lookup("usage") {
                    c.usage = decode_anthropic_usage(&u)?;
                }
            }
        }
        "content_block_delta" => {
            if let Some(delta) = root.lookup("delta") {
                match delta.lookup("type").and_then(|v| v.text()).as_deref() {
                    Some("text_delta") => {
                        if let Some(t) = delta.lookup("text").and_then(|v| v.text()) {
                            c.output_text.push_str(&t);
                        }
                    }
                    Some("thinking_delta") => {
                        if let Some(t) = delta.lookup("thinking").and_then(|v| v.text()) {
                            c.reasoning_text.push_str(&t);
                        }
                    }
                    _ => {}
                }
            }
        }
        "message_delta" => {
            if let Some(reason) = root
                .lookup("delta")
                .and_then(|d| d.lookup("stop_reason"))
                .and_then(|v| v.text())
                && !reason.is_empty()
            {
                anthropic_finish(&reason).clone_into(&mut c.finish_reason);
            }
            if let Some(out_tokens) = root
                .lookup("usage")
                .and_then(|u| u.lookup("output_tokens"))
                .and_then(|v| v.as_i64())
            {
                let usage = c.usage.get_or_insert_with(Usage::default);
                usage.output_tokens = out_tokens;
                usage.total_tokens = usage.input_tokens.saturating_add(out_tokens);
                c.usage_complete = true;
            }
        }
        "message_stop" => {
            *saw_stop = true;
            c.terminal = true;
        }
        _ => {}
    }
    Ok(())
}

pub(super) fn stream_gemini<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    mut translator: Option<&mut StreamTranslator>,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut decoder = SseDecoder::new(reader, ctx.max_event).map_err(map_sse_err)?;
    let mut c = Completion::default();
    let mut seq = 0u64;
    let mut saw_finish = false;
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
        if root
            .lookup("error")
            .is_some_and(|v| !matches!(v.kind(), Kind::Absent | Kind::Null))
            && let Some(err) = parse_error_body(doc.bytes())
        {
            return Err(err.into());
        }
        accumulate_gemini_chunk(&mut c, &root, &mut saw_finish)?;
        emit_oif_event(ctx.source, doc.clone(), "", seq, observe)?;
        seq += 1;
        if let Some(tr) = translator.as_deref_mut() {
            tr.push_doc(&root, "", emit)?;
        } else {
            let field = if root.lookup("modelVersion").is_some() {
                "modelVersion"
            } else {
                ""
            };
            let out = rewrite_sse_frame(frame.event.as_deref(), &doc, field, ctx.route);
            emit(&out)?;
        }
    }
    if !saw_finish {
        return Err(ProtocolError::truncated("Gemini stream ended before finishReason").into());
    }
    c.terminal = true;
    Ok(c)
}

fn accumulate_gemini_chunk(
    c: &mut Completion,
    root: &OifValue,
    saw_finish: &mut bool,
) -> Result<(), WireError> {
    if let Some(id) = root.lookup("responseId").and_then(|v| v.text())
        && c.upstream_id.is_empty()
    {
        c.upstream_id = id;
    }
    if let Some(m) = root.lookup("modelVersion").and_then(|v| v.text())
        && c.provider_model.is_empty()
    {
        c.provider_model = m;
    }
    if let Some(candidates) = root.lookup("candidates")
        && let Some(cand) = candidates.elem(0)
    {
        if let Some(parts) = cand.lookup("content").and_then(|ct| ct.lookup("parts")) {
            for (j, part) in parts.elements().iter().enumerate() {
                if let Some(t) = part.lookup("text").and_then(|v| v.text()) {
                    if part.lookup("thought").and_then(|v| v.as_bool()) == Some(true) {
                        c.reasoning_text.push_str(&t);
                    } else {
                        c.output_text.push_str(&t);
                    }
                }
                if let Some(fc) = part
                    .lookup("functionCall")
                    .filter(|v| v.kind() == Kind::Object)
                {
                    let name = fc.lookup("name").and_then(|v| v.text()).unwrap_or_default();
                    let id = fc
                        .lookup("id")
                        .and_then(|v| v.text())
                        .filter(|s| !s.is_empty())
                        .unwrap_or_else(|| format!("call_{j}"));
                    let args = fc
                        .lookup("args")
                        .map_or_else(|| "{}".to_owned(), |a| a.raw().to_owned());
                    c.tool_calls.push(ToolCall {
                        id,
                        name,
                        arguments: args,
                    });
                }
            }
        }
        if let Some(fin) = cand.lookup("finishReason").and_then(|v| v.text())
            && !fin.is_empty()
        {
            *saw_finish = true;
            gemini_finish(&fin).clone_into(&mut c.finish_reason);
            if c.finish_reason == "stop" && !c.tool_calls.is_empty() {
                "tool_calls".clone_into(&mut c.finish_reason);
            }
        }
    }
    if let Some(u) = root.lookup("usageMetadata")
        && let Some(parsed) = decode_gemini_usage(&u)?
    {
        c.usage = Some(parsed);
        c.usage_complete = true;
    }
    Ok(())
}

pub(super) fn stream_bedrock<R: Read>(
    ctx: &StreamContext<'_>,
    mut reader: R,
    mut translator: Option<&mut StreamTranslator>,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut c = Completion {
        provider_model: ctx.route.to_owned(),
        ..Completion::default()
    };
    let mut seq = 0u64;
    let mut started = false;
    let mut stopped = false;
    loop {
        let next = match read_message(&mut reader, ctx.max_event) {
            Ok(Some(item)) => item,
            Ok(None) => {
                if stopped {
                    c.terminal = true;
                    return Ok(c);
                }
                return Err(
                    ProtocolError::truncated("Converse stream ended before messageStop").into(),
                );
            }
            Err(EventStreamError::EventTooLarge) => return Err(WireError::EventTooLarge),
            Err(EventStreamError::Truncated) => {
                return Err(ProtocolError::truncated("truncated AWS event").into());
            }
            Err(_) => return Err(ProtocolError::new("invalid bounded AWS event stream").into()),
        };
        let (msg, raw_frame) = next;
        if msg.header_str(":message-type") != Some("event") {
            let code = msg
                .header_str(":exception-type")
                .unwrap_or("exception")
                .to_owned();
            return Err(UpstreamError {
                kind: "exception".to_owned(),
                code,
                message: "Bedrock stream failed".to_owned(),
            }
            .into());
        }
        let kind = msg.header_str(":event-type").unwrap_or("").to_owned();
        let payload_str = std::str::from_utf8(&msg.payload)
            .map_err(|_| ProtocolError::new("invalid UTF-8 in Bedrock payload"))?;
        let doc = parse_json_str(
            payload_str,
            Limits {
                max_bytes: ctx.max_event,
                ..Limits::default()
            },
        )
        .map_err(|e| ProtocolError::new(e.to_string()))?;
        let root = doc.root();
        accumulate_bedrock_event(&mut c, &kind, &root, &mut started, &mut stopped)?;
        emit_oif_event(WireFormat::Bedrock, doc.clone(), &kind, seq, observe)?;
        seq += 1;
        if let Some(tr) = translator.as_deref_mut() {
            tr.push_doc(&root, &kind, emit)?;
        } else {
            emit(&raw_frame)?;
        }
    }
}

fn accumulate_bedrock_event(
    c: &mut Completion,
    kind: &str,
    root: &OifValue,
    started: &mut bool,
    stopped: &mut bool,
) -> Result<(), WireError> {
    match kind {
        "messageStart" => {
            if *started
                || root.lookup("role").and_then(|v| v.text()).as_deref() != Some("assistant")
            {
                return Err(ProtocolError::new("invalid Converse start").into());
            }
            *started = true;
        }
        "contentBlockDelta" => {
            if let Some(delta) = root.lookup("delta").filter(|v| v.kind() == Kind::Object) {
                if let Some(t) = delta.lookup("text").and_then(|v| v.text()) {
                    c.output_text.push_str(&t);
                }
                if let Some(rt) = delta
                    .lookup("reasoningContent")
                    .and_then(|r| r.lookup("text"))
                    .and_then(|v| v.text())
                {
                    c.reasoning_text.push_str(&rt);
                }
            }
        }
        "messageStop" => {
            let reason = root
                .lookup("stopReason")
                .and_then(|v| v.text())
                .filter(|s| !s.is_empty())
                .ok_or_else(|| ProtocolError::new("invalid Converse stop"))?;
            *stopped = true;
            bedrock_finish(&reason).clone_into(&mut c.finish_reason);
        }
        "metadata" => {
            if !*stopped {
                return Err(ProtocolError::new("Converse metadata before stop").into());
            }
            if let Some(u) = root.lookup("usage") {
                c.usage = decode_bedrock_usage(&u)?;
                c.usage_complete = c.usage.is_some();
            }
        }
        other if other.ends_with("Exception") => {
            return Err(UpstreamError {
                kind: "exception".to_owned(),
                code: other.to_owned(),
                message: "Bedrock stream failed".to_owned(),
            }
            .into());
        }
        _ => {}
    }
    Ok(())
}

pub(super) fn stream_cohere<R: Read>(
    ctx: &StreamContext<'_>,
    reader: R,
    emit: &mut dyn FnMut(&[u8]) -> Result<(), WireError>,
    observe: &mut ObserveFn<'_>,
) -> Result<Completion, WireError> {
    let mut decoder = SseDecoder::new(reader, ctx.max_event).map_err(map_sse_err)?;
    let mut c = Completion::default();
    let mut seq = 0u64;
    let mut saw_end = false;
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
        match kind.as_str() {
            "message-start" => {
                c.upstream_id = root.lookup("id").and_then(|v| v.text()).unwrap_or_default();
            }
            "content-delta" => {
                if let Some(t) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("message"))
                    .and_then(|m| m.lookup("content"))
                    .and_then(|ct| ct.lookup("text"))
                    .and_then(|v| v.text())
                {
                    c.output_text.push_str(&t);
                }
            }
            "message-end" => {
                saw_end = true;
                c.terminal = true;
                if let Some(reason) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("finish_reason"))
                    .and_then(|v| v.text())
                {
                    let mapped = match reason.as_str() {
                        "TOOL_CALL" => "tool_calls",
                        "MAX_TOKENS" => "length",
                        _ => "stop",
                    };
                    mapped.clone_into(&mut c.finish_reason);
                }
                if let Some(u) = root
                    .lookup("delta")
                    .and_then(|d| d.lookup("usage"))
                    .and_then(|u| u.lookup("billed_units").or_else(|| u.lookup("tokens")))
                {
                    let inp = u
                        .lookup("input_tokens")
                        .and_then(|v| v.as_i64())
                        .unwrap_or(0);
                    let out = u
                        .lookup("output_tokens")
                        .and_then(|v| v.as_i64())
                        .unwrap_or(0);
                    c.usage = Some(Usage {
                        input_tokens: inp,
                        output_tokens: out,
                        total_tokens: inp.saturating_add(out),
                        ..Usage::default()
                    });
                    c.usage_complete = true;
                }
            }
            _ => {}
        }
        emit_oif_event(WireFormat::CohereChat, doc.clone(), &kind, seq, observe)?;
        seq += 1;
        let out = rewrite_sse_frame(frame.event.as_deref(), &doc, "", ctx.route);
        emit(&out)?;
    }
    if !saw_end {
        return Err(ProtocolError::truncated("Cohere stream ended before message-end").into());
    }
    Ok(c)
}
