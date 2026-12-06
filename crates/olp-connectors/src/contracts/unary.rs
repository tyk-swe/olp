use std::collections::BTreeMap;

use http::HeaderMap;
use olp_domain::oif::{
    Change, Descriptor, Disposition, Document, Execution, Identity, Kind, Limits, OifResult,
    Origin, Prepared, Receipt, Request, ServingIdentity, parse_json, pointer, prepare_destination,
};
use olp_protocols::operations::value::{error, invalid, member};
use olp_protocols::operations::{
    Dialect, Mapping, OperationError, OperationView, RAW_VECTOR_CLIENT, TransportShape, Usage,
    registry,
};

use super::unary_plan::{build_receipt, check_required_client, estimate_tokens, validate_query};
use crate::config::{ConnectorConfig, DefaultProvenance};
use crate::contracts::{SemanticBinding, bind_semantic};
use crate::profile::Profile;

pub(super) const MAX_BODY_BYTES: usize = 64 << 20;

#[derive(Debug, Clone)]
pub struct UnaryConfig {
    pub provider: ConnectorConfig,
    pub provider_id: String,
    pub revision_id: String,
    pub model: String,
    pub operation: String,
    pub allow_provider_fetched_documents: bool,
}

#[derive(Debug, Clone, Default)]
pub struct UnaryContext {
    pub headers: HeaderMap,
    pub query: BTreeMap<String, String>,
    pub route: String,
    pub client_contract: String,
}

pub struct UnaryTemplate {
    pub(super) config: UnaryConfig,
    pub(super) profile: Profile,
    pub(super) codec: Dialect,
    defaults: BTreeMap<String, serde_json::Value>,
    origins: Vec<DefaultProvenance>,
    pub(super) serving: ServingIdentity,
}

struct LoweredSource {
    document: Document,
    mapping: Option<Mapping>,
    class: &'static str,
    provenance: Vec<olp_domain::oif::Provenance>,
}

pub struct UnaryPlan<'a> {
    pub(super) template: &'a UnaryTemplate,
    pub(super) config: ConnectorConfig,
    pub(super) source: Request,
    pub(super) effective: Request,
    pub(super) prepared: Prepared,
    pub(super) receipt: Receipt,
    pub(super) mapping: Option<Mapping>,
    pub(super) route: String,
    pub(super) estimate: i64,
    pub(super) query: BTreeMap<String, String>,
    pub(super) wire_body: Vec<u8>,
}

pub struct UnaryResult {
    pub envelope: OifResult,
    pub view: OperationView,
    pub body: Vec<u8>,
    pub usage: Option<Usage>,
}

impl UnaryTemplate {
    pub fn compile(config: UnaryConfig) -> Result<Self, OperationError> {
        let profile = config.provider.validate_profile().map_err(|_| {
            error(
                "target_capability",
                "/profile",
                "explicit_profile",
                "A registered versioned operation profile is required.",
            )
        })?;
        let dialect_id = profile.operation_dialect(&config.operation);
        let Some(codec) = registry::lookup(&dialect_id) else {
            return Err(error(
                "target_capability",
                "/operation",
                "operation_contract",
                "The profile has no registered unary operation contract.",
            ));
        };
        if !profile.serves_operation(&config.operation) || codec.operation.id != config.operation {
            return Err(error(
                "target_capability",
                "/operation",
                "operation_contract",
                "The profile has no registered unary operation contract.",
            ));
        }
        let upstream_model = config.provider.model(&config.model);
        if !config.provider.valid_model(&upstream_model) {
            return Err(error(
                "resource_affinity",
                "/model",
                "serving_binding",
                "The configured serving model is invalid.",
            ));
        }
        let (defaults, origins) = config
            .provider
            .defaults_for(&config.operation, &config.model)
            .map_err(|_| {
                error(
                    "target_capability",
                    "/defaults",
                    "native_defaults",
                    "The operation defaults are invalid.",
                )
            })?;
        let serving = config.provider.serving_identity(
            &config.provider_id,
            &config.revision_id,
            &config.model,
        );
        Ok(Self {
            config,
            profile,
            codec,
            defaults,
            origins,
            serving,
        })
    }

    pub fn parse_request(
        dialect: &str,
        body: &[u8],
        max_bytes: usize,
    ) -> Result<Request, OperationError> {
        let Some(d) = registry::lookup(dialect) else {
            return Err(error(
                "target_capability",
                "/dialect",
                "registered_dialect",
                "The native dialect is not registered.",
            ));
        };
        let trimmed = body.trim_ascii_start();
        if trimmed.first() != Some(&0x7B) {
            return Err(invalid(
                "request",
                "The native request must be one JSON object.",
            ));
        }
        let doc = parse_json(
            body,
            Limits {
                max_bytes,
                ..Limits::default()
            },
        )
        .map_err(|err| invalid("request", err.to_string()))?;
        let descriptor = Descriptor {
            operation: d.operation,
            dialect: d.identity,
            profile: Identity::default(),
            client: Identity::default(),
            execution: Execution {
                delivery: "unary".to_owned(),
                lifetime: "request".to_owned(),
                submission: "immediate".to_owned(),
                effects: vec!["inference".to_owned()],
            },
            resources: Vec::new(),
        };
        Request::new(descriptor, doc).map_err(OperationError::Oif)
    }

    pub fn bind(
        &self,
        source: Request,
        ctx: &UnaryContext,
    ) -> Result<UnaryPlan<'_>, OperationError> {
        if !ctx.client_contract.is_empty() && ctx.client_contract != RAW_VECTOR_CLIENT {
            return Err(error(
                "state_carrier",
                "/client_contract",
                "registered_client_contract",
                "The requested client contract is not registered.",
            ));
        }
        let (source_codec, source_view) = self.validate_source(&source, ctx)?;
        let (config, semantic_dispositions) = bind_semantic(&SemanticBinding {
            provider: &self.config.provider,
            profile: &self.profile,
            headers: &ctx.headers,
            query: &ctx.query,
            native: source_codec.identity == self.codec.identity,
            evidence: &self.codec.evidence,
        })?;

        let lowered = self.lower_source(&source, &source_codec, &source_view)?;
        let document = lowered.document;
        let mapping = lowered.mapping;
        let class = lowered.class;
        let map_prov = lowered.provenance;

        let mut descriptor = source.descriptor().clone();
        descriptor.dialect = self.codec.identity.clone();
        descriptor.profile = Identity::new(&self.profile.id, &self.profile.revision);

        let (effective, mut dispositions) =
            self.effective_request(descriptor.clone(), &document)?;
        if let Some(m) = &mapping
            && let Some(validate_eff) = &m.validate_effective
        {
            validate_eff(&source, &effective)?;
        }
        let view = (self.codec.request)(&effective)?;
        self.check_document_policies(&effective)?;
        let (query, wire_body) = self.operation_wire(&effective, &view)?;
        check_required_client(&source_codec, &source_view, &ctx.client_contract)?;
        check_required_client(&self.codec, &view, &ctx.client_contract)?;

        let (origin, reason) = match &mapping {
            Some(m) => (Origin::QualifiedMapping, m.evidence.as_str()),
            None => (
                Origin::IdentityBinding,
                "registered native model binding and omission defaults",
            ),
        };
        let prepared = prepare_destination(
            &source,
            descriptor,
            effective.document().clone(),
            origin,
            reason,
        )?
        .with_provenance(effective.provenance())
        .with_provenance(&map_prov);

        dispositions.extend(semantic_dispositions);
        let receipt = build_receipt(
            self,
            class,
            source_codec.identity.id.clone(),
            mapping.as_ref(),
            dispositions,
        );
        let estimate = estimate_tokens(&source_codec, &source_view, &self.codec, &view);

        Ok(UnaryPlan {
            template: self,
            config,
            source,
            effective,
            prepared,
            receipt,
            mapping,
            route: ctx.route.clone(),
            estimate,
            query,
            wire_body,
        })
    }

    fn lower_source(
        &self,
        source: &Request,
        source_codec: &Dialect,
        source_view: &OperationView,
    ) -> Result<LoweredSource, OperationError> {
        if source_codec.identity == self.codec.identity {
            return Ok(LoweredSource {
                document: source.document().clone(),
                mapping: None,
                class: "native_identity",
                provenance: Vec::new(),
            });
        }
        let Some(m) = registry::catalog().mapping(&source_codec.identity, &self.codec.identity)
        else {
            return Err(error(
                "target_capability",
                "/dialect",
                "qualified_mapping",
                "No complete qualified mapping links these operation dialects.",
            ));
        };
        let (document, provenance) = (m.lower)(source, source_view)?;
        Ok(LoweredSource {
            document,
            mapping: Some(m),
            class: "qualified_interaction",
            provenance,
        })
    }

    fn validate_source(
        &self,
        source: &Request,
        ctx: &UnaryContext,
    ) -> Result<(Dialect, OperationView), OperationError> {
        let Some(source_codec) = registry::lookup(&source.descriptor().dialect.id) else {
            return Err(error(
                "target_capability",
                "/operation",
                "matching_operation",
                "Source and target operation contracts differ.",
            ));
        };
        if source_codec.identity != source.descriptor().dialect
            || source.descriptor().operation != self.codec.operation
        {
            return Err(error(
                "target_capability",
                "/operation",
                "matching_operation",
                "Source and target operation contracts differ.",
            ));
        }
        if !source.provenance().is_empty() {
            return Err(error(
                "policy_conflict",
                "/request",
                "source_identity",
                "Strict operations require the original caller source.",
            ));
        }
        if let Some(val_route) = &source_codec.validate_route {
            val_route(source, &ctx.route)?;
        }
        let view = (source_codec.request)(source)?;
        let model = member(&source.document().root(), "model");
        if model.kind() != Kind::Absent {
            let Some(text) = model.text() else {
                return Err(error(
                    "resource_affinity",
                    "/model",
                    "route_identity",
                    "The native model must agree with the selected route.",
                ));
            };
            if text.strip_prefix("models/").unwrap_or(&text)
                != ctx.route.strip_prefix("models/").unwrap_or(&ctx.route)
            {
                return Err(error(
                    "resource_affinity",
                    "/model",
                    "route_identity",
                    "The native model must agree with the selected route.",
                ));
            }
        }
        Ok((source_codec, view))
    }

    fn effective_request(
        &self,
        descriptor: Descriptor,
        document: &Document,
    ) -> Result<(Request, Vec<Disposition>), OperationError> {
        let mut effective = Request::new(descriptor, document.clone())?;
        let mut changes = Vec::new();
        let mut dispositions = vec![Disposition {
            field: "/request".to_owned(),
            disposition: "preserved".to_owned(),
            rule: "native_source_identity".to_owned(),
            evidence: self.codec.evidence.clone(),
        }];
        for (name, val) in &self.defaults {
            if document.root().lookup(name).is_some() {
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
            let encoded = serde_json::to_string(val)
                .map_err(|_| invalid("/defaults", "invalid default json"))?;
            changes.push(Change::set(
                ptr.clone(),
                encoded,
                origin,
                "declared absent-only operation default",
            ));
            dispositions.push(Disposition {
                field: ptr,
                disposition: "introduced".to_owned(),
                rule: rule.to_owned(),
                evidence: self.codec.evidence.clone(),
            });
        }
        if !changes.is_empty() {
            effective = effective.with_changes(&changes)?;
        }
        if let Some(bind_model) = &self.codec.bind_model {
            let bound = bind_model(effective.document(), &self.serving.model)?;
            for ch in &bound {
                if ch.origin != Origin::IdentityBinding || ch.remove {
                    return Err(error(
                        "target_capability",
                        "/model",
                        "identity_binding",
                        "The registered model overlay is invalid.",
                    ));
                }
            }
            effective = effective.with_changes(&bound)?;
        }
        Ok((effective, dispositions))
    }

    fn check_document_policies(&self, effective: &Request) -> Result<(), OperationError> {
        if let Some(loc_fn) = &self.codec.document_location
            && let Some(location) = loc_fn(effective)
            && !self.config.provider.allows_document_uri(&location)
        {
            return Err(error(
                "storage_scope",
                "/document",
                "document_location_prefix",
                "The document location is outside the connection's configured document URI prefixes.",
            ));
        }
        if let Some(fetched_fn) = &self.codec.fetched_document
            && fetched_fn(effective)
            && !self.config.allow_provider_fetched_documents
        {
            return Err(error(
                "content_egress",
                "/document",
                "provider_fetched_documents",
                "This route does not allow the provider to fetch document URLs.",
            ));
        }
        Ok(())
    }

    fn operation_wire(
        &self,
        effective: &Request,
        view: &OperationView,
    ) -> Result<(BTreeMap<String, String>, Vec<u8>), OperationError> {
        match &self.codec.transport {
            TransportShape::Json => Ok((BTreeMap::new(), Vec::new())),
            TransportShape::GetQuery { query } => {
                let q = query(effective)?;
                validate_query(&q)?;
                Ok((q, Vec::new()))
            }
            TransportShape::Poll202 { wire, .. } => {
                let w = wire(view)?;
                if w.body.is_empty() {
                    return Err(error(
                        "fidelity_protocol_violation",
                        "/transport",
                        "poll_submit_body",
                        "A polling transport submits a body.",
                    ));
                }
                Ok((w.query, w.body))
            }
        }
    }
}
