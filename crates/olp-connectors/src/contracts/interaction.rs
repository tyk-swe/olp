use std::collections::BTreeMap;

use http::HeaderMap;
use olp_domain::oif::{
    Change, Descriptor, Disposition, Document, Execution, Identity, Incompatibility, Kind, Limits,
    Obligations, Origin, Prepared, Receipt, Request, ServingIdentity, parse_json, pointer,
    prepare_destination,
};
use olp_protocols::wire::WireFormat;

use crate::config::{ConnectorConfig, DefaultProvenance};
use crate::contracts::{SemanticBinding, bind_semantic};
use crate::profile::Profile;

pub const NATIVE_IDENTITY: &str = "native_identity";
pub const QUALIFIED_INTERACTION: &str = "qualified_interaction";
const EVIDENCE_NATIVE: &str = "codec-fixture/native-source-conservation/v1";

#[derive(Debug, Clone)]
pub struct InteractionConfig {
    pub provider: ConnectorConfig,
    pub provider_id: String,
    pub revision_id: String,
    pub model: String,
    pub max_body_bytes: usize,
    pub max_event_bytes: usize,
}

#[derive(Debug, Clone, Default)]
pub struct InteractionContext {
    pub headers: HeaderMap,
    pub query: BTreeMap<String, String>,
    pub allow_provider_state: bool,
    pub required_serving: Option<ServingIdentity>,
    pub route: String,
    pub stream: bool,
}

pub struct InteractionTemplate {
    config: InteractionConfig,
    profile: Profile,
    wire: WireFormat,
    defaults: BTreeMap<String, serde_json::Value>,
    origins: Vec<DefaultProvenance>,
    serving: ServingIdentity,
}

pub struct InteractionPlan {
    pub config: ConnectorConfig,
    pub prepared: Prepared,
    pub wire: WireFormat,
    pub stream: bool,
    pub route: String,
    pub receipt: Receipt,
}

impl InteractionTemplate {
    pub fn compile(mut config: InteractionConfig) -> Result<Self, Incompatibility> {
        if config.provider.profile_id.is_empty() {
            return Err(Incompatibility::new(
                "target_capability",
                "/profile",
                "explicit_profile",
                "Strict execution requires an explicit versioned provider profile.",
            ));
        }
        let profile = config.provider.validate_profile().map_err(|_| {
            Incompatibility::new(
                "target_capability",
                "/profile",
                "profile_configuration",
                "The provider profile composition or defaults are incompatible.",
            )
        })?;
        let upstream_model = config.provider.model(&config.model);
        if !config.provider.valid_model(&upstream_model) {
            return Err(Incompatibility::new(
                "resource_affinity",
                "/model",
                "serving_binding",
                "The configured serving model is invalid.",
            ));
        }
        if !profile.strict {
            return Err(Incompatibility::new(
                "target_capability",
                "/profile",
                "strict_profile",
                "This provider profile changes more than authorization, address and headers.",
            ));
        }
        if !profile.serves_operation("generation") {
            return Err(Incompatibility::new(
                "target_capability",
                "/operation",
                "operation_contract",
                "This profile has no strict generation contract.",
            ));
        }
        let wire = config
            .provider
            .target_family(WireFormat::Chat)
            .map_err(|_| {
                Incompatibility::new(
                    "target_capability",
                    "/profile",
                    "generation_dialect",
                    "The profile has no implemented generation dialect.",
                )
            })?;
        let (defaults, origins) = config
            .provider
            .defaults_for("generation", &config.model)
            .map_err(|_| {
                Incompatibility::new(
                    "target_capability",
                    "/defaults",
                    "default_collision",
                    "Configured native defaults collide or lack an operation schema.",
                )
            })?;
        if config.max_body_bytes == 0 {
            config.max_body_bytes = 64 << 20;
        }
        if config.max_event_bytes == 0 {
            config.max_event_bytes = 8 << 20;
        }
        if config.max_body_bytes > (64 << 20) || config.max_event_bytes > (64 << 20) {
            return Err(Incompatibility::new(
                "target_capability",
                "/limits",
                "bounded_buffering",
                "Strict body and event limits must be positive and bounded.",
            ));
        }
        let serving = config.provider.serving_identity(
            &config.provider_id,
            &config.revision_id,
            &config.model,
        );
        Ok(Self {
            config,
            profile,
            wire,
            defaults,
            origins,
            serving,
        })
    }

    pub const fn wire(&self) -> WireFormat {
        self.wire
    }

    pub fn serving(&self) -> &ServingIdentity {
        &self.serving
    }

    pub fn bind_native(
        &self,
        source_body: &[u8],
        ctx: &InteractionContext,
    ) -> Result<InteractionPlan, Incompatibility> {
        if let Some(required) = &ctx.required_serving
            && required != &self.serving
        {
            return Err(Incompatibility::new(
                "resource_affinity",
                "/serving",
                "continuation_serving",
                "Continuation requires the original serving identity.",
            ));
        }
        let doc = parse_native_object(source_body, self.config.max_body_bytes)?;
        if !ctx.allow_provider_state && has_provider_state(&doc, self.wire) {
            return Err(Incompatibility::new(
                "provider_state_forbidden",
                "/request",
                "stateless_execution",
                "Provider-side retention or state is forbidden on this route.",
            ));
        }
        let (config, semantic_dispositions) = bind_semantic(&SemanticBinding {
            provider: &self.config.provider,
            profile: &self.profile,
            headers: &ctx.headers,
            query: &ctx.query,
            native: true,
            evidence: EVIDENCE_NATIVE,
        })?;
        let descriptor = self.native_descriptor(ctx.stream);
        let source_req = Request::new(descriptor.clone(), doc.clone()).map_err(|_| {
            Incompatibility::new(
                "invalid_request",
                "/request",
                "oif_request",
                "Failed to build OIF request.",
            )
        })?;
        let (changes, mut dispositions) = self.build_overlays(&doc);
        let effective = if changes.is_empty() {
            source_req.clone()
        } else {
            source_req.with_changes(&changes).map_err(|_| {
                Incompatibility::new(
                    "target_capability",
                    "/defaults",
                    "apply_overlays",
                    "Failed to apply interaction overlays.",
                )
            })?
        };
        let prepared = prepare_destination(
            &source_req,
            descriptor,
            effective.document().clone(),
            Origin::IdentityBinding,
            "strict native generation binding",
        )
        .map_err(|_| {
            Incompatibility::new(
                "target_capability",
                "/request",
                "prepare_destination",
                "Failed to prepare destination document.",
            )
        })?
        .with_provenance(effective.provenance());
        dispositions.extend(semantic_dispositions);
        let receipt = self.build_receipt(ctx.stream, dispositions);
        Ok(InteractionPlan {
            config,
            prepared,
            wire: self.wire,
            stream: ctx.stream,
            route: ctx.route.clone(),
            receipt,
        })
    }

    fn native_descriptor(&self, stream: bool) -> Descriptor {
        Descriptor {
            operation: Identity::new("generation", "1"),
            dialect: Identity::new(self.wire.dialect(), "wire-v1"),
            profile: Identity::new(&self.profile.id, &self.profile.revision),
            client: Identity::default(),
            execution: Execution {
                delivery: if stream { "incremental" } else { "unary" }.to_owned(),
                lifetime: "request".to_owned(),
                submission: "immediate".to_owned(),
                effects: vec!["inference".to_owned()],
            },
            resources: Vec::new(),
        }
    }

    fn build_overlays(&self, doc: &Document) -> (Vec<Change>, Vec<Disposition>) {
        let mut changes = Vec::new();
        let mut dispositions = vec![Disposition {
            field: "/request".to_owned(),
            disposition: "preserved".to_owned(),
            rule: "native_source_identity".to_owned(),
            evidence: EVIDENCE_NATIVE.to_owned(),
        }];
        if doc.root().lookup("model").is_some() {
            let bound = serde_json::to_string(&self.serving.model).unwrap_or_default();
            changes.push(Change::set(
                "/model",
                bound,
                Origin::IdentityBinding,
                "bound serving model",
            ));
            dispositions.push(Disposition {
                field: "/model".to_owned(),
                disposition: "bound".to_owned(),
                rule: "serving_model".to_owned(),
                evidence: EVIDENCE_NATIVE.to_owned(),
            });
        }
        for (name, val) in &self.defaults {
            if doc.root().lookup(name).is_some() {
                continue;
            }
            let ptr = pointer("", name);
            let rule = self
                .origins
                .iter()
                .find(|o| o.pointer == ptr)
                .map_or("provider_default", |o| o.source.as_str());
            let origin = if rule.starts_with("binding_default") {
                Origin::ModelDefault
            } else {
                Origin::ProviderDefault
            };
            let encoded = serde_json::to_string(val).unwrap_or_default();
            changes.push(Change::set(
                ptr.clone(),
                encoded,
                origin,
                "declared absent-only generation default",
            ));
            dispositions.push(Disposition {
                field: ptr,
                disposition: "introduced".to_owned(),
                rule: rule.to_owned(),
                evidence: EVIDENCE_NATIVE.to_owned(),
            });
        }
        (changes, dispositions)
    }

    fn build_receipt(&self, stream: bool, dispositions: Vec<Disposition>) -> Receipt {
        Receipt {
            class: NATIVE_IDENTITY.to_owned(),
            operation: "generation".to_owned(),
            source_dialect: self.wire.dialect().to_owned(),
            target_dialect: self.wire.dialect().to_owned(),
            profile_id: self.profile.id.clone(),
            profile_revision: self.profile.revision.clone(),
            serving: self.serving.clone(),
            dispositions,
            evidence: vec![EVIDENCE_NATIVE.to_owned()],
            obligations: Obligations {
                delivery: if stream { "incremental" } else { "unary" }.to_owned(),
                lifetime: "request".to_owned(),
                submission: "immediate".to_owned(),
                continuation: "none".to_owned(),
                retry: "before_dispatch_or_definitive_rejection".to_owned(),
                effects: vec!["inference".to_owned()],
                max_body_bytes: self.config.max_body_bytes,
                max_event_bytes: self.config.max_event_bytes,
                reject_ambiguous_failover: true,
                guard_results: true,
                ..Obligations::default()
            },
        }
    }
}

fn parse_native_object(source_body: &[u8], max_bytes: usize) -> Result<Document, Incompatibility> {
    let doc = parse_json(
        source_body,
        Limits {
            max_bytes,
            ..Limits::default()
        },
    )
    .map_err(|_| {
        Incompatibility::new(
            "invalid_json",
            "/request",
            "valid_json_object",
            "Request body must be a bounded JSON object.",
        )
    })?;
    if doc.root().kind() != Kind::Object {
        return Err(Incompatibility::new(
            "invalid_json",
            "/request",
            "valid_json_object",
            "Request body must be a JSON object.",
        ));
    }
    Ok(doc)
}

fn has_provider_state(doc: &Document, wire: WireFormat) -> bool {
    if wire != WireFormat::Responses && wire != WireFormat::Chat {
        return false;
    }
    if doc
        .root()
        .lookup("store")
        .is_some_and(|v| v.raw() == "true")
    {
        return true;
    }
    if wire == WireFormat::Responses
        && (doc
            .root()
            .lookup("background")
            .is_some_and(|v| v.raw() == "true")
            || doc
                .root()
                .lookup("previous_response_id")
                .is_some_and(|v| v.kind() == Kind::String)
            || doc
                .root()
                .lookup("conversation")
                .is_some_and(|v| v.kind() != Kind::Null && v.kind() != Kind::Absent))
    {
        return true;
    }
    false
}
