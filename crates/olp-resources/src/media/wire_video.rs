use olp_domain::oif::{Change, Kind, OifDocument, Origin, apply};
use olp_protocols::wire::VideoJobState;
use serde_json::{Map, Value};

use crate::media::MediaError;
use crate::media::transform::{
    VideoDeleteResult, VideoJobResult, VideoListResult, diff_map, parse_json_object,
};

pub fn decode_video_object(body: &[u8]) -> Result<VideoJobResult, MediaError> {
    let obj = parse_json_object(body, "The provider video response is not valid JSON.")?;
    if obj.get("object").and_then(Value::as_str) != Some("video") {
        return Err(MediaError::protocol(
            "The provider returned an unexpected video object type.",
        ));
    }
    let error = obj.get("error").and_then(Value::as_object);
    #[allow(
        clippy::cast_possible_truncation,
        reason = "progress percent is 0..=100"
    )]
    let progress = obj
        .get("progress")
        .and_then(Value::as_f64)
        .map(|v| v as f32);
    Ok(VideoJobResult {
        id: obj
            .get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned(),
        route: String::new(),
        status: obj
            .get("status")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned(),
        progress,
        created_at: obj.get("created_at").and_then(Value::as_i64),
        completed_at: obj.get("completed_at").and_then(Value::as_i64),
        expires_at: obj.get("expires_at").and_then(Value::as_i64),
        prompt: obj.get("prompt").and_then(Value::as_str).map(str::to_owned),
        seconds: obj
            .get("seconds")
            .and_then(Value::as_str)
            .map(str::to_owned),
        size: obj.get("size").and_then(Value::as_str).map(str::to_owned),
        error_code: error
            .and_then(|e| e.get("code"))
            .and_then(Value::as_str)
            .map(str::to_owned),
        error_message: error
            .and_then(|e| e.get("message"))
            .and_then(Value::as_str)
            .map(str::to_owned),
        extra: diff_map(
            &obj,
            &[
                "id",
                "object",
                "model",
                "status",
                "progress",
                "created_at",
                "completed_at",
                "expires_at",
                "prompt",
                "seconds",
                "size",
                "remixed_from_video_id",
                "error",
            ],
        ),
    })
}

pub fn encode_video_object(
    result: &VideoJobResult,
    local_id: &str,
    route: &str,
) -> Result<Vec<u8>, MediaError> {
    let mut root = Map::new();
    root.insert("id".to_owned(), Value::String(local_id.to_owned()));
    root.insert("object".to_owned(), Value::String("video".to_owned()));
    root.insert("model".to_owned(), Value::String(route.to_owned()));
    root.insert("status".to_owned(), Value::String(result.status.clone()));
    if let Some(p) = result.progress {
        root.insert("progress".to_owned(), Value::from(f64::from(p)));
    }
    if let Some(v) = result.created_at {
        root.insert("created_at".to_owned(), Value::from(v));
    }
    if let Some(v) = result.completed_at {
        root.insert("completed_at".to_owned(), Value::from(v));
    }
    if let Some(v) = result.expires_at {
        root.insert("expires_at".to_owned(), Value::from(v));
    }
    if let Some(ref v) = result.prompt {
        root.insert("prompt".to_owned(), Value::String(v.clone()));
    }
    if let Some(ref v) = result.seconds {
        root.insert("seconds".to_owned(), Value::String(v.clone()));
    }
    if let Some(ref v) = result.size {
        root.insert("size".to_owned(), Value::String(v.clone()));
    }
    if let Some(ref msg) = result.error_message {
        let code = result.error_code.as_deref().unwrap_or("video_error");
        root.insert(
            "error".to_owned(),
            serde_json::json!({ "code": code, "message": msg }),
        );
    }
    for (k, v) in &result.extra {
        root.entry(k.clone()).or_insert_with(|| v.clone());
    }
    serde_json::to_vec(&Value::Object(root))
        .map_err(|_| MediaError::protocol("The provider video metadata could not be encoded."))
}

pub fn encode_strict_video_object(
    source: &OifDocument,
    upstream_id: &str,
    local_id: &str,
    route: &str,
) -> Result<Vec<u8>, MediaError> {
    if source.root().kind() != Kind::Object {
        return Err(MediaError::protocol(
            "The native video metadata is unavailable.",
        ));
    }
    if source.root().lookup("id").and_then(|v| v.text()).as_deref() != Some(upstream_id) {
        return Err(MediaError::protocol("The native video identity changed."));
    }
    let local_json = serde_json::to_string(local_id)
        .map_err(|_| MediaError::protocol("The native video metadata could not be projected."))?;
    let mut changes = vec![Change::set(
        "/id",
        local_json,
        Origin::ResourceBinding,
        "owned local video job identity",
    )];
    if !route.is_empty() {
        let route_json = serde_json::to_string(route).map_err(|_| {
            MediaError::protocol("The native video metadata could not be projected.")
        })?;
        changes.push(Change::set(
            "/model",
            route_json,
            Origin::IdentityBinding,
            "published route identity",
        ));
    }
    let projected = apply(source, &changes)
        .map_err(|_| MediaError::protocol("The native video metadata could not be projected."))?;
    Ok(projected.raw().as_bytes().to_vec())
}

pub fn valid_strict_video_job_source(source: &OifDocument, upstream_id: &str, model: &str) -> bool {
    let root = source.root();
    if root.kind() != Kind::Object {
        return false;
    }
    let got_id = root.lookup("id").and_then(|v| v.text());
    let got_model = root.lookup("model").and_then(|v| v.text());
    let got_obj = root.lookup("object").and_then(|v| v.text());
    let got_status = root.lookup("status").and_then(|v| v.text());
    got_id.as_deref() == Some(upstream_id)
        && got_model.as_deref() == Some(model)
        && got_obj.as_deref() == Some("video")
        && got_status.as_deref().and_then(VideoJobState::of).is_some()
}

pub fn encode_video_list_response(result: &VideoListResult) -> Result<Vec<u8>, MediaError> {
    let mut items = Vec::with_capacity(result.jobs.len());
    for job in &result.jobs {
        let raw = encode_video_object(job, &job.id, &job.route)?;
        let val: Value = serde_json::from_slice(&raw)
            .map_err(|_| MediaError::protocol("The provider video list could not be encoded."))?;
        items.push(val);
    }
    let mut doc = serde_json::json!({
        "object": "list",
        "data": items,
        "has_more": result.has_more,
    });
    if let Some(ref first) = result.first_id {
        doc["first_id"] = Value::String(first.clone());
    }
    if let Some(ref last) = result.last_id {
        doc["last_id"] = Value::String(last.clone());
    }
    serde_json::to_vec(&doc)
        .map_err(|_| MediaError::protocol("The provider video list could not be encoded."))
}

pub fn decode_video_delete_response(body: &[u8]) -> Result<VideoDeleteResult, MediaError> {
    let obj = parse_json_object(
        body,
        "The provider video delete response is not valid JSON.",
    )?;
    Ok(VideoDeleteResult {
        id: obj
            .get("id")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_owned(),
        deleted: obj.get("deleted").and_then(Value::as_bool).unwrap_or(false),
        object: obj.get("object").and_then(Value::as_str).map(str::to_owned),
        extra: diff_map(&obj, &["id", "object", "deleted"]),
    })
}

pub fn encode_video_delete_response(
    result: &VideoDeleteResult,
    local_id: &str,
) -> Result<Vec<u8>, MediaError> {
    let mut root = Map::new();
    root.insert("id".to_owned(), Value::String(local_id.to_owned()));
    root.insert(
        "object".to_owned(),
        Value::String(
            result
                .object
                .as_deref()
                .filter(|s| !s.is_empty())
                .unwrap_or("video.deleted")
                .to_owned(),
        ),
    );
    root.insert("deleted".to_owned(), Value::Bool(result.deleted));
    for (k, v) in &result.extra {
        root.entry(k.clone()).or_insert_with(|| v.clone());
    }
    serde_json::to_vec(&Value::Object(root)).map_err(|_| {
        MediaError::protocol("The provider video deletion receipt could not be encoded.")
    })
}
