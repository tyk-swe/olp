use std::collections::BTreeMap;

use olp_domain::ids::valid_route_slug;
use olp_domain::oif::{Kind, Limits, OifDocument, parse_json};
use olp_protocols::wire::{valid_transcription_response_format, valid_translation_response_format};
use serde::Deserialize;
use serde_json::Value;

use crate::media::request::{
    ImageEdit, ImageGeneration, ImageVariation, MediaParams, MediaRequest, MediaSource, Speech,
    Transcription, Translation, VideoCreate,
};
use crate::media::spool::StagedForm;
use crate::media::{MAX_VIDEO_PROMPT_LENGTH, MediaError};

const VIDEO_SIZES: &[&str] = &["720x1280", "1280x720", "1024x1792", "1792x1024"];
const TRANSCRIPTION_CONTROLS: &[&str] = &[
    "stream",
    "language",
    "include",
    "timestamp_granularities",
    "chunking_strategy",
    "known_speaker_names",
    "known_speaker_references",
];

pub fn decode_image_generation(body: &[u8]) -> Result<MediaRequest, MediaError> {
    let known = [
        "prompt",
        "n",
        "size",
        "stream",
        "quality",
        "response_format",
        "style",
        "user",
        "background",
        "moderation",
        "output_compression",
        "output_format",
        "partial_images",
    ];
    let (route, params, doc, extra) = decode_json::<ImageGeneration>(body, &known)?;
    if params.prompt.trim().is_empty() {
        return Err(MediaError::invalid("The image prompt is required."));
    }
    if params.count.is_some_and(|c| c < 1) {
        return Err(MediaError::invalid("The image count must be at least 1."));
    }
    build_json_request(route, MediaParams::ImageGeneration(params), extra, doc)
}

pub fn decode_image_edit(form: &mut StagedForm) -> Result<MediaRequest, MediaError> {
    let images = form.take_files_with_prefix("image");
    let mask = form.take_single_file("mask");
    let route = form.required("model");
    let prompt = form.required("prompt");
    let count = form.optional_i64("n");
    let params = ImageEdit {
        images,
        mask,
        prompt,
        count,
        size: form.optional("size"),
        stream: form.optional_bool("stream").unwrap_or(false),
        quality: form.optional("quality"),
        format: form.optional("response_format"),
        user: form.optional("user"),
        background: form.optional("background"),
        input_fidelity: form.optional("input_fidelity"),
        output_compression: form.optional_i64("output_compression"),
        output_format: form.optional("output_format"),
        partial_images: form.optional_i64("partial_images"),
    };
    let extra = form.take_extensions()?;
    if params.images.is_empty() {
        return Err(MediaError::invalid("The image file is required."));
    }
    if params.prompt.trim().is_empty() {
        return Err(MediaError::invalid("The image prompt is required."));
    }
    if params.count.is_some_and(|c| c < 1) {
        return Err(MediaError::invalid("The image count must be at least 1."));
    }
    build_form_request(form, route, MediaParams::ImageEdit(params), extra)
}

pub fn decode_image_variation(form: &mut StagedForm) -> Result<MediaRequest, MediaError> {
    let image = form.take_single_file("image");
    let route = form.required("model");
    let count = form.optional_i64("n");
    let size = form.optional("size");
    let format = form.optional("response_format");
    let user = form.optional("user");
    let extra = form.take_extensions()?;
    let Some(image) = image else {
        return Err(MediaError::invalid("The image file is required."));
    };
    if count.is_some_and(|c| c < 1) {
        return Err(MediaError::invalid("The image count must be at least 1."));
    }
    build_form_request(
        form,
        route,
        MediaParams::ImageVariation(ImageVariation {
            image,
            count,
            size,
            format,
            user,
        }),
        extra,
    )
}

pub fn decode_speech(body: &[u8]) -> Result<MediaRequest, MediaError> {
    let known = [
        "input",
        "voice",
        "response_format",
        "instructions",
        "speed",
        "stream_format",
    ];
    let (route, params, doc, extra) = decode_json::<Speech>(body, &known)?;
    if params.input.is_empty() {
        return Err(MediaError::invalid("The speech input is required."));
    }
    if params.voice.is_empty() {
        return Err(MediaError::invalid("The speech voice is required."));
    }
    if params
        .speed
        .is_some_and(|s| !s.is_finite() || !(0.25..=4.0).contains(&s))
    {
        return Err(MediaError::invalid(
            "The speech speed must be between 0.25 and 4.0.",
        ));
    }
    build_json_request(route, MediaParams::Speech(params), extra, doc)
}

pub fn decode_transcription(form: &mut StagedForm) -> Result<MediaRequest, MediaError> {
    let file = form.take_single_file("file");
    let format = form.optional("response_format");
    let names = form.take_repeated("known_speaker_names");
    let references = form.take_repeated("known_speaker_references");
    let route = form.required("model");
    let language = form.optional("language");
    let prompt = form.optional("prompt");
    let temperature = form.optional_f64("temperature");
    let include = form.take_repeated("include");
    let granularities = form.take_repeated("timestamp_granularities");
    let chunking = form.optional("chunking_strategy");
    let stream = form.optional_bool("stream").unwrap_or(false);
    let extra = form.take_extensions()?;
    let effective = format.as_deref().unwrap_or("json");
    let Some(file) = file else {
        return Err(MediaError::invalid("The audio file is required."));
    };
    if !valid_temperature(temperature) {
        return Err(MediaError::invalid(
            "The transcription temperature must be between 0 and 1.",
        ));
    }
    if !valid_transcription_response_format(effective) {
        return Err(MediaError::invalid(
            "The transcription response_format is not supported.",
        ));
    }
    if !granularities.is_empty()
        && (effective != "verbose_json"
            || !granularities.iter().all(|v| v == "word" || v == "segment"))
    {
        return Err(MediaError::invalid(
            "The timestamp_granularities field requires verbose_json with word or segment values.",
        ));
    }
    if !include.is_empty() && (effective != "json" || !include.iter().all(|v| v == "logprobs")) {
        return Err(MediaError::invalid(
            "The include field requires the json response format with logprobs values.",
        ));
    }
    if !valid_known_speakers(effective, &names, &references) {
        return Err(MediaError::invalid(
            "The known speaker fields require diarized_json with at most four name/reference pairs.",
        ));
    }
    if let Some(ref c) = chunking
        && c != "auto"
        && serde_json::from_str::<Value>(c).is_err()
    {
        return Err(MediaError::invalid(
            r#"chunking_strategy must be "auto" or JSON."#,
        ));
    }
    let params = Transcription {
        file,
        format,
        language,
        prompt,
        temperature,
        include,
        timestamp_granularities: granularities,
        chunking_strategy: chunking.unwrap_or_default(),
        known_speaker_names: names,
        known_speaker_references: references,
        stream,
    };
    build_form_request(form, route, MediaParams::Transcription(params), extra)
}

pub fn decode_translation(form: &mut StagedForm) -> Result<MediaRequest, MediaError> {
    let file = form.take_single_file("file");
    let route = form.required("model");
    let format = form.optional("response_format");
    let prompt = form.optional("prompt");
    let temperature = form.optional_f64("temperature");
    let extra = form.take_extensions()?;
    let Some(file) = file else {
        return Err(MediaError::invalid(
            "Audio translation requires a file and a model naming a route.",
        ));
    };
    if !valid_route_slug(&route) {
        return Err(MediaError::invalid(
            "Audio translation requires a file and a model naming a route.",
        ));
    }
    if let Some(ref f) = format
        && !valid_translation_response_format(f)
    {
        return Err(MediaError::invalid(
            "The translation response_format is not supported.",
        ));
    }
    if !valid_temperature(temperature) {
        return Err(MediaError::invalid(
            "The translation temperature must be between 0 and 1.",
        ));
    }
    for name in extra.keys() {
        let control = name.split('[').next().unwrap_or(name);
        if TRANSCRIPTION_CONTROLS.contains(&control) {
            return Err(MediaError::fail(
                400,
                "unsupported_parameter",
                "Audio translation does not support transcription controls.",
            ));
        }
    }
    build_form_request(
        form,
        route,
        MediaParams::Translation(Translation {
            file,
            format,
            prompt,
            temperature,
        }),
        extra,
    )
}

pub fn decode_video_create(form: &mut StagedForm) -> Result<MediaRequest, MediaError> {
    let route = form.required("model");
    let prompt = form.required("prompt");
    let input_ref = form.take_single_file("input_reference");
    let seconds = form.optional("seconds");
    let size = form.optional("size");
    let extra = form.take_extensions()?;
    if prompt.is_empty() || prompt.len() > MAX_VIDEO_PROMPT_LENGTH {
        return Err(MediaError::invalid(
            "The video prompt must contain 1 to 32000 bytes.",
        ));
    }
    if let Some(ref s) = seconds
        && !matches!(s.as_str(), "4" | "8" | "12")
    {
        return Err(MediaError::invalid(
            "The video seconds must be one of 4, 8, or 12.",
        ));
    }
    if let Some(ref sz) = size
        && !VIDEO_SIZES.contains(&sz.as_str())
    {
        return Err(MediaError::invalid("The video size is not supported."));
    }
    if let Some(ref input) = input_ref
        && !input.content_type.is_empty()
        && !input.content_type.starts_with("image/")
    {
        return Err(MediaError::invalid(
            "The video input_reference must be an image file.",
        ));
    }
    build_form_request(
        form,
        route,
        MediaParams::VideoCreate(VideoCreate {
            prompt,
            seconds,
            size,
            input_ref,
        }),
        extra,
    )
}

#[derive(Deserialize)]
struct ModelOnly {
    #[serde(default)]
    model: String,
}

fn decode_json<P: for<'de> Deserialize<'de>>(
    body: &[u8],
    known: &[&str],
) -> Result<(String, P, OifDocument, BTreeMap<String, Value>), MediaError> {
    let invalid = || MediaError::invalid("The request body is not valid JSON.");
    let trimmed = body.trim_ascii();
    if trimmed.first() != Some(&b'{') {
        return Err(invalid());
    }
    let doc = parse_json(body, Limits::default()).map_err(|_| invalid())?;
    if doc.root().kind() != Kind::Object {
        return Err(invalid());
    }
    let model: ModelOnly = serde_json::from_slice(body).map_err(|_| invalid())?;
    let params: P = serde_json::from_slice(body).map_err(|_| invalid())?;
    let mut extra = BTreeMap::new();
    for (name, raw) in doc.fields() {
        if name == "model" || known.contains(&name.as_str()) {
            continue;
        }
        let val: Value = serde_json::from_str(raw.get()).map_err(|_| invalid())?;
        extra.insert(name, val);
    }
    Ok((model.model, params, doc, extra))
}

fn build_json_request(
    route: String,
    params: MediaParams,
    json_extra: BTreeMap<String, Value>,
    doc: OifDocument,
) -> Result<MediaRequest, MediaError> {
    if !valid_route_slug(&route) {
        return Err(MediaError::invalid("The model field must name a route."));
    }
    Ok(MediaRequest {
        route,
        params,
        json_extra,
        form_extra: BTreeMap::new(),
        source: MediaSource::Json(doc),
    })
}

fn build_form_request(
    form: &StagedForm,
    route: String,
    params: MediaParams,
    form_extra: BTreeMap<String, String>,
) -> Result<MediaRequest, MediaError> {
    if !valid_route_slug(&route) {
        return Err(MediaError::invalid("The model field must name a route."));
    }
    let (parts, normalized) = form.source_fields();
    Ok(MediaRequest {
        route,
        params,
        json_extra: BTreeMap::new(),
        form_extra,
        source: MediaSource::Form { parts, normalized },
    })
}

fn valid_temperature(value: Option<f64>) -> bool {
    value.is_none_or(|v| v.is_finite() && (0.0..=1.0).contains(&v))
}

fn valid_known_speakers(effective: &str, names: &[String], references: &[String]) -> bool {
    if names.is_empty() && references.is_empty() {
        return true;
    }
    effective == "diarized_json"
        && !names.is_empty()
        && names.len() <= 4
        && names.len() == references.len()
        && names.iter().all(|n| !n.trim().is_empty() && n.len() <= 64)
        && references.iter().all(|r| r.starts_with("data:audio/"))
}
