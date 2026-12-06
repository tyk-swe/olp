use olp_domain::oif::{
    Change, Descriptor, Disposition, Document, Event, Kind, Limits, OifResult, Origin, Outcome,
    Request, parse_json, pointer,
};
use olp_protocols::operations::OperationError;
use olp_protocols::operations::value::error;

use super::media::{BoundMedia, MAX_DOCUMENT_BYTES, MediaInput, MediaTemplate};

impl MediaTemplate {
    pub(super) fn bind_json(
        &self,
        d: Descriptor,
        source_doc: &Document,
        input: &MediaInput,
    ) -> Result<BoundMedia, OperationError> {
        let effective_doc = parse_media_json(&input.json)?;
        verify_json_models(source_doc, &effective_doc, &input.route, &self.model)?;
        let source_req = Request::new(d.clone(), source_doc.clone())?;
        let (changes, dispositions) = self.build_json_overlays(source_doc, &effective_doc)?;
        let effective_req = source_req.with_changes(&changes)?;
        if effective_req.document().raw() != effective_doc.raw() {
            return Err(error(
                "target_capability",
                "/request",
                "exact_media_overlay",
                "The native media request differs from its admitted source overlays.",
            ));
        }
        Ok(BoundMedia {
            receipt: self.build_receipt(&d, dispositions),
            descriptor: d,
            source: Some(source_req),
            effective: Some(effective_req),
            parts: Vec::new(),
        })
    }

    fn build_json_overlays(
        &self,
        source_doc: &Document,
        effective_doc: &Document,
    ) -> Result<(Vec<Change>, Vec<Disposition>), OperationError> {
        let model_json = serde_json::to_string(&self.model).map_err(|_| {
            error(
                "target_capability",
                "/model",
                "serving_binding",
                "invalid model",
            )
        })?;
        let mut changes = vec![Change::set(
            "/model",
            model_json,
            Origin::IdentityBinding,
            "selected serving model",
        )];
        let mut dispositions = vec![
            Disposition {
                field: "/request".to_owned(),
                disposition: "preserved".to_owned(),
                rule: "native_source_identity".to_owned(),
                evidence: "media/native-openai/1".to_owned(),
            },
            Disposition {
                field: "/model".to_owned(),
                disposition: "bound".to_owned(),
                rule: "serving_model".to_owned(),
                evidence: "media/native-openai/1".to_owned(),
            },
        ];
        for member in effective_doc.root().members() {
            if source_doc.root().lookup(&member.name).is_some() {
                continue;
            }
            let Some(expected_val) = self.defaults.get(&member.name) else {
                return Err(error(
                    "target_capability",
                    "/defaults",
                    "absent_only_default",
                    "An outbound media field has no admitted default.",
                ));
            };
            let expected_raw = serde_json::to_string(expected_val).unwrap_or_default();
            if member.value.raw() != expected_raw {
                return Err(error(
                    "target_capability",
                    "/defaults",
                    "absent_only_default",
                    "An outbound media default value changed.",
                ));
            }
            let origin = self
                .origins
                .get(&member.name)
                .copied()
                .unwrap_or(Origin::ProviderDefault);
            changes.push(Change::set(
                pointer("", &member.name),
                member.value.raw().to_owned(),
                origin,
                "declared absent-only media default",
            ));
            dispositions.push(Disposition {
                field: pointer("", &member.name),
                disposition: "introduced".to_owned(),
                rule: origin.as_str().to_owned(),
                evidence: "media/native-openai/1".to_owned(),
            });
        }
        Ok((changes, dispositions))
    }

    pub(super) fn bind_multipart(
        &self,
        d: Descriptor,
        input: &MediaInput,
    ) -> Result<BoundMedia, OperationError> {
        if input.caller_parts.is_empty() || input.parts.len() < input.caller_parts.len() {
            return Err(error(
                "target_capability",
                "/request",
                "multipart_source",
                "The ordered caller multipart source is missing.",
            ));
        }
        let mut model_seen = false;
        let mut file_count = 0usize;
        for part in &input.parts {
            if part.name.is_empty() || (part.text.is_some() == part.blob.is_valid()) {
                return Err(error(
                    "target_capability",
                    "/request",
                    "multipart_member",
                    "A multipart member has no unambiguous text or staged blob.",
                ));
            }
            if part.name == "model" {
                if model_seen || part.text.as_deref() != Some(self.model.as_str()) {
                    return Err(error(
                        "resource_affinity",
                        "/model",
                        "serving_binding",
                        "Multipart model binding is invalid.",
                    ));
                }
                model_seen = true;
            }
            if part.blob.is_valid() {
                if part.content_type.is_empty() {
                    return Err(error(
                        "target_capability",
                        "/request",
                        "asset_media_type",
                        "Strict multipart cannot introduce a missing file Content-Type.",
                    ));
                }
                file_count += 1;
            }
        }
        if !model_seen || (self.op != "video_create" && file_count == 0) {
            return Err(error(
                "target_capability",
                "/request",
                "media_assets",
                "The multipart source is incomplete.",
            ));
        }
        let dispositions = vec![
            Disposition {
                field: "/request".to_owned(),
                disposition: "preserved".to_owned(),
                rule: "ordered_multipart_source".to_owned(),
                evidence: "media/native-openai/1".to_owned(),
            },
            Disposition {
                field: "/model".to_owned(),
                disposition: "bound".to_owned(),
                rule: "serving_model".to_owned(),
                evidence: "media/native-openai/1".to_owned(),
            },
        ];
        Ok(BoundMedia {
            receipt: self.build_receipt(&d, dispositions),
            descriptor: d,
            source: None,
            effective: None,
            parts: input.parts.clone(),
        })
    }

    pub fn json_result(
        &self,
        descriptor: Descriptor,
        source: Document,
    ) -> Result<OifResult, OperationError> {
        if source.root().kind() != Kind::Object {
            return Err(error(
                "protocol_violation",
                "/result",
                "media_result",
                "The native media result is not a JSON object.",
            ));
        }
        if matches!(
            self.op.as_str(),
            "image_generation" | "image_edit" | "image_variation"
        ) && source
            .root()
            .lookup("data")
            .is_none_or(|d| d.kind() != Kind::Array)
        {
            return Err(error(
                "protocol_violation",
                "/result/data",
                "image_set",
                "The image result has no image set.",
            ));
        }
        Ok(OifResult::new(descriptor, source, Outcome::Complete)?)
    }

    pub fn event(
        &self,
        descriptor: Descriptor,
        data: &str,
        event_name: &str,
        sequence: u64,
    ) -> Result<Event, OperationError> {
        let doc = parse_json(
            data.as_bytes(),
            Limits {
                max_bytes: MAX_DOCUMENT_BYTES,
                ..Limits::default()
            },
        )
        .map_err(|_| {
            error(
                "protocol_violation",
                "/event",
                "media_event",
                "The native media event is malformed or ambiguous.",
            )
        })?;
        let kind = doc
            .root()
            .lookup("type")
            .and_then(|v| v.text())
            .unwrap_or_default();
        if kind.is_empty() || (!event_name.is_empty() && event_name != kind) {
            return Err(error(
                "protocol_violation",
                "/event/type",
                "media_event",
                "The native media event type is inconsistent.",
            ));
        }
        Ok(Event::new(descriptor, doc, kind, sequence)?)
    }
}

fn parse_media_json(raw: &[u8]) -> Result<Document, OperationError> {
    parse_json(
        raw,
        Limits {
            max_bytes: MAX_DOCUMENT_BYTES,
            ..Limits::default()
        },
    )
    .map_err(|_| {
        error(
            "target_capability",
            "/request",
            "unambiguous_media_json",
            "The native media JSON is malformed or ambiguous.",
        )
    })
}

fn verify_json_models(
    source_doc: &Document,
    effective_doc: &Document,
    route: &str,
    serving_model: &str,
) -> Result<(), OperationError> {
    if source_doc.root().kind() != Kind::Object || effective_doc.root().kind() != Kind::Object {
        return Err(error(
            "target_capability",
            "/request",
            "unambiguous_media_json",
            "The native media JSON must be an object.",
        ));
    }
    if source_doc
        .root()
        .lookup("model")
        .and_then(|v| v.text())
        .as_deref()
        != Some(route)
    {
        return Err(error(
            "resource_affinity",
            "/model",
            "route_identity",
            "The media model must name the selected route.",
        ));
    }
    if effective_doc
        .root()
        .lookup("model")
        .and_then(|v| v.text())
        .as_deref()
        != Some(serving_model)
    {
        return Err(error(
            "resource_affinity",
            "/model",
            "serving_binding",
            "The outbound model differs from the selected serving model.",
        ));
    }
    Ok(())
}
