use serde_json::{Map, Value};

use crate::media::MediaError;
use crate::media::transform::{
    ImageUsage, TranscriptionResult, TranscriptionSegment, diff_map, parse_json_object,
};

pub fn decode_transcription_json(body: &[u8]) -> Result<TranscriptionResult, MediaError> {
    let obj = parse_json_object(body, "The provider transcription is not valid JSON.")?;
    let text = obj
        .get("text")
        .and_then(Value::as_str)
        .ok_or_else(|| MediaError::protocol("The provider transcription is missing text."))?
        .to_owned();
    let language = obj
        .get("language")
        .and_then(Value::as_str)
        .map(str::to_owned);
    let duration_seconds = obj.get("duration").and_then(Value::as_f64);
    let segments = match obj.get("segments") {
        None | Some(Value::Null) => None,
        Some(Value::Array(arr)) => {
            let mut out = Vec::with_capacity(arr.len());
            for item in arr {
                let s = item.as_object().ok_or_else(|| {
                    MediaError::protocol("The provider transcription is not valid JSON.")
                })?;
                if let Some(id_val) = s.get("id")
                    && !id_val.is_null()
                    && !id_val.is_string()
                    && id_val.as_i64().is_none()
                {
                    return Err(MediaError::protocol(
                        "The provider transcription segment ID must be a string or integer.",
                    ));
                }
                out.push(TranscriptionSegment {
                    id: s.get("id").cloned(),
                    start: s.get("start").and_then(Value::as_f64).unwrap_or(0.0),
                    end: s.get("end").and_then(Value::as_f64).unwrap_or(0.0),
                    text: s
                        .get("text")
                        .and_then(Value::as_str)
                        .unwrap_or_default()
                        .to_owned(),
                    speaker: s.get("speaker").and_then(Value::as_str).map(str::to_owned),
                    extra: diff_map(s, &["id", "start", "end", "text", "speaker"]),
                });
            }
            Some(out)
        }
        Some(_) => {
            return Err(MediaError::protocol(
                "The provider transcription is not valid JSON.",
            ));
        }
    };
    let tokens = obj
        .get("usage")
        .and_then(Value::as_object)
        .filter(|u| {
            u.get("type")
                .and_then(Value::as_str)
                .is_none_or(|t| t.is_empty() || t == "tokens")
        })
        .map(|u| ImageUsage {
            input_tokens: u.get("input_tokens").and_then(Value::as_i64).unwrap_or(0),
            output_tokens: u.get("output_tokens").and_then(Value::as_i64).unwrap_or(0),
            total_tokens: u.get("total_tokens").and_then(Value::as_i64).unwrap_or(0),
            image_input_tokens: None,
            image_output_tokens: None,
            audio_input_tokens: u
                .get("input_token_details")
                .and_then(|d| d.get("audio_tokens"))
                .and_then(Value::as_i64),
        });
    Ok(TranscriptionResult {
        text_only: false,
        tokens,
        text,
        language,
        duration_seconds,
        segments,
        extra: diff_map(&obj, &["text", "language", "duration", "segments"]),
    })
}

pub fn encode_transcription_json(result: &TranscriptionResult) -> Result<Vec<u8>, MediaError> {
    if result.text_only {
        return serde_json::to_vec(&serde_json::json!({ "text": result.text }))
            .map_err(|_| MediaError::protocol("The provider transcription could not be encoded."));
    }
    let mut root = Map::new();
    root.insert("text".to_owned(), Value::String(result.text.clone()));
    if let Some(ref lang) = result.language {
        root.insert("language".to_owned(), Value::String(lang.clone()));
    }
    if let Some(dur) = result.duration_seconds {
        root.insert("duration".to_owned(), Value::from(dur));
    }
    if let Some(ref segments) = result.segments {
        let mut items = Vec::with_capacity(segments.len());
        for seg in segments {
            let mut s = Map::new();
            if let Some(ref id) = seg.id
                && !id.is_null()
            {
                s.insert("id".to_owned(), id.clone());
            }
            s.insert("start".to_owned(), Value::from(seg.start));
            s.insert("end".to_owned(), Value::from(seg.end));
            s.insert("text".to_owned(), Value::String(seg.text.clone()));
            if let Some(ref spk) = seg.speaker {
                s.insert("speaker".to_owned(), Value::String(spk.clone()));
            }
            for (k, v) in &seg.extra {
                s.entry(k.clone()).or_insert_with(|| v.clone());
            }
            items.push(Value::Object(s));
        }
        root.insert("segments".to_owned(), Value::Array(items));
    }
    for (k, v) in &result.extra {
        root.entry(k.clone()).or_insert_with(|| v.clone());
    }
    serde_json::to_vec(&Value::Object(root))
        .map_err(|_| MediaError::protocol("The provider transcription could not be encoded."))
}
