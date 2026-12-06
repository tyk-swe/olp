use std::collections::BTreeMap;
use std::collections::btree_map::Entry;
use std::io::{self, Read};
use std::sync::Arc;

use olp_domain::media::MediaOperation;
use olp_platform::staging::{
    Artifact, Handle, OpenedArtifact, Spool, SpoolError, StagedEntry, UploadSpec,
};

use crate::media::{
    DEFAULT_IMAGE_UPLOAD_LIMIT, MediaError, operation_upload_limit, validate_upload_content_type,
};
use crate::util::base64_decode;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StagedPart {
    pub handle: Handle,
    pub digest: String,
    pub filename: String,
    pub content_type: String,
    pub content_length: u64,
}

impl StagedPart {
    pub fn from_artifact(artifact: Artifact, filename: String) -> Self {
        Self {
            handle: artifact.handle,
            digest: artifact.digest,
            filename,
            content_type: artifact.content_type,
            content_length: artifact.content_length,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum FormFieldValue {
    Text(String),
    File(StagedPart),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FormField {
    pub name: String,
    pub value: FormFieldValue,
}

#[derive(Debug, Clone)]
pub struct StagedForm {
    fields: Vec<FormField>,
    consumed: Vec<bool>,
    normalized: bool,
    error: Option<String>,
}

impl StagedForm {
    pub fn new(fields: Vec<FormField>, normalized: bool) -> Self {
        let len = fields.len();
        Self {
            fields,
            consumed: vec![false; len],
            normalized,
            error: None,
        }
    }

    pub fn source_fields(&self) -> (Vec<FormField>, bool) {
        (self.fields.clone(), self.normalized)
    }

    pub fn error(&self) -> Option<&str> {
        self.error.as_deref()
    }

    pub fn take_single_file(&mut self, name: &str) -> Option<StagedPart> {
        let mut found = None;
        for (idx, field) in self.fields.iter().enumerate() {
            if self.consumed[idx] || field.name != name {
                continue;
            }
            self.consumed[idx] = true;
            match &field.value {
                FormFieldValue::File(part) => {
                    if found.is_some() {
                        self.set_err(format!("The {name} field must not be repeated."));
                        return None;
                    }
                    found = Some(part.clone());
                }
                FormFieldValue::Text(_) => {
                    self.set_err(format!("The {name} field must be a file upload."));
                    return None;
                }
            }
        }
        found
    }

    pub fn take_files_with_prefix(&mut self, prefix: &str) -> Vec<StagedPart> {
        let mut out = Vec::new();
        let bracketed = format!("{prefix}[]");
        for idx in 0..self.fields.len() {
            if self.consumed[idx] {
                continue;
            }
            let name = &self.fields[idx].name;
            let matched = name == prefix
                || name == &bracketed
                || (name.starts_with(prefix) && name.as_bytes().get(prefix.len()) == Some(&b'['));
            if !matched {
                continue;
            }
            self.consumed[idx] = true;
            match &self.fields[idx].value {
                FormFieldValue::File(part) => out.push(part.clone()),
                FormFieldValue::Text(_) => {
                    self.set_err(format!("The {prefix} field must be a file upload."));
                }
            }
        }
        out
    }

    pub fn required(&mut self, name: &str) -> String {
        match self.optional(name) {
            Some(value) if !value.is_empty() => value,
            _ => {
                self.set_err(format!("The {name} field is required."));
                String::new()
            }
        }
    }

    pub fn optional(&mut self, name: &str) -> Option<String> {
        let mut found = None;
        for (idx, field) in self.fields.iter().enumerate() {
            if self.consumed[idx] || field.name != name {
                continue;
            }
            self.consumed[idx] = true;
            match &field.value {
                FormFieldValue::Text(text) => {
                    if found.is_some() {
                        self.set_err(format!("The {name} field must not be repeated."));
                        return None;
                    }
                    found = Some(text.clone());
                }
                FormFieldValue::File(_) => {
                    self.set_err(format!("The {name} field must be text."));
                    return None;
                }
            }
        }
        found
    }

    pub fn optional_i64(&mut self, name: &str) -> Option<i64> {
        let raw = self.optional(name)?;
        if let Ok(val) = raw.parse::<i64>() {
            Some(val)
        } else {
            self.set_err(format!("The {name} field must be an integer."));
            None
        }
    }

    pub fn optional_f64(&mut self, name: &str) -> Option<f64> {
        let raw = self.optional(name)?;
        match raw.parse::<f64>() {
            Ok(val) if val.is_finite() => Some(val),
            _ => {
                self.set_err(format!("The {name} field must be a number."));
                None
            }
        }
    }

    pub fn optional_bool(&mut self, name: &str) -> Option<bool> {
        let raw = self.optional(name)?;
        match raw.as_str() {
            "true" => Some(true),
            "false" => Some(false),
            _ => {
                self.set_err(format!("The {name} field must be a boolean."));
                None
            }
        }
    }

    pub fn take_repeated(&mut self, name: &str) -> Vec<String> {
        let mut out = Vec::new();
        let bracketed = format!("{name}[]");
        for idx in 0..self.fields.len() {
            if self.consumed[idx]
                || (self.fields[idx].name != name && self.fields[idx].name != bracketed)
            {
                continue;
            }
            self.consumed[idx] = true;
            match &self.fields[idx].value {
                FormFieldValue::Text(text) => out.push(text.clone()),
                FormFieldValue::File(_) => {
                    self.set_err(format!("The {name} field must be text."));
                }
            }
        }
        out
    }

    pub fn take_extensions(&mut self) -> Result<BTreeMap<String, String>, MediaError> {
        let mut extra = BTreeMap::new();
        for idx in 0..self.fields.len() {
            if self.consumed[idx] {
                continue;
            }
            self.consumed[idx] = true;
            let field_name = self.fields[idx].name.clone();
            match &self.fields[idx].value {
                FormFieldValue::Text(text) => match extra.entry(field_name) {
                    Entry::Occupied(entry) => {
                        let key = entry.key().clone();
                        self.set_err(format!("The {key} field must not be repeated."));
                    }
                    Entry::Vacant(entry) => {
                        entry.insert(text.clone());
                    }
                },
                FormFieldValue::File(_) => {
                    self.set_err(format!("Unexpected file field {field_name}."));
                }
            }
        }
        if let Some(ref msg) = self.error {
            return Err(MediaError::invalid(msg.clone()));
        }
        Ok(extra)
    }

    fn set_err(&mut self, msg: String) {
        if self.error.is_none() {
            self.error = Some(msg);
        }
    }
}

#[derive(Clone)]
pub struct MediaSpool {
    inner: Arc<Spool>,
}

impl MediaSpool {
    pub fn new(spool: Arc<Spool>) -> Self {
        Self { inner: spool }
    }

    pub fn inner(&self) -> &Arc<Spool> {
        &self.inner
    }

    pub fn stage_upload<R: Read>(
        &self,
        op: MediaOperation,
        filename: &str,
        content_type: &str,
        limit_override: Option<u64>,
        body: R,
    ) -> Result<(StagedEntry, StagedPart), MediaError> {
        validate_upload_content_type(op, content_type)?;
        let maximum_length = limit_override.unwrap_or_else(|| operation_upload_limit(op));
        let entry = self
            .inner
            .put(
                UploadSpec {
                    filename: filename.to_owned(),
                    content_type: content_type.to_owned(),
                    maximum_length,
                },
                body,
            )
            .map_err(|e| map_spool_error(&e))?;
        let safe_name =
            olp_platform::staging::safe_filename(filename).map_err(|e| map_spool_error(&e))?;
        let part = StagedPart::from_artifact(entry.artifact().clone(), safe_name);
        Ok((entry, part))
    }

    pub fn stage_base64_image(
        &self,
        b64: &str,
        index: usize,
        limit_override: Option<u64>,
    ) -> Result<StagedEntry, MediaError> {
        let decoded = base64_decode(b64).ok_or_else(|| {
            MediaError::protocol("The provider returned invalid base64 image data.")
        })?;
        let maximum_length = limit_override.unwrap_or(DEFAULT_IMAGE_UPLOAD_LIMIT);
        let filename = format!("image-{index}.png");
        self.inner
            .put(
                UploadSpec {
                    filename,
                    content_type: "image/png".to_owned(),
                    maximum_length,
                },
                decoded.as_slice(),
            )
            .map_err(|e| map_spool_error(&e))
    }

    pub fn open_part(&self, handle: &Handle) -> Result<OpenedArtifact, MediaError> {
        self.inner.open(handle).map_err(|e| map_spool_error(&e))
    }

    pub fn remove_part(&self, handle: &Handle) -> Result<(), MediaError> {
        self.inner.remove(handle).map_err(|e| map_spool_error(&e))
    }
}

fn map_spool_error(err: &SpoolError) -> MediaError {
    match err {
        SpoolError::TooLarge { maximum } => MediaError::too_large(*maximum),
        SpoolError::InvalidFilename | SpoolError::InvalidHandle | SpoolError::ZeroLimit => {
            MediaError::invalid(err.to_string())
        }
        SpoolError::NotFound => {
            MediaError::fail(404, "not_found", "The media artifact was not found.")
        }
        SpoolError::Unavailable
        | SpoolError::InvalidCapacity { .. }
        | SpoolError::SourceRead(_)
        | SpoolError::Io(_) => MediaError::fail(
            503,
            "media_spool_unavailable",
            "The media spool is unavailable.",
        ),
    }
}

pub fn write_multipart<F>(
    boundary: &str,
    fields: &[FormField],
    mut open_part: F,
) -> Result<Vec<u8>, io::Error>
where
    F: FnMut(&StagedPart) -> Result<Vec<u8>, io::Error>,
{
    let mut out = Vec::new();
    for field in fields {
        out.extend_from_slice(b"--");
        out.extend_from_slice(boundary.as_bytes());
        out.extend_from_slice(b"\r\n");
        let name = escape_header_quote(&field.name);
        match &field.value {
            FormFieldValue::Text(text) => {
                out.extend_from_slice(
                    format!("Content-Disposition: form-data; name=\"{name}\"\r\n\r\n").as_bytes(),
                );
                out.extend_from_slice(text.as_bytes());
                out.extend_from_slice(b"\r\n");
            }
            FormFieldValue::File(part) => {
                let filename = escape_header_quote(&part.filename);
                let ct = if part.content_type.is_empty() {
                    "application/octet-stream"
                } else {
                    part.content_type.as_str()
                };
                out.extend_from_slice(
                    format!(
                        "Content-Disposition: form-data; name=\"{name}\"; filename=\"{filename}\"\r\nContent-Type: {ct}\r\n\r\n"
                    )
                    .as_bytes(),
                );
                let bytes = open_part(part)?;
                out.extend_from_slice(&bytes);
                out.extend_from_slice(b"\r\n");
            }
        }
    }
    out.extend_from_slice(b"--");
    out.extend_from_slice(boundary.as_bytes());
    out.extend_from_slice(b"--\r\n");
    Ok(out)
}

fn escape_header_quote(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    for ch in value.chars() {
        match ch {
            '\\' => out.push_str("\\\\"),
            '"' => out.push_str("\\\""),
            '\r' | '\n' | '\0' => {}
            other => out.push(other),
        }
    }
    out
}
