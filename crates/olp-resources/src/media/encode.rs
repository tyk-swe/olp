use std::collections::BTreeMap;

use olp_connectors::{ConnectorConfig, ConnectorKind};
use serde_json::Value;

use crate::media::encode_native::{encode_bedrock_image, encode_vertex_image, merge_extra_json};
use crate::media::request::{
    ImageEdit, ImageGeneration, ImageVariation, MediaParams, MediaRequest, Speech, Transcription,
    Translation, VideoCreate,
};
use crate::media::spool::{FormField, FormFieldValue};
use crate::media::transform::{CallBody, CallEndpoint, JobCall, ReplyKind, UpstreamCall};
use crate::media::{MediaError, video_job_path};

pub fn encode_request(
    req: &MediaRequest,
    cfg: &ConnectorConfig,
    model: &str,
) -> Result<UpstreamCall, MediaError> {
    match &req.params {
        MediaParams::ImageGeneration(p) => encode_image_generation(req, p, cfg, model),
        MediaParams::ImageEdit(p) => Ok(encode_image_edit(req, p, model)),
        MediaParams::ImageVariation(p) => Ok(encode_image_variation(req, p, model)),
        MediaParams::Speech(p) => encode_speech(req, p, model),
        MediaParams::Transcription(p) => Ok(encode_transcription(req, p, model)),
        MediaParams::Translation(p) => Ok(encode_translation(req, p, model)),
        MediaParams::VideoCreate(p) => Ok(encode_video_create(req, p, model)),
    }
}

pub fn encode_job(job: &JobCall) -> Result<UpstreamCall, MediaError> {
    match job {
        JobCall::VideoGet { id } => Ok(UpstreamCall {
            method: "GET",
            endpoint: CallEndpoint::Path {
                path: video_job_path(id, "")?,
                query: BTreeMap::new(),
            },
            accept: "application/json",
            body: CallBody::None,
            reply: ReplyKind::VideoJob,
            ambiguous: false,
        }),
        JobCall::VideoDelete { id } => Ok(UpstreamCall {
            method: "DELETE",
            endpoint: CallEndpoint::Path {
                path: video_job_path(id, "")?,
                query: BTreeMap::new(),
            },
            accept: "application/json",
            body: CallBody::None,
            reply: ReplyKind::VideoDeleted,
            ambiguous: true,
        }),
        JobCall::VideoContent { id, variant } => {
            let mut query = BTreeMap::new();
            if !variant.is_empty() {
                query.insert("variant".to_owned(), variant.clone());
            }
            Ok(UpstreamCall {
                method: "GET",
                endpoint: CallEndpoint::Path {
                    path: video_job_path(id, "content")?,
                    query,
                },
                accept: "*/*",
                body: CallBody::None,
                reply: ReplyKind::VideoContent,
                ambiguous: false,
            })
        }
    }
}

fn encode_image_generation(
    req: &MediaRequest,
    p: &ImageGeneration,
    cfg: &ConnectorConfig,
    model: &str,
) -> Result<UpstreamCall, MediaError> {
    if cfg.kind == ConnectorKind::VertexAi {
        return encode_vertex_image(req, p, model);
    }
    if cfg.kind == ConnectorKind::Bedrock {
        return encode_bedrock_image(req, p, model);
    }
    let mut map = serde_json::to_value(p)
        .ok()
        .and_then(|v| v.as_object().cloned())
        .ok_or_else(|| MediaError::invalid("The media request could not be encoded."))?;
    map.insert("model".to_owned(), Value::String(model.to_owned()));
    map.retain(|_, v| !v.is_null());
    merge_extra_json(&mut map, &req.json_extra)?;
    let body = serde_json::to_vec(&map)
        .map_err(|_| MediaError::invalid("The media request could not be encoded."))?;
    Ok(UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "images/generations".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Json(body),
        reply: if p.stream {
            ReplyKind::Events
        } else {
            ReplyKind::Image
        },
        ambiguous: true,
    })
}

fn encode_image_edit(req: &MediaRequest, p: &ImageEdit, model: &str) -> UpstreamCall {
    let mut fields = vec![text_field("model", model), text_field("prompt", &p.prompt)];
    if p.images.len() == 1 {
        fields.push(FormField {
            name: "image".to_owned(),
            value: FormFieldValue::File(p.images[0].clone()),
        });
    } else {
        for (idx, img) in p.images.iter().enumerate() {
            fields.push(FormField {
                name: format!("image[{idx}]"),
                value: FormFieldValue::File(img.clone()),
            });
        }
    }
    if let Some(ref mask) = p.mask {
        fields.push(FormField {
            name: "mask".to_owned(),
            value: FormFieldValue::File(mask.clone()),
        });
    }
    push_opt_text(&mut fields, "n", p.count.map(|v| v.to_string()));
    push_opt_text(&mut fields, "size", p.size.clone());
    fields.push(text_field("stream", &p.stream.to_string()));
    push_opt_text(&mut fields, "quality", p.quality.clone());
    push_opt_text(&mut fields, "response_format", p.format.clone());
    push_opt_text(&mut fields, "user", p.user.clone());
    push_opt_text(&mut fields, "background", p.background.clone());
    push_opt_text(&mut fields, "input_fidelity", p.input_fidelity.clone());
    push_opt_text(
        &mut fields,
        "output_compression",
        p.output_compression.map(|v| v.to_string()),
    );
    push_opt_text(&mut fields, "output_format", p.output_format.clone());
    push_opt_text(
        &mut fields,
        "partial_images",
        p.partial_images.map(|v| v.to_string()),
    );
    append_extra_form(&mut fields, &req.form_extra);
    UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "images/edits".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Form(fields),
        reply: if p.stream {
            ReplyKind::Events
        } else {
            ReplyKind::Image
        },
        ambiguous: true,
    }
}

fn encode_image_variation(req: &MediaRequest, p: &ImageVariation, model: &str) -> UpstreamCall {
    let mut fields = vec![
        text_field("model", model),
        FormField {
            name: "image".to_owned(),
            value: FormFieldValue::File(p.image.clone()),
        },
    ];
    push_opt_text(&mut fields, "n", p.count.map(|v| v.to_string()));
    push_opt_text(&mut fields, "size", p.size.clone());
    push_opt_text(&mut fields, "response_format", p.format.clone());
    push_opt_text(&mut fields, "user", p.user.clone());
    append_extra_form(&mut fields, &req.form_extra);
    UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "images/variations".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Form(fields),
        reply: ReplyKind::Image,
        ambiguous: true,
    }
}

fn encode_speech(req: &MediaRequest, p: &Speech, model: &str) -> Result<UpstreamCall, MediaError> {
    let mut map = serde_json::to_value(p)
        .ok()
        .and_then(|v| v.as_object().cloned())
        .ok_or_else(|| MediaError::invalid("The media request could not be encoded."))?;
    map.insert("model".to_owned(), Value::String(model.to_owned()));
    map.retain(|_, v| !v.is_null());
    merge_extra_json(&mut map, &req.json_extra)?;
    let body = serde_json::to_vec(&map)
        .map_err(|_| MediaError::invalid("The media request could not be encoded."))?;
    Ok(UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "audio/speech".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Json(body),
        reply: if p.stream_format.as_deref() == Some("sse") {
            ReplyKind::Events
        } else {
            ReplyKind::Audio
        },
        ambiguous: true,
    })
}

fn encode_transcription(req: &MediaRequest, p: &Transcription, model: &str) -> UpstreamCall {
    let mut fields = vec![
        text_field("model", model),
        FormField {
            name: "file".to_owned(),
            value: FormFieldValue::File(p.file.clone()),
        },
    ];
    push_opt_text(&mut fields, "language", p.language.clone());
    push_opt_text(&mut fields, "prompt", p.prompt.clone());
    push_opt_text(&mut fields, "response_format", p.format.clone());
    push_opt_text(
        &mut fields,
        "temperature",
        p.temperature.map(|v| v.to_string()),
    );
    for value in &p.include {
        fields.push(text_field("include[]", value));
    }
    for value in &p.timestamp_granularities {
        fields.push(text_field("timestamp_granularities[]", value));
    }
    if !p.chunking_strategy.is_empty() {
        fields.push(text_field("chunking_strategy", &p.chunking_strategy));
    }
    for (name, reference) in p
        .known_speaker_names
        .iter()
        .zip(p.known_speaker_references.iter())
    {
        fields.push(text_field("known_speaker_names[]", name));
        fields.push(text_field("known_speaker_references[]", reference));
    }
    fields.push(text_field("stream", &p.stream.to_string()));
    append_extra_form(&mut fields, &req.form_extra);
    UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "audio/transcriptions".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Form(fields),
        reply: if p.stream {
            ReplyKind::Events
        } else {
            ReplyKind::Transcript {
                format: p.format.clone().unwrap_or_else(|| "json".to_owned()),
            }
        },
        ambiguous: true,
    }
}

fn encode_translation(req: &MediaRequest, p: &Translation, model: &str) -> UpstreamCall {
    let mut fields = vec![
        text_field("model", model),
        FormField {
            name: "file".to_owned(),
            value: FormFieldValue::File(p.file.clone()),
        },
    ];
    push_opt_text(&mut fields, "prompt", p.prompt.clone());
    push_opt_text(&mut fields, "response_format", p.format.clone());
    push_opt_text(
        &mut fields,
        "temperature",
        p.temperature.map(|v| v.to_string()),
    );
    append_extra_form(&mut fields, &req.form_extra);
    UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "audio/translations".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Form(fields),
        reply: ReplyKind::Transcript {
            format: p.format.clone().unwrap_or_else(|| "json".to_owned()),
        },
        ambiguous: true,
    }
}

fn encode_video_create(req: &MediaRequest, p: &VideoCreate, model: &str) -> UpstreamCall {
    let mut fields = vec![text_field("model", model), text_field("prompt", &p.prompt)];
    push_opt_text(&mut fields, "seconds", p.seconds.clone());
    push_opt_text(&mut fields, "size", p.size.clone());
    if let Some(ref input_ref) = p.input_ref {
        fields.push(FormField {
            name: "input_reference".to_owned(),
            value: FormFieldValue::File(input_ref.clone()),
        });
    }
    append_extra_form(&mut fields, &req.form_extra);
    UpstreamCall {
        method: "POST",
        endpoint: CallEndpoint::Path {
            path: "videos".to_owned(),
            query: BTreeMap::new(),
        },
        accept: "application/json",
        body: CallBody::Form(fields),
        reply: ReplyKind::VideoJob,
        ambiguous: true,
    }
}

fn text_field(name: &str, value: &str) -> FormField {
    FormField {
        name: name.to_owned(),
        value: FormFieldValue::Text(value.to_owned()),
    }
}

fn push_opt_text(fields: &mut Vec<FormField>, name: &str, value: Option<String>) {
    if let Some(text) = value {
        fields.push(FormField {
            name: name.to_owned(),
            value: FormFieldValue::Text(text),
        });
    }
}

fn append_extra_form(fields: &mut Vec<FormField>, extra: &BTreeMap<String, String>) {
    for (name, value) in extra {
        fields.push(FormField {
            name: name.clone(),
            value: FormFieldValue::Text(value.clone()),
        });
    }
}
