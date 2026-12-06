use olp_connectors::{ConnectorConfig, ConnectorKind, Profile};
use olp_domain::oif::{
    self, Change, Descriptor, Disposition, Execution, Identity, Obligations, OifDocument, Origin,
    Receipt, Request as OifRequest, Resource, ServingIdentity,
};
use olp_protocols::wire::batch_endpoint;

use crate::error::RoutingError;

#[derive(Debug, Clone)]
pub struct DurableTemplate {
    pub(crate) provider: ConnectorConfig,
    pub(crate) profile: Profile,
    pub(crate) model: String,
    pub(crate) serving: ServingIdentity,
}

#[derive(Debug, Clone)]
pub struct BoundDurableBatch {
    pub source: OifRequest,
    pub effective: OifRequest,
    pub receipt: Receipt,
}

impl DurableTemplate {
    pub fn model(&self) -> &str {
        &self.model
    }

    pub fn serving(&self) -> &ServingIdentity {
        &self.serving
    }

    pub fn bind_batch(
        &self,
        source: OifDocument,
        route: &str,
        local_file: &str,
        upstream_file: &str,
    ) -> Result<BoundDurableBatch, RoutingError> {
        self.validate_batch_source(&source, local_file)?;
        let descriptor = self.batch_descriptor(local_file);
        let original = OifRequest::new(descriptor.clone(), source)
            .map_err(|e| RoutingError::invalid(e.to_string()))?;
        let changes = self.batch_changes(&original, route, upstream_file)?;
        let effective = original
            .with_changes(&changes)
            .map_err(|e| RoutingError::invalid(e.to_string()))?;
        let receipt = self.batch_receipt(descriptor, &changes);
        Ok(BoundDurableBatch {
            source: original,
            effective,
            receipt,
        })
    }

    fn validate_batch_source(
        &self,
        source: &OifDocument,
        local_file: &str,
    ) -> Result<(), RoutingError> {
        let root = source.root();
        if root.kind() != oif::Kind::Object {
            return Err(RoutingError::Incompatibility(
                "A batch request must be one JSON object.".to_owned(),
            ));
        }
        for field in [
            "id",
            "output_file_id",
            "error_file_id",
            "status",
            "request_counts",
        ] {
            if root.lookup(field).is_some() {
                return Err(RoutingError::Incompatibility(
                    "The batch request supplies a provider-owned result field.".to_owned(),
                ));
            }
        }
        if root
            .lookup("input_file_id")
            .and_then(|v| v.text())
            .as_deref()
            != Some(local_file)
        {
            return Err(RoutingError::Incompatibility(
                "The batch input must name the authorized uploaded file.".to_owned(),
            ));
        }
        let path_text = root.lookup("endpoint").and_then(|v| v.text());
        let Some(path) = path_text.as_deref() else {
            return Err(RoutingError::Incompatibility(
                "This batch endpoint has no qualified strict item contract.".to_owned(),
            ));
        };
        let classification_path = if self.provider.kind == ConnectorKind::AzureOpenAi {
            batch_endpoint(path)
        } else {
            path
        };
        if !matches!(
            classification_path,
            "/v1/chat/completions" | "/v1/responses" | "/v1/embeddings"
        ) {
            return Err(RoutingError::Incompatibility(
                "This batch endpoint has no qualified strict item contract.".to_owned(),
            ));
        }
        if root
            .lookup("completion_window")
            .and_then(|v| v.text())
            .as_deref()
            != Some("24h")
        {
            return Err(RoutingError::Incompatibility(
                "Strict batch requires the qualified 24h completion window.".to_owned(),
            ));
        }
        Ok(())
    }

    fn batch_descriptor(&self, local_file: &str) -> Descriptor {
        Descriptor {
            operation: Identity::new("batch", "1"),
            dialect: Identity::new("openai-batch", &self.profile.dialect_revision),
            profile: Identity::new(&self.profile.id, &self.profile.revision),
            client: Identity::new("openai-batch", "1"),
            execution: Execution {
                delivery: "unary".to_owned(),
                lifetime: "durable".to_owned(),
                submission: "batch".to_owned(),
                effects: vec!["inference".to_owned(), "resource_mutation".to_owned()],
            },
            resources: vec![Resource {
                id: local_file.to_owned(),
                kind: "file".to_owned(),
                relation: "batch_input".to_owned(),
            }],
        }
    }

    fn batch_changes(
        &self,
        original: &OifRequest,
        route: &str,
        upstream_file: &str,
    ) -> Result<Vec<Change>, RoutingError> {
        let mut changes = vec![Change::set(
            "/input_file_id",
            serde_json::to_string(upstream_file).unwrap_or_default(),
            Origin::ResourceBinding,
            "owner-scoped uploaded file",
        )];
        if let Some(model_val) = original.document().root().lookup("model") {
            let Some(text) = model_val.text() else {
                return Err(RoutingError::Incompatibility(
                    "The batch model differs from the selected provider binding.".to_owned(),
                ));
            };
            if text.as_str() != route && text != self.model {
                return Err(RoutingError::Incompatibility(
                    "The batch model differs from the selected provider binding.".to_owned(),
                ));
            }
            if text != self.model {
                changes.push(Change::set(
                    "/model",
                    serde_json::to_string(&self.model).unwrap_or_default(),
                    Origin::IdentityBinding,
                    "selected provider model",
                ));
            }
        } else if self.provider.kind == ConnectorKind::AzureOpenAi {
            changes.push(Change::set(
                "/model",
                serde_json::to_string(&self.model).unwrap_or_default(),
                Origin::IdentityBinding,
                "selected Azure deployment",
            ));
        }
        Ok(changes)
    }

    fn batch_receipt(&self, descriptor: Descriptor, changes: &[Change]) -> Receipt {
        let dispositions = changes
            .iter()
            .map(|c| Disposition {
                field: c.pointer.clone(),
                disposition: "bound".to_owned(),
                rule: c.reason.clone(),
                evidence: "durable/native-openai/1".to_owned(),
            })
            .collect();
        Receipt {
            class: "native_identity".to_owned(),
            operation: "batch".to_owned(),
            source_dialect: descriptor.dialect.id.clone(),
            target_dialect: descriptor.dialect.id,
            profile_id: self.profile.id.clone(),
            profile_revision: self.profile.revision.clone(),
            serving: self.serving.clone(),
            dispositions,
            evidence: vec![
                "durable/native-openai/1".to_owned(),
                self.profile.documentation.clone(),
            ],
            obligations: Obligations {
                delivery: "unary".to_owned(),
                lifetime: "durable".to_owned(),
                submission: "batch".to_owned(),
                continuation: "owner_scoped_resource".to_owned(),
                effects: vec!["inference".to_owned(), "resource_mutation".to_owned()],
                retry: "no_retry_after_outcome_unknown".to_owned(),
                max_body_bytes: 4 << 20,
                max_event_bytes: 0,
                max_continuation_bytes: 4 << 20,
                actionability: String::new(),
                reject_ambiguous_failover: true,
                guard_results: true,
            },
        }
    }
}
