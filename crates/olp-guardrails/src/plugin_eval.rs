use std::collections::BTreeSet;

use olp_domain::guardrail::Phase;
use olp_platform::egress::validate_connection_secret;
use olp_plugins::{GuardrailPin, GuardrailRequest, GuardrailSegment, PluginHost};
use serde::Deserialize;

use crate::registry::Registry;
use crate::spec::{PluginSpec, parse_revision};
use crate::types::{Evaluation, GuardrailError, Revision};
use crate::vendor::Credential;
use crate::verdict::{Redaction, Verdict, WireVerdict, decode_config};

#[derive(Debug, Clone, Default, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct ExternalCredential {
    #[serde(default)]
    pub(crate) api_key: String,
    #[serde(default)]
    pub(crate) client_id: String,
    #[serde(default)]
    pub(crate) client_secret: String,
    #[serde(default)]
    pub(crate) access_key_id: String,
    #[serde(default)]
    pub(crate) secret_access_key: String,
    #[serde(default)]
    pub(crate) session_token: String,
    #[serde(default)]
    pub(crate) signing_key: String,
}

impl ExternalCredential {
    pub(crate) fn into_vendor_credential(self) -> (Credential, String) {
        let signing = self.signing_key;
        let cred = Credential {
            api_key: self.api_key,
            client_id: self.client_id,
            client_secret: self.client_secret,
            access_key_id: self.access_key_id,
            secret_access_key: self.secret_access_key,
            session_token: self.session_token,
        };
        (cred, signing)
    }
}

pub fn validate_credential(secret: &[u8]) -> Result<(), GuardrailError> {
    if !secret.is_empty() && secret.len() <= (256 << 10) {
        if let Ok(cred) = decode_config::<ExternalCredential>(secret)
            && (!cred.api_key.is_empty()
                || cred.signing_key.len() >= 32
                || (!cred.access_key_id.is_empty() && !cred.secret_access_key.is_empty())
                || (!cred.client_id.is_empty() && !cred.client_secret.is_empty()))
        {
            return Ok(());
        }
        if validate_connection_secret(secret).is_ok() {
            return Ok(());
        }
    }
    Err(GuardrailError::invalid_config(
        "supply a bounded guardrail credential object",
    ))
}

pub async fn evaluate_plugin(
    host: &PluginHost,
    revision: &Revision,
    spec: &PluginSpec,
    evaluation: &Evaluation,
) -> Result<Verdict, GuardrailError> {
    let phase = match evaluation.phase {
        Phase::Input => "input",
        Phase::InputParallel => "input_parallel",
        Phase::Output => "output",
        Phase::OutputStream => "output_stream",
    };
    let request = GuardrailRequest {
        guardrail: revision.name.clone(),
        phase: phase.to_owned(),
        request_id: evaluation.request_id.clone(),
        route: evaluation.route.clone(),
        segments: evaluation
            .segments
            .iter()
            .map(|s| GuardrailSegment {
                id: s.id.clone(),
                role: s.role.as_str().to_owned(),
                text: s.text.clone(),
                kind: s.kind.as_str().to_owned(),
                tool_name: s.tool_name.clone(),
                untrusted: s.untrusted,
            })
            .collect(),
    };
    let verdict = host
        .guardrail(&spec.plugin_version, &request)
        .await
        .map_err(|_| GuardrailError::EvaluationFailed)?;
    let wire = WireVerdict {
        action: verdict.action,
        categories: verdict.categories,
        redactions: verdict
            .redactions
            .into_iter()
            .map(|r| Redaction {
                segment: r.segment,
                start: r.start,
                end: r.end,
                replacement: r.replacement,
            })
            .collect(),
    };
    wire.into_verdict()
}

pub async fn pin_registry_plugins(
    host: &PluginHost,
    registry: &Registry,
) -> Result<Vec<GuardrailPin>, GuardrailError> {
    let mut digests = BTreeSet::new();
    for def in registry.definitions.values() {
        let spec = parse_revision(def)?;
        if let Some(plugin) = spec.as_plugin() {
            digests.insert(plugin.plugin_version.clone());
        }
    }
    let mut pins = Vec::with_capacity(digests.len());
    for digest in digests {
        let pin = host
            .pin_guardrail(&digest)
            .await
            .map_err(|_| GuardrailError::EvaluationFailed)?;
        pins.push(pin);
    }
    Ok(pins)
}
