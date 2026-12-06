use std::collections::BTreeMap;

use olp_domain::oif::{Kind, OifDocument, Value as OifValue};
use olp_domain::retained::{Endpoint, FAMILIES, Family};
use olp_protocols::wire::{WireFormat, is_responses_item_reference};
use serde::Deserialize;

use crate::retained::observation::RETAINED_SUBMISSION_MARKER_FIELD;
use crate::retained::{KIND_FILE, Resource, ResourceError};
use crate::util::url_path_escape;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Reference {
    pub pointer: String,
    pub kind: String,
    pub id: String,
}

pub fn references_in_request(
    source: &OifDocument,
    family: WireFormat,
) -> Result<Vec<Reference>, ResourceError> {
    match family {
        WireFormat::Gemini | WireFormat::GeminiStream => gemini_references(&source.root()),
        WireFormat::Responses => responses_references(&source.root()),
        _ => Ok(Vec::new()),
    }
}

fn named_ref(
    pointer: &str,
    kind: &str,
    value: Option<OifValue>,
) -> Result<Vec<Reference>, ResourceError> {
    let Some(val) = value else {
        return Ok(Vec::new());
    };
    if matches!(val.kind(), Kind::Absent | Kind::Null) {
        return Ok(Vec::new());
    }
    let Some(id) = val.text().filter(|s| !s.is_empty()) else {
        return Err(ResourceError::InvalidRetainedMetadata(
            "resource reference must be a nonempty string".to_owned(),
        ));
    };
    Ok(vec![Reference {
        pointer: pointer.to_owned(),
        kind: kind.to_owned(),
        id,
    }])
}

fn gemini_references(root: &OifValue) -> Result<Vec<Reference>, ResourceError> {
    if let Some(contents) = root.lookup("contents") {
        for content in contents.elements() {
            if let Some(parts) = content.lookup("parts") {
                reject_provider_managed_gemini_files(&parts)?;
            }
        }
    }
    if let Some(system) = root.lookup("systemInstruction")
        && let Some(parts) = system.lookup("parts")
    {
        reject_provider_managed_gemini_files(&parts)?;
    }
    named_ref(
        "/cachedContent",
        "context_cache",
        root.lookup("cachedContent"),
    )
}

fn reject_provider_managed_gemini_files(parts: &OifValue) -> Result<(), ResourceError> {
    for part in parts.elements() {
        let Some(uri) = part
            .lookup("fileData")
            .and_then(|fd| fd.lookup("fileUri"))
            .and_then(|u| u.text())
        else {
            continue;
        };
        if !uri.is_empty() && is_provider_managed_uri(&uri) {
            return Err(ResourceError::InvalidRetainedMetadata(
                "provider-managed Gemini file references have no qualified generation ownership contract"
                    .to_owned(),
            ));
        }
    }
    Ok(())
}

fn is_provider_managed_uri(uri: &str) -> bool {
    if uri.trim_start_matches('/').starts_with("files/") {
        return true;
    }
    let lower = uri.to_ascii_lowercase();
    if lower.starts_with("gs://") || lower.starts_with("s3://") {
        return true;
    }
    if let Some(rest) = lower
        .strip_prefix("https://")
        .or_else(|| lower.strip_prefix("http://"))
    {
        let host = rest
            .split(['/', ':', '?'])
            .next()
            .unwrap_or_default()
            .trim_end_matches('.');
        return host == "generativelanguage.googleapis.com";
    }
    false
}

fn responses_references(root: &OifValue) -> Result<Vec<Reference>, ResourceError> {
    let mut out = Vec::new();
    if let Some(conv) = root.lookup("conversation")
        && conv.kind() != Kind::Null
    {
        if conv.kind() == Kind::Object {
            let id = conv.lookup("id");
            if id
                .as_ref()
                .is_none_or(|v| matches!(v.kind(), Kind::Absent | Kind::Null))
            {
                return Err(ResourceError::InvalidRetainedMetadata(
                    "conversation needs an identifier".to_owned(),
                ));
            }
            out.extend(named_ref("/conversation/id", "conversation", id)?);
        } else {
            out.extend(named_ref("/conversation", "conversation", Some(conv))?);
        }
    }
    if let Some(input) = root.lookup("input") {
        for (idx, item) in input.elements().into_iter().enumerate() {
            let path = format!("/input/{idx}");
            out.extend(responses_item_references(&item, &path)?);
        }
    }
    if let Some(tools) = root.lookup("tools") {
        for (idx, tool) in tools.elements().into_iter().enumerate() {
            let name = tool
                .lookup("type")
                .and_then(|v| v.text())
                .unwrap_or_default();
            if name == "code_interpreter" {
                return Err(ResourceError::ContractUnavailable);
            }
            if name != "file_search" {
                continue;
            }
            let Some(ids) = tool.lookup("vector_store_ids") else {
                return Err(ResourceError::InvalidRetainedMetadata(
                    "file_search requires owned vector stores".to_owned(),
                ));
            };
            let elems = ids.elements();
            if ids.kind() != Kind::Array || elems.is_empty() {
                return Err(ResourceError::InvalidRetainedMetadata(
                    "file_search requires owned vector stores".to_owned(),
                ));
            }
            for (j, store_id) in elems.into_iter().enumerate() {
                let ptr = format!("/tools/{idx}/vector_store_ids/{j}");
                out.extend(named_ref(&ptr, "vector_store", Some(store_id))?);
            }
        }
    }
    Ok(out)
}

fn responses_item_references(item: &OifValue, path: &str) -> Result<Vec<Reference>, ResourceError> {
    let name = item
        .lookup("type")
        .and_then(|v| v.text())
        .unwrap_or_default();
    if is_responses_item_reference(&name, item.lookup("id").is_some()) {
        return Err(ResourceError::InvalidRetainedMetadata(
            "item_reference is not qualified for generation".to_owned(),
        ));
    }
    if name == "code_interpreter_call" {
        return Err(ResourceError::ContractUnavailable);
    }
    let mut out = file_reference(item, path)?;
    let field = match name.as_str() {
        "function_call_output" | "custom_tool_call_output" | "computer_call_output" => {
            Some("output")
        }
        "" | "message" => Some("content"),
        _ => None,
    };
    if let Some(field_name) = field
        && let Some(content) = item.lookup(field_name)
    {
        let base = format!("{path}/{field_name}");
        if content.kind() == Kind::Object {
            out.extend(file_reference(&content, &base)?);
        } else {
            for (idx, part) in content.elements().into_iter().enumerate() {
                out.extend(file_reference(&part, &format!("{base}/{idx}"))?);
            }
        }
    }
    Ok(out)
}

fn file_reference(part: &OifValue, path: &str) -> Result<Vec<Reference>, ResourceError> {
    let name = part
        .lookup("type")
        .and_then(|v| v.text())
        .unwrap_or_default();
    if matches!(
        name.as_str(),
        "input_file" | "input_image" | "computer_screenshot"
    ) {
        return named_ref(
            &format!("{path}/file_id"),
            KIND_FILE,
            part.lookup("file_id"),
        );
    }
    Ok(Vec::new())
}

pub fn lookup_family(kind: &str) -> Option<(Family, &'static str, &'static str)> {
    for family in FAMILIES {
        if family.kind == kind {
            return Some((family.clone(), family.operation, family.surface));
        }
        for child in family.children {
            if child.kind == kind {
                return Some((child.clone(), family.operation, family.surface));
            }
        }
    }
    None
}

pub fn poll_path(
    kind: &str,
    upstream: &str,
    parent_upstream: Option<&str>,
) -> Result<(String, Endpoint), ResourceError> {
    let (family, operation, surface) =
        lookup_family(kind).ok_or(ResourceError::ContractUnavailable)?;
    let endpoint = Endpoint {
        operation,
        surface,
        kind: family.kind,
        identity: family.identity,
        collection: family.collection,
        providers: family.providers,
        metered: family.metered,
        action: "get",
        method: "GET",
        pattern: String::new(),
        ancestors: Vec::new(),
    };
    let path = match kind {
        "fine_tuning_job" => format!("fine_tuning/jobs/{}", url_path_escape(upstream)),
        "vertex_tuning_job" => {
            let tail = upstream.rsplit("/tuningJobs/").next().unwrap_or(upstream);
            format!("tuningJobs/{}", url_path_escape(tail))
        }
        "vector_store" => format!("vector_stores/{}", url_path_escape(upstream)),
        "container" => format!("containers/{}", url_path_escape(upstream)),
        "context_cache" => {
            let trimmed = upstream.strip_prefix("cachedContents/").unwrap_or(upstream);
            format!("cachedContents/{}", url_path_escape(trimmed))
        }
        "eval_run" | "vector_store_file" | "vector_store_batch" | "container_file" => {
            let parent = parent_upstream.ok_or(ResourceError::ContractUnavailable)?;
            let (parent_seg, child_seg) = match kind {
                "eval_run" => ("evals", "runs"),
                "vector_store_file" => ("vector_stores", "files"),
                "vector_store_batch" => ("vector_stores", "file_batches"),
                _ => ("containers", "files"),
            };
            format!(
                "{parent_seg}/{}/{child_seg}/{}",
                url_path_escape(parent),
                url_path_escape(upstream)
            )
        }
        _ => return Err(ResourceError::ContractUnavailable),
    };
    Ok((path, endpoint))
}

#[derive(Deserialize)]
struct AdoptionPayload {
    #[serde(default)]
    id: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    metadata: BTreeMap<String, String>,
    #[serde(default)]
    labels: BTreeMap<String, String>,
}

pub fn correlate_adoption(
    resource: &Resource,
    endpoint: &Endpoint,
    upstream: &str,
    data: &[u8],
) -> Option<Resource> {
    let native: AdoptionPayload = serde_json::from_slice(data).ok()?;
    let marker = if resource.kind == "vertex_tuning_job" {
        native.labels.get(RETAINED_SUBMISSION_MARKER_FIELD)
    } else {
        native.metadata.get(RETAINED_SUBMISSION_MARKER_FIELD)
    };
    if marker.map(String::as_str) != Some(&resource.uuid.to_string()) {
        return None;
    }
    let identity = if endpoint.identity == "name" {
        &native.name
    } else {
        &native.id
    };
    if identity != upstream {
        return None;
    }
    let mut adopted = resource.clone();
    upstream.clone_into(&mut adopted.upstream_id);
    "active".clone_into(&mut adopted.state);
    Some(adopted)
}
