use std::collections::BTreeMap;

use http::Method;
use olp_domain::oif::{
    Disposition, Incompatibility, Limits, Obligations, OifResult, Outcome, Prepared, Receipt,
    apply, parse_json,
};
use olp_protocols::operations::value::{error, violation};
use olp_protocols::operations::{
    Dialect, Mapping, OperationError, OperationView, Transport, valid_label,
};

use super::unary::{MAX_BODY_BYTES, UnaryPlan, UnaryResult, UnaryTemplate};
use crate::config::ConnectorConfig;

impl UnaryPlan<'_> {
    pub fn prepared(&self) -> &Prepared {
        &self.prepared
    }

    pub fn body(&self) -> &[u8] {
        self.prepared.document().bytes()
    }

    pub fn config(&self) -> &ConnectorConfig {
        &self.config
    }

    pub fn receipt(&self) -> &Receipt {
        &self.receipt
    }

    pub const fn estimate(&self) -> i64 {
        self.estimate
    }

    pub fn transport(&self) -> Transport {
        self.template.codec.transport_kind()
    }

    pub fn method(&self) -> Method {
        if self.transport() == Transport::GetQuery {
            Method::GET
        } else {
            Method::POST
        }
    }

    pub fn wire_body(&self) -> &[u8] {
        match self.transport() {
            Transport::GetQuery => &[],
            Transport::Poll202 => &self.wire_body,
            Transport::Json => self.body(),
        }
    }

    pub fn request_url(&self) -> Result<String, String> {
        let base = self
            .config
            .operation_url(&self.template.codec, &self.template.config.model)?;
        if self.query.is_empty() {
            return Ok(base);
        }
        let encoded: String = url::form_urlencoded::Serializer::new(String::new())
            .extend_pairs(self.query.iter())
            .finish();
        Ok(format!("{base}?{encoded}"))
    }

    pub fn decode_result(&self, body: &[u8]) -> Result<UnaryResult, OperationError> {
        let doc = parse_json(
            body,
            Limits {
                max_bytes: MAX_BODY_BYTES,
                ..Limits::default()
            },
        )
        .map_err(|_| {
            violation(
                "/result",
                "Native result is malformed or exceeds its declared bounds.",
            )
        })?;
        let envelope = OifResult::new(
            self.prepared.descriptor().clone(),
            doc.clone(),
            Outcome::Complete,
        )?;
        let view = (self.template.codec.result)(&self.effective, &envelope)?;
        let usage = self.template.codec.usage.as_ref().and_then(|f| f(&view));
        let output = if let Some(m) = &self.mapping {
            (m.project)(&self.source, &envelope, &view, &self.route)?
        } else if let Some(bind_res) = &self.template.codec.bind_result_model {
            let changes = bind_res(&doc, &self.route)?;
            apply(&doc, &changes)?
        } else {
            doc
        };
        Ok(UnaryResult {
            envelope,
            view,
            body: output.bytes().to_vec(),
            usage,
        })
    }
}

pub(super) fn build_receipt(
    template: &UnaryTemplate,
    class: &str,
    source_dialect: String,
    mapping: Option<&Mapping>,
    dispositions: Vec<Disposition>,
) -> Receipt {
    let mut evidence = vec![template.codec.evidence.clone()];
    if let Some(m) = mapping {
        evidence.push(m.evidence.clone());
    }
    Receipt {
        class: class.to_owned(),
        operation: template.codec.operation.id.clone(),
        source_dialect,
        target_dialect: template.codec.identity.id.clone(),
        profile_id: template.profile.id.clone(),
        profile_revision: template.profile.revision.clone(),
        serving: template.serving.clone(),
        dispositions,
        evidence,
        obligations: Obligations {
            delivery: "unary".to_owned(),
            lifetime: "request".to_owned(),
            submission: "immediate".to_owned(),
            continuation: "none".to_owned(),
            retry: "before_dispatch_or_definitive_rejection".to_owned(),
            effects: vec!["inference".to_owned()],
            max_body_bytes: MAX_BODY_BYTES,
            reject_ambiguous_failover: true,
            guard_results: true,
            ..Obligations::default()
        },
    }
}

pub(super) fn estimate_tokens(
    source_codec: &Dialect,
    source_view: &OperationView,
    target_codec: &Dialect,
    target_view: &OperationView,
) -> i64 {
    let source_est = source_codec.estimate.as_ref().map_or(0, |f| f(source_view));
    let target_est = target_codec.estimate.as_ref().map_or(0, |f| f(target_view));
    source_est.max(target_est)
}

pub(super) fn check_required_client(
    codec: &Dialect,
    view: &OperationView,
    client_contract: &str,
) -> Result<(), OperationError> {
    if let Some(req_fn) = &codec.required_client {
        let required = req_fn(view);
        if !required.is_empty() && client_contract != required {
            return Err(error(
                "state_carrier",
                "/client_contract",
                "raw_vector_storage",
                "This native vector storage requires the explicit versioned raw-storage client contract.",
            ));
        }
    }
    Ok(())
}

pub(super) fn validate_query(query: &BTreeMap<String, String>) -> Result<(), OperationError> {
    if query.is_empty() || query.len() > 32 {
        return Err(OperationError::Incompatibility(Incompatibility::new(
            "target_capability",
            "/transport",
            "bounded_query",
            "The lowered query parameters exceed their declared bounds.",
        )));
    }
    for (k, v) in query {
        if !valid_label(k) || v.len() > 2048 {
            return Err(error(
                "target_capability",
                "/transport",
                "bounded_query",
                "The lowered query parameters exceed their declared bounds.",
            ));
        }
    }
    Ok(())
}
