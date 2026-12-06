use chrono::Utc;
use olp_platform::staging::Handle;
use serde::Deserialize;
use serde_json::{Map, Value};
use uuid::Uuid;

use crate::media::MediaError;
use crate::media::transform::{
    ImageArtifact, ImageResult, ImageUsage, diff_map, parse_json_object,
};

pub fn decode_image_response<F>(body: &[u8], mut stage: F) -> Result<ImageResult, MediaError>
where
    F: FnMut(&str, usize) -> Result<Handle, MediaError>,
{
    let obj = parse_json_object(body, "The provider image response is not valid JSON.")?;
    let created = obj.get("created").and_then(Value::as_i64).unwrap_or(0);
    let data = obj
        .get("data")
        .and_then(Value::as_array)
        .filter(|arr| !arr.is_empty())
        .ok_or_else(|| MediaError::protocol("The provider image response contains no images."))?;
    let mut images = Vec::with_capacity(data.len());
    let mut data_extra = Vec::with_capacity(data.len());
    for (idx, item) in data.iter().enumerate() {
        let item_obj = item.as_object().ok_or_else(|| {
            MediaError::protocol("The provider image response is not valid JSON.")
        })?;
        let url = item_obj.get("url").and_then(Value::as_str);
        let b64 = item_obj.get("b64_json").and_then(Value::as_str);
        let revised = item_obj
            .get("revised_prompt")
            .and_then(Value::as_str)
            .map(str::to_owned);
        let artifact = match (url, b64) {
            (Some(u), None) => ImageArtifact {
                url: Some(u.to_owned()),
                handle: None,
                revised_prompt: revised,
            },
            (None, Some(encoded)) => ImageArtifact {
                url: None,
                handle: Some(stage(encoded, idx)?),
                revised_prompt: revised,
            },
            _ => {
                return Err(MediaError::protocol(
                    "The provider image result must carry exactly one of url or b64_json.",
                ));
            }
        };
        images.push(artifact);
        data_extra.push(diff_map(item_obj, &["url", "b64_json", "revised_prompt"]));
    }
    let (usage, usage_extra) = decode_image_usage(obj.get("usage"))?;
    Ok(ImageResult {
        created_at: created,
        images,
        usage,
        extra: diff_map(&obj, &["created", "data", "usage"]),
        data_extra,
        usage_extra,
    })
}

pub fn decode_vertex_images<F>(
    body: &[u8],
    expected: i64,
    mut stage: F,
) -> Result<ImageResult, MediaError>
where
    F: FnMut(&str, usize) -> Result<Handle, MediaError>,
{
    #[derive(Deserialize)]
    struct Pred {
        #[serde(rename = "bytesBase64Encoded", default)]
        b64: String,
        #[serde(rename = "mimeType", default)]
        mime: String,
    }
    #[derive(Deserialize)]
    struct Resp {
        predictions: Option<Vec<Pred>>,
        error: Option<String>,
    }
    let resp: Resp = serde_json::from_slice(body)
        .map_err(|_| MediaError::protocol("The provider image response is not valid JSON."))?;
    if resp.error.as_deref().is_some_and(|e| !e.is_empty()) {
        return Err(MediaError::protocol(
            "The provider returned an image error.",
        ));
    }
    let preds = resp
        .predictions
        .ok_or_else(|| MediaError::protocol("The provider image response has no predictions."))?;
    if i64::try_from(preds.len()).ok() != Some(expected) {
        return Err(MediaError::protocol(
            "The provider image response did not match the requested count.",
        ));
    }
    let mut images = Vec::with_capacity(preds.len());
    for (idx, p) in preds.into_iter().enumerate() {
        if !p.mime.is_empty() && !p.mime.starts_with("image/") {
            return Err(MediaError::protocol(
                "The provider image response carries an invalid MIME type.",
            ));
        }
        if p.b64.is_empty() {
            return Err(MediaError::protocol(
                "The provider image response carries an empty payload.",
            ));
        }
        images.push(ImageArtifact {
            url: None,
            handle: Some(stage(&p.b64, idx)?),
            revised_prompt: None,
        });
    }
    Ok(ImageResult {
        created_at: Utc::now().timestamp(),
        images,
        usage: None,
        extra: Map::new(),
        data_extra: Vec::new(),
        usage_extra: Map::new(),
    })
}

pub fn decode_bedrock_images<F>(
    body: &[u8],
    expected: i64,
    mut stage: F,
) -> Result<ImageResult, MediaError>
where
    F: FnMut(&str, usize) -> Result<Handle, MediaError>,
{
    #[derive(Deserialize)]
    struct Resp {
        images: Option<Vec<String>>,
        error: Option<String>,
        #[serde(default)]
        finish_reasons: Vec<Option<String>>,
    }
    let resp: Resp = serde_json::from_slice(body)
        .map_err(|_| MediaError::protocol("The provider image response is not valid JSON."))?;
    if resp.error.as_deref().is_some_and(|e| !e.is_empty()) {
        return Err(MediaError::protocol(
            "The provider returned an image error.",
        ));
    }
    if let Some(reason) = resp.finish_reasons.into_iter().flatten().next() {
        if reason.starts_with("Filter reason:") {
            return Err(MediaError::fail(
                400,
                "content_filter",
                "The provider's content filter refused the image request.",
            ));
        }
        return Err(MediaError::protocol(
            "The provider reported an image inference error.",
        ));
    }
    let raw_images = resp
        .images
        .ok_or_else(|| MediaError::protocol("The provider image response has no images."))?;
    if i64::try_from(raw_images.len()).ok() != Some(expected) {
        return Err(MediaError::protocol(
            "The provider image response did not match the requested count.",
        ));
    }
    let mut images = Vec::with_capacity(raw_images.len());
    for (idx, b64) in raw_images.into_iter().enumerate() {
        if b64.is_empty() {
            return Err(MediaError::protocol(
                "The provider image response carries an empty payload.",
            ));
        }
        images.push(ImageArtifact {
            url: None,
            handle: Some(stage(&b64, idx)?),
            revised_prompt: None,
        });
    }
    Ok(ImageResult {
        created_at: Utc::now().timestamp(),
        images,
        usage: None,
        extra: Map::new(),
        data_extra: Vec::new(),
        usage_extra: Map::new(),
    })
}

pub fn encode_image_response(result: &ImageResult) -> Result<(Vec<u8>, Vec<String>), MediaError> {
    let mut markers = Vec::new();
    let mut data = Vec::with_capacity(result.images.len());
    for (idx, image) in result.images.iter().enumerate() {
        let mut item = Map::new();
        if let Some(ref url) = image.url {
            item.insert("url".to_owned(), Value::String(url.clone()));
        } else if image.handle.is_some() {
            let marker = format!("__olp_streamed_media_{}__", Uuid::now_v7().simple());
            item.insert("b64_json".to_owned(), Value::String(marker.clone()));
            markers.push(marker);
        } else {
            return Err(MediaError::protocol(
                "The provider image result carries no payload.",
            ));
        }
        if let Some(ref rp) = image.revised_prompt {
            item.insert("revised_prompt".to_owned(), Value::String(rp.clone()));
        }
        if let Some(extra) = result.data_extra.get(idx) {
            for (k, v) in extra {
                item.entry(k.clone()).or_insert_with(|| v.clone());
            }
        }
        data.push(Value::Object(item));
    }
    let mut root = Map::new();
    root.insert("created".to_owned(), Value::from(result.created_at));
    root.insert("data".to_owned(), Value::Array(data));
    if let Some(ref usage) = result.usage {
        let mut u = Map::new();
        u.insert("input_tokens".to_owned(), Value::from(usage.input_tokens));
        u.insert("output_tokens".to_owned(), Value::from(usage.output_tokens));
        u.insert("total_tokens".to_owned(), Value::from(usage.total_tokens));
        for (k, v) in &result.usage_extra {
            u.entry(k.clone()).or_insert_with(|| v.clone());
        }
        root.insert("usage".to_owned(), Value::Object(u));
    }
    for (k, v) in &result.extra {
        root.entry(k.clone()).or_insert_with(|| v.clone());
    }
    let encoded = serde_json::to_vec(&Value::Object(root))
        .map_err(|_| MediaError::protocol("The provider image metadata could not be encoded."))?;
    Ok((encoded, markers))
}

fn decode_image_usage(
    raw: Option<&Value>,
) -> Result<(Option<ImageUsage>, Map<String, Value>), MediaError> {
    let Some(val) = raw.filter(|v| !v.is_null()) else {
        return Ok((None, Map::new()));
    };
    let obj = val
        .as_object()
        .ok_or_else(|| MediaError::protocol("The provider image response is not valid JSON."))?;
    let input_tokens = obj.get("input_tokens").and_then(Value::as_i64).unwrap_or(0);
    let output_tokens = obj
        .get("output_tokens")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    let total_tokens = obj.get("total_tokens").and_then(Value::as_i64).unwrap_or(0);
    let image_input = obj
        .get("input_tokens_details")
        .and_then(|d| d.get("image_tokens"))
        .and_then(Value::as_i64);
    let image_output = obj
        .get("output_tokens_details")
        .and_then(|d| d.get("image_tokens"))
        .and_then(Value::as_i64)
        .or(Some(output_tokens));
    Ok((
        Some(ImageUsage {
            input_tokens,
            output_tokens,
            total_tokens,
            image_input_tokens: image_input,
            image_output_tokens: image_output,
            audio_input_tokens: None,
        }),
        diff_map(obj, &["input_tokens", "output_tokens", "total_tokens"]),
    ))
}
