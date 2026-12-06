use std::collections::BTreeMap;

use serde_json::{Map, Value};

use crate::media::MediaError;
use crate::media::request::{ImageGeneration, MediaRequest};
use crate::media::transform::{CallBody, CallEndpoint, ReplyKind, UpstreamCall};
use crate::util::url_path_escape;

pub(crate) fn encode_vertex_image(
    req: &MediaRequest,
    p: &ImageGeneration,
    model: &str,
) -> Result<UpstreamCall, MediaError> {
    if !model.starts_with("imagen-") {
        return Err(MediaError::invalid(
            "The configured model is not a qualified Vertex Imagen model.",
        ));
    }
    reject_native_image_fields(req, p, false)?;
    let aspect = match p.size.as_deref() {
        None => None,
        Some("1024x1024") => Some("1:1"),
        Some("1536x1024") => Some("3:2"),
        Some("1024x1536") => Some("2:3"),
        Some(_) => {
            return Err(MediaError::invalid(
                "The size is not supported by the Vertex Imagen target.",
            ));
        }
    };
    let count = p.count.unwrap_or(1);
    let mut params = serde_json::json!({ "sampleCount": count });
    if let Some(ratio) = aspect {
        params["aspectRatio"] = Value::String(ratio.to_owned());
    }
    let body = serde_json::to_vec(&serde_json::json!({
        "instances": [{ "prompt": p.prompt }],
        "parameters": params,
    }))
    .map_err(|_| MediaError::invalid("The native image request could not be encoded."))?;
    Ok(UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: format!("models/{}:predict", url_path_escape(model)),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::NativeJson(body),
        reply: ReplyKind::VertexImage { expected: count },
        ambiguous: true,
    })
}

pub(crate) fn encode_bedrock_image(
    req: &MediaRequest,
    p: &ImageGeneration,
    model: &str,
) -> Result<UpstreamCall, MediaError> {
    let is_stability = [
        "stability.sd3-5-large-",
        "stability.stable-image-core-",
        "stability.stable-image-ultra-",
    ]
    .iter()
    .any(|prefix| model.starts_with(prefix));
    if is_stability {
        return encode_bedrock_stability(req, p, model);
    }
    if !model.starts_with("amazon.titan-image-generator-") {
        return Err(MediaError::invalid(
            "The configured model is not a qualified Bedrock Titan or Stability image model.",
        ));
    }
    reject_native_image_fields(req, p, false)?;
    let (width, height) = match p.size.as_deref().unwrap_or("1024x1024") {
        "1024x1024" => (1024, 1024),
        "768x768" => (768, 768),
        "512x512" => (512, 512),
        _ => {
            return Err(MediaError::invalid(
                "The size is not supported by the Bedrock Titan target.",
            ));
        }
    };
    let count = p.count.unwrap_or(1);
    let body = serde_json::to_vec(&serde_json::json!({
        "taskType": "TEXT_IMAGE",
        "textToImageParams": { "text": p.prompt },
        "imageGenerationConfig": {
            "numberOfImages": count,
            "width": width,
            "height": height
        }
    }))
    .map_err(|_| MediaError::invalid("The native image request could not be encoded."))?;
    Ok(UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: format!("model/{}/invoke", url_path_escape(model)),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::NativeJson(body),
        reply: ReplyKind::BedrockImage { expected: count },
        ambiguous: true,
    })
}

fn encode_bedrock_stability(
    req: &MediaRequest,
    p: &ImageGeneration,
    model: &str,
) -> Result<UpstreamCall, MediaError> {
    reject_native_image_fields(req, p, true)?;
    if p.count.is_some_and(|c| c != 1) {
        return Err(MediaError::invalid(
            "Stability models on Bedrock generate one image per request.",
        ));
    }
    let aspect = match p.size.as_deref() {
        None => None,
        Some("1024x1024") => Some("1:1"),
        Some("1536x1024") => Some("3:2"),
        Some("1024x1536") => Some("2:3"),
        Some(_) => {
            return Err(MediaError::invalid(
                "The size is not supported by the Bedrock Stability target.",
            ));
        }
    };
    if let Some(ref fmt) = p.output_format
        && !matches!(fmt.as_str(), "png" | "jpeg" | "webp")
    {
        return Err(MediaError::invalid(
            "The output format is not supported by the Bedrock Stability target.",
        ));
    }
    let mut obj = serde_json::json!({ "prompt": p.prompt });
    if let Some(a) = aspect {
        obj["aspect_ratio"] = Value::String(a.to_owned());
    }
    if let Some(ref fmt) = p.output_format {
        obj["output_format"] = Value::String(fmt.clone());
    }
    let body = serde_json::to_vec(&obj)
        .map_err(|_| MediaError::invalid("The native image request could not be encoded."))?;
    Ok(UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: format!("model/{}/invoke", url_path_escape(model)),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::NativeJson(body),
        reply: ReplyKind::BedrockImage { expected: 1 },
        ambiguous: true,
    })
}

fn reject_native_image_fields(
    req: &MediaRequest,
    p: &ImageGeneration,
    allow_output_format: bool,
) -> Result<(), MediaError> {
    if p.format.as_deref().is_some_and(|f| f != "b64_json") {
        return Err(MediaError::invalid(
            "Native image targets only support b64_json responses.",
        ));
    }
    if p.quality.is_some()
        || p.style.is_some()
        || p.user.is_some()
        || p.background.is_some()
        || p.moderation.is_some()
        || p.output_compression.is_some()
        || (!allow_output_format && p.output_format.is_some())
        || p.partial_images.is_some()
    {
        return Err(MediaError::invalid(
            "The native image target does not support the requested image parameters.",
        ));
    }
    if p.stream {
        return Err(MediaError::invalid(
            "The native image target does not support streaming.",
        ));
    }
    if p.count.is_some_and(|c| !(1..=4).contains(&c)) {
        return Err(MediaError::invalid(
            "Native image targets support n from 1 to 4.",
        ));
    }
    if req.has_extra() {
        return Err(MediaError::invalid(
            "The native image target does not support extension fields.",
        ));
    }
    Ok(())
}

pub(crate) fn merge_extra_json(
    target: &mut Map<String, Value>,
    extra: &BTreeMap<String, Value>,
) -> Result<(), MediaError> {
    for (name, value) in extra {
        if target.contains_key(name) {
            return Err(MediaError::invalid(format!(
                "The extension field \"{name}\" collides with a request field."
            )));
        }
        target.insert(name.clone(), value.clone());
    }
    Ok(())
}
