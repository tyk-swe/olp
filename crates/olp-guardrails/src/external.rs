use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use chrono::Utc;
use olp_domain::guardrail::Phase;
use olp_platform::egress::{
    ConnectionOptions, EgressClient, FingerprintConfig, Policy, ScopedTransportPool,
};
use olp_plugins::PluginHost;
use reqwest::header::{HeaderMap, HeaderName, HeaderValue};

use crate::crypto::webhook_signature;
use crate::detectors::{merge_redactions, push_unique_category};
use crate::masking::validate_verdict;
use crate::plugin_eval::{ExternalCredential, evaluate_plugin};
use crate::spec::{ExternalSpec, ModelSpec, PluginSpec};
use crate::types::{Evaluation, GuardrailError, Revision, Role, Segment, SegmentKind};
use crate::vendor::{
    Connection, Credential, Decision, VendorRequest, VendorRole, VendorSpec, post_json_raw,
};
use crate::verdict::{Redaction, Verdict, WireVerdict, decode_config, validate_segments};

pub type BoxFuture<'a, T> = Pin<Box<dyn Future<Output = T> + Send + 'a>>;

pub trait Evaluator: Send + Sync {
    fn evaluate<'a>(
        &'a self,
        revision: &'a Revision,
        spec: &'a ExternalSpec,
        evaluation: &'a Evaluation,
    ) -> BoxFuture<'a, Result<Verdict, GuardrailError>>;
}

pub struct FnEvaluator<F>(pub F);

impl<F, Fut> Evaluator for FnEvaluator<F>
where
    F: Fn(&Revision, &ExternalSpec, &Evaluation) -> Fut + Send + Sync,
    Fut: Future<Output = Result<Verdict, GuardrailError>> + Send + 'static,
{
    fn evaluate<'a>(
        &'a self,
        revision: &'a Revision,
        spec: &'a ExternalSpec,
        evaluation: &'a Evaluation,
    ) -> BoxFuture<'a, Result<Verdict, GuardrailError>> {
        Box::pin((self.0)(revision, spec, evaluation))
    }
}

pub type CredentialFn =
    Arc<dyn Fn(String) -> BoxFuture<'static, Result<Vec<u8>, GuardrailError>> + Send + Sync>;
pub type ModelFn = Arc<
    dyn Fn(Revision, ModelSpec, Evaluation) -> BoxFuture<'static, Result<Verdict, GuardrailError>>
        + Send
        + Sync,
>;
pub type PluginFn = Arc<
    dyn Fn(Revision, PluginSpec, Evaluation) -> BoxFuture<'static, Result<Verdict, GuardrailError>>
        + Send
        + Sync,
>;

#[derive(Clone, Default)]
pub struct Caller {
    pub credential: Option<CredentialFn>,
    pub model: Option<ModelFn>,
    pub plugin: Option<PluginFn>,
}

impl Caller {
    pub fn with_plugin_host(mut self, host: Arc<PluginHost>) -> Self {
        self.plugin = Some(Arc::new(move |revision, spec, evaluation| {
            let host = Arc::clone(&host);
            Box::pin(async move { evaluate_plugin(&host, &revision, &spec, &evaluation).await })
        }));
        self
    }
}

#[derive(Default)]
struct Circuit {
    failures: usize,
    until: Option<Instant>,
    probe: bool,
}

pub struct ExternalRunner {
    egress: Policy,
    pool: Option<Arc<ScopedTransportPool>>,
    breakers: Mutex<HashMap<String, Circuit>>,
}

impl ExternalRunner {
    pub fn new(egress: Policy, pool_capacity: usize) -> Result<Self, GuardrailError> {
        let pool = ScopedTransportPool::new(egress.clone(), pool_capacity)
            .map_err(|_| GuardrailError::invalid_config("invalid transport pool capacity"))?;
        Ok(Self {
            egress,
            pool: Some(Arc::new(pool)),
            breakers: Mutex::new(HashMap::new()),
        })
    }

    pub fn without_http() -> Self {
        Self {
            egress: Policy::default(),
            pool: None,
            breakers: Mutex::new(HashMap::new()),
        }
    }

    pub fn for_caller(self: &Arc<Self>, caller: Caller) -> Arc<dyn Evaluator> {
        Arc::new(BoundExternalRunner {
            runner: Arc::clone(self),
            caller,
        })
    }

    fn enter_circuit(&self, id: &str) -> bool {
        let mut map = self
            .breakers
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(circuit) = map.get_mut(id) {
            if circuit.failures < 5 {
                return true;
            }
            if circuit.until.is_some_and(|until| Instant::now() < until) || circuit.probe {
                return false;
            }
            circuit.probe = true;
            return true;
        }
        if map.len() >= 10_000 {
            return false;
        }
        map.insert(id.to_owned(), Circuit::default());
        true
    }

    fn leave_circuit(&self, id: &str, ok: bool) {
        let mut map = self
            .breakers
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        if let Some(circuit) = map.get_mut(id) {
            circuit.probe = false;
            if ok {
                circuit.failures = 0;
                circuit.until = None;
            } else {
                circuit.failures += 1;
                if circuit.failures >= 5 {
                    circuit.until = Some(Instant::now() + Duration::from_secs(30));
                }
            }
        }
    }

    async fn evaluate_call(
        &self,
        caller: &Caller,
        revision: &Revision,
        spec: &ExternalSpec,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        if !(1..=300_000).contains(&revision.timeout_ms)
            || validate_segments(&evaluation.segments).is_err()
        {
            return Err(GuardrailError::EvaluationFailed);
        }
        if !self.enter_circuit(&revision.id) {
            return Err(GuardrailError::EvaluationFailed);
        }
        let timeout = Duration::from_millis(u64::try_from(revision.timeout_ms).unwrap_or(1));
        let outcome =
            tokio::time::timeout(timeout, self.dispatch(caller, revision, spec, evaluation)).await;
        let validated = match outcome {
            Ok(Ok(verdict)) => match validate_verdict(&verdict, &evaluation.segments) {
                Ok(()) => Ok(verdict),
                Err(_) => Err(GuardrailError::EvaluationFailed),
            },
            _ => Err(GuardrailError::EvaluationFailed),
        };
        self.leave_circuit(&revision.id, validated.is_ok());
        validated
    }

    async fn dispatch(
        &self,
        caller: &Caller,
        revision: &Revision,
        spec: &ExternalSpec,
        evaluation: &Evaluation,
    ) -> Result<Verdict, GuardrailError> {
        match spec {
            ExternalSpec::Model(model_spec) => {
                let model = caller
                    .model
                    .as_ref()
                    .ok_or(GuardrailError::EvaluationFailed)?;
                model(revision.clone(), model_spec.clone(), evaluation.clone()).await
            }
            ExternalSpec::Plugin(plugin_spec) => {
                let plugin = caller
                    .plugin
                    .as_ref()
                    .ok_or(GuardrailError::EvaluationFailed)?;
                plugin(revision.clone(), plugin_spec.clone(), evaluation.clone()).await
            }
            ExternalSpec::Webhook(conn) => {
                let (client, _, signing_key) = self
                    .connect(caller, revision, conn, std::slice::from_ref(&conn.endpoint))
                    .await?;
                call_webhook(&client, &conn.endpoint, &signing_key, revision, evaluation).await
            }
            ExternalSpec::Vendor(vendor_spec) => {
                let (client, credential, _) = self
                    .connect(
                        caller,
                        revision,
                        &vendor_spec.connection,
                        vendor_spec.endpoints(),
                    )
                    .await?;
                call_vendor(vendor_spec, &client, &credential, evaluation).await
            }
        }
    }

    async fn connect(
        &self,
        caller: &Caller,
        revision: &Revision,
        conn: &Connection,
        endpoints: &[String],
    ) -> Result<(Arc<EgressClient>, Credential, String), GuardrailError> {
        for endpoint in endpoints {
            self.egress
                .validate_endpoint(endpoint)
                .map_err(|_| GuardrailError::EvaluationFailed)?;
        }
        self.egress
            .validate_connection(conn.network.as_ref())
            .map_err(|_| GuardrailError::EvaluationFailed)?;
        let cred_fn = caller
            .credential
            .as_ref()
            .ok_or(GuardrailError::EvaluationFailed)?;
        let pool = self.pool.as_ref().ok_or(GuardrailError::EvaluationFailed)?;
        let secret = cred_fn(conn.credential_ref.clone()).await?;
        let parsed: ExternalCredential =
            serde_json::from_slice(&secret).map_err(|_| GuardrailError::EvaluationFailed)?;
        let (credential, signing_key) = parsed.into_vendor_credential();
        let net_secret = resolve_network_secret(caller, conn.network.as_ref()).await?;
        let timeout = Duration::from_millis(u64::try_from(revision.timeout_ms).unwrap_or(1));
        let scope_key = format!("guardrail/{}/{}", revision.guardrail_id, revision.id);
        let client = pool
            .client(
                &scope_key,
                &FingerprintConfig::default(),
                conn.network.as_ref(),
                &net_secret,
                Some(timeout),
            )
            .map_err(|_| GuardrailError::EvaluationFailed)?;
        Ok((client, credential, signing_key))
    }
}

struct BoundExternalRunner {
    runner: Arc<ExternalRunner>,
    caller: Caller,
}

impl Evaluator for BoundExternalRunner {
    fn evaluate<'a>(
        &'a self,
        revision: &'a Revision,
        spec: &'a ExternalSpec,
        evaluation: &'a Evaluation,
    ) -> BoxFuture<'a, Result<Verdict, GuardrailError>> {
        Box::pin(async move {
            self.runner
                .evaluate_call(&self.caller, revision, spec, evaluation)
                .await
        })
    }
}

async fn resolve_network_secret(
    caller: &Caller,
    network: Option<&ConnectionOptions>,
) -> Result<Vec<u8>, GuardrailError> {
    let Some(opts) = network else {
        return Ok(Vec::new());
    };
    if opts.credential_id.is_empty() {
        return Ok(Vec::new());
    }
    let cred_fn = caller
        .credential
        .as_ref()
        .ok_or(GuardrailError::EvaluationFailed)?;
    cred_fn(opts.credential_id.clone()).await
}

async fn call_webhook(
    client: &EgressClient,
    endpoint: &str,
    signing_key: &str,
    revision: &Revision,
    evaluation: &Evaluation,
) -> Result<Verdict, GuardrailError> {
    if signing_key.len() < 32 {
        return Err(GuardrailError::EvaluationFailed);
    }
    let body = serde_json::json!({
        "guardrail": revision.name,
        "phase": evaluation.phase,
        "request_id": evaluation.request_id,
        "route": evaluation.route,
        "segments": evaluation.segments
    });
    let encoded = serde_json::to_vec(&body).map_err(|_| GuardrailError::EvaluationFailed)?;
    let sig = webhook_signature(signing_key.as_bytes(), Utc::now(), &encoded);
    let mut headers = HeaderMap::new();
    headers.insert(
        HeaderName::from_static("x-olp-signature"),
        HeaderValue::from_str(&sig).map_err(|_| GuardrailError::EvaluationFailed)?,
    );
    let raw = post_json_raw(client, endpoint, &body, headers).await?;
    let wire: WireVerdict = decode_config(&raw)?;
    wire.into_verdict()
}

async fn call_vendor(
    spec: &VendorSpec,
    client: &Arc<EgressClient>,
    credential: &Credential,
    evaluation: &Evaluation,
) -> Result<Verdict, GuardrailError> {
    let mut findings: Vec<(String, Decision)> = Vec::new();
    for segment in &evaluation.segments {
        let req = vendor_request(evaluation.phase, segment);
        let decision = spec.call(client, credential, &req).await?;
        if decision.flagged() {
            findings.push((segment.id.clone(), decision));
        }
    }
    if findings.is_empty() {
        return Ok(Verdict::pass());
    }
    let mut categories = Vec::new();
    for (_, decision) in &findings {
        for cat in decision.categories() {
            push_unique_category(&mut categories, cat);
        }
    }
    let redactions = complete_repairs(&findings);
    Ok(Verdict::with_redactions(categories, redactions))
}

fn vendor_request(phase: Phase, segment: &Segment) -> VendorRequest {
    let role = if phase.is_output() || segment.role == Role::Assistant {
        VendorRole::Assistant
    } else if matches!(segment.role, Role::System | Role::Developer) {
        VendorRole::System
    } else {
        VendorRole::User
    };
    VendorRequest {
        output: phase.is_output(),
        document: segment.kind == SegmentKind::ToolResult,
        role,
        text: segment.text.clone(),
    }
}

fn complete_repairs(findings: &[(String, Decision)]) -> Vec<Redaction> {
    let mut redactions = Vec::new();
    for (segment_id, decision) in findings {
        let spans = decision.spans();
        if spans.is_empty() {
            return Vec::new();
        }
        for span in spans {
            redactions.push(Redaction {
                segment: segment_id.clone(),
                start: span.start,
                end: span.end,
                replacement: span.replacement.clone(),
            });
        }
    }
    merge_redactions(redactions)
}
