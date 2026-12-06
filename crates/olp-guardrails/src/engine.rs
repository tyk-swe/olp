use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::{Duration, Instant};

use olp_domain::guardrail::{Action, Evidence, MAX_ENTRIES, OnError, Outcome, Phase};

use crate::compiled::{CompiledDetector, CompiledEntry};
use crate::detectors::TypeSafeConfig;
use crate::external::Evaluator;
use crate::masking::{transform_segments, validate_verdict};
use crate::registry::{Placement, ResolvedEntry};
use crate::spec::{Spec, parse_revision_with_info};
use crate::types::{Entry, Evaluation, GuardrailError, MAX_WINDOW_BYTES, Revision, Segment};
use crate::verdict::{EvaluationResult, Verdict, validate_segments};

pub use crate::masking::Masking;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TypeSafePolicy {
    pub entry: Entry,
    pub revision: Revision,
    pub config: TypeSafeConfig,
}

pub const fn action_severity(action: Action, monitor: bool) -> u8 {
    if monitor {
        return 0;
    }
    match action {
        Action::Annotate => 1,
        Action::Redact | Action::Mask => 2,
        Action::Block => 3,
    }
}

#[derive(Clone, Default)]
pub struct Engine {
    pub(crate) entries: Vec<CompiledEntry>,
}

pub fn compile(
    entries: &[Entry],
    definitions: &BTreeMap<String, Revision>,
) -> Result<Option<Engine>, GuardrailError> {
    let resolved: Vec<ResolvedEntry> = entries
        .iter()
        .cloned()
        .map(|entry| ResolvedEntry {
            entry,
            placement: Placement::default(),
        })
        .collect();
    compile_resolved(&resolved, definitions)
}

pub(crate) fn compile_resolved(
    entries: &[ResolvedEntry],
    definitions: &BTreeMap<String, Revision>,
) -> Result<Option<Engine>, GuardrailError> {
    if entries.is_empty() {
        return Ok(None);
    }
    if entries.len() > MAX_ENTRIES {
        return Err(GuardrailError::invalid_config(
            "too many effective guardrails",
        ));
    }
    let mut compiled = Vec::with_capacity(entries.len());
    for item in entries {
        let entry = &item.entry;
        let Some(def) = definitions.get(&entry.revision_id) else {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail revision or policy entry",
            ));
        };
        if def.id != entry.revision_id || def.guardrail_id != entry.guardrail_id {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail revision or policy entry",
            ));
        }
        if entry.action == Action::Mask && entry.phase != Phase::Input {
            return Err(GuardrailError::invalid_config(
                "mask requires synchronous input",
            ));
        }
        if entry.action == Action::Redact && entry.phase == Phase::InputParallel && !entry.monitor {
            return Err(GuardrailError::invalid_config(
                "parallel input cannot transform a dispatched request",
            ));
        }
        let cloned_def = def.clone();
        let (kind, spec) = parse_revision_with_info(&cloned_def)?;
        if !kind.supports(entry.phase) {
            return Err(GuardrailError::invalid_config(
                "this vendor does not support the configured phase",
            ));
        }
        if !entry.monitor
            && matches!(entry.action, Action::Redact | Action::Mask)
            && !kind.transforms
        {
            return Err(GuardrailError::invalid_config(
                "this detector does not supply transformation spans",
            ));
        }
        let detector = match spec {
            Spec::Builtin(local) => CompiledDetector::Local(*local.detector),
            Spec::External(ext) => CompiledDetector::External {
                definition: Box::new(cloned_def.clone()),
                spec: ext,
                evaluator: None,
            },
        };
        compiled.push(CompiledEntry {
            placement: item.placement.clone(),
            entry: entry.clone(),
            definition: cloned_def,
            kind,
            detector,
        });
    }
    Ok(Some(Engine { entries: compiled }))
}

impl Engine {
    pub fn bind(&self, external: &Arc<dyn Evaluator>) -> Self {
        if !self.entries.iter().any(|r| r.detector.is_external()) {
            return self.clone();
        }
        Self {
            entries: self.entries.iter().map(|r| r.bound(external)).collect(),
        }
    }

    pub fn without_model_guardrails(&self) -> Option<Self> {
        let entries: Vec<CompiledEntry> = self
            .entries
            .iter()
            .filter(|entry| !entry.kind.model)
            .cloned()
            .collect();
        if entries.is_empty() {
            return None;
        }
        Some(Self { entries })
    }

    pub fn has_phase(&self, phase: Phase) -> bool {
        self.entries.iter().any(|r| r.entry.phase == phase)
    }

    pub fn has_action(&self, phase: Phase, action: Action) -> bool {
        self.entries
            .iter()
            .any(|r| r.entry.phase == phase && r.entry.action == action && !r.entry.monitor)
    }

    pub fn has_compression(&self) -> bool {
        self.entries
            .iter()
            .any(|r| r.entry.phase == Phase::Input && !r.entry.monitor && r.kind.compresses)
    }

    pub fn typesafe_policies(&self) -> Vec<TypeSafePolicy> {
        self.entries
            .iter()
            .filter_map(|entry| {
                let cfg = entry.detector.as_typesafe()?;
                if entry.entry.phase != Phase::Input || entry.entry.monitor {
                    return None;
                }
                Some(TypeSafePolicy {
                    entry: entry.entry.clone(),
                    revision: entry.definition.clone(),
                    config: cfg.clone(),
                })
            })
            .collect()
    }

    pub fn only_typesafe(&self) -> bool {
        only_typesafe_entries(&self.entries)
    }

    pub fn validate_route(&self, strict: bool, deadline_ms: i64) -> Result<(), GuardrailError> {
        for r in &self.entries {
            if strict && !r.entry.monitor && matches!(r.entry.action, Action::Redact | Action::Mask)
            {
                return Err(GuardrailError::invalid_config(
                    "strict routes cannot redact or mask",
                ));
            }
            if r.definition.timeout_ms > deadline_ms {
                return Err(GuardrailError::invalid_config(
                    "guardrail timeout exceeds route deadline",
                ));
            }
        }
        Ok(())
    }

    pub fn validate_stream(&self, window: usize) -> Result<(), GuardrailError> {
        if !(1..=MAX_WINDOW_BYTES).contains(&window) {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        if self.entries.iter().any(|r| r.stream_conflict(window)) {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        Ok(())
    }

    pub fn validate_rewrites(&self) -> Result<(), GuardrailError> {
        if self.entries.iter().any(CompiledEntry::rewrite_conflict) {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        Ok(())
    }

    pub fn validate_retained_output(&self) -> Result<(), GuardrailError> {
        if self
            .entries
            .iter()
            .any(CompiledEntry::retained_output_conflict)
        {
            return Err(GuardrailError::SurfaceUnavailable);
        }
        Ok(())
    }

    pub fn unavailable(&self, phases: &[Phase]) -> (EvaluationResult, Option<GuardrailError>) {
        let mut result = EvaluationResult::default();
        let mut err = None;
        for r in &self.entries {
            if !phases.is_empty() && !phases.contains(&r.entry.phase) {
                continue;
            }
            let outcome = if r.enforces_unavailable() {
                err = Some(GuardrailError::SurfaceUnavailable);
                Outcome::FailedClosed
            } else {
                Outcome::FailedOpen
            };
            result.decisions.push(Evidence {
                guardrail_id: r.definition.guardrail_id.clone(),
                revision: r.definition.id.clone(),
                phase: r.entry.phase,
                action: r.entry.action,
                outcome,
                categories: vec!["surface.unavailable".to_owned()],
                latency_ms: 0,
            });
        }
        (result, err)
    }

    pub fn spawn_parallel(
        self: &Arc<Self>,
        mut request: Evaluation,
    ) -> tokio::task::JoinHandle<(EvaluationResult, Option<GuardrailError>)> {
        let engine = Arc::clone(self);
        request.phase = Phase::InputParallel;
        tokio::spawn(async move { engine.evaluate(&request, None).await })
    }

    pub async fn evaluate(
        &self,
        request: &Evaluation,
        masks: Option<&Masking>,
    ) -> (EvaluationResult, Option<GuardrailError>) {
        let mut result = EvaluationResult {
            segments: request.segments.clone(),
            ..EvaluationResult::default()
        };
        if !self.has_phase(request.phase) {
            return (result, None);
        }
        if let Err(err) = validate_segments(&request.segments) {
            return (result, Some(err));
        }
        for r in &self.entries {
            if r.entry.phase != request.phase {
                continue;
            }
            let (ev, blocked) = evaluate_entry(r, request, &mut result, masks).await;
            result.decisions.push(ev);
            if blocked {
                return (result, Some(GuardrailError::Blocked));
            }
        }
        (result, None)
    }
}

fn only_typesafe_entries(entries: &[CompiledEntry]) -> bool {
    !entries.is_empty() && entries.iter().all(|e| e.detector.as_typesafe().is_some())
}

async fn evaluate_entry(
    r: &CompiledEntry,
    request: &Evaluation,
    result: &mut EvaluationResult,
    masks: Option<&Masking>,
) -> (Evidence, bool) {
    let mut ev = Evidence {
        guardrail_id: r.definition.guardrail_id.clone(),
        revision: r.definition.id.clone(),
        phase: request.phase,
        action: r.entry.action,
        outcome: Outcome::Passed,
        categories: Vec::new(),
        latency_ms: 0,
    };
    if request.internal_model && r.kind.model {
        ev.outcome = Outcome::Skipped;
        return (ev, false);
    }
    let mut eval = request.clone();
    eval.segments = result.segments.clone();
    if r.kind.compresses && !request.compression_exempt_ids.is_empty() {
        eval.segments
            .retain(|s| !request.compression_exempt_ids.contains(&s.id));
        if eval.segments.is_empty() {
            ev.outcome = Outcome::Skipped;
            return (ev, false);
        }
    }
    let started = Instant::now();
    let timeout = Duration::from_millis(u64::try_from(r.definition.timeout_ms).unwrap_or(1));
    let raw_verdict = run_detector(&r.detector, timeout, &eval).await;
    ev.latency_ms = i64::try_from(started.elapsed().as_millis()).unwrap_or(i64::MAX);
    let checked = raw_verdict.and_then(|v| validate_verdict(&v, &eval.segments).map(|()| v));
    match checked {
        Err(_) => {
            ev.outcome = if r.definition.on_error == OnError::FailClosed && !r.entry.monitor {
                Outcome::FailedClosed
            } else {
                Outcome::FailedOpen
            };
        }
        Ok(verdict) => {
            if !verdict.pending_words.is_empty()
                && !r.entry.monitor
                && r.entry.action != Action::Annotate
            {
                result
                    .pending_words
                    .extend(verdict.pending_words.iter().cloned());
            }
            if !verdict.categories.is_empty() {
                let mut cats = verdict.categories.clone();
                cats.sort();
                cats.dedup();
                ev.categories = cats;
            }
            if verdict.flagged {
                ev.outcome = apply_flagged(r, result, request, &verdict, masks);
            }
        }
    }
    let blocked = matches!(ev.outcome, Outcome::Blocked | Outcome::FailedClosed);
    (ev, blocked)
}

async fn run_detector(
    detector: &CompiledDetector,
    timeout: Duration,
    eval: &Evaluation,
) -> Result<Verdict, GuardrailError> {
    match detector {
        CompiledDetector::Local(local) => {
            let deadline = Instant::now() + timeout;
            let verdict = local.detect(Some(deadline), eval)?;
            if Instant::now() >= deadline {
                return Err(GuardrailError::EvaluationFailed);
            }
            Ok(verdict)
        }
        CompiledDetector::External {
            definition,
            spec,
            evaluator,
        } => {
            let Some(exec) = evaluator else {
                return Err(GuardrailError::EvaluationFailed);
            };
            tokio::time::timeout(timeout, exec.evaluate(definition, spec, eval))
                .await
                .map_err(|_| GuardrailError::EvaluationFailed)?
        }
    }
}

fn apply_flagged(
    r: &CompiledEntry,
    result: &mut EvaluationResult,
    request: &Evaluation,
    verdict: &Verdict,
    masks: Option<&Masking>,
) -> Outcome {
    if r.entry.monitor {
        return Outcome::Monitored;
    }
    match r.entry.action {
        Action::Annotate => return Outcome::Annotated,
        Action::Block => return Outcome::Blocked,
        Action::Redact | Action::Mask => {}
    }
    if verdict.redactions.is_empty() {
        return Outcome::FailedClosed;
    }
    let first_recovery = result.recovery.len();
    let originals: Vec<Segment> = if request.workflow_recovery && r.kind.compresses {
        result
            .segments
            .iter()
            .filter(|s| verdict.redactions.iter().any(|red| red.segment == s.id))
            .cloned()
            .collect()
    } else {
        Vec::new()
    };
    let mut updated = result.segments.clone();
    if transform_segments(&mut updated, &verdict.redactions, r.entry.action, masks).is_err() {
        return Outcome::FailedClosed;
    }
    if !originals.is_empty() {
        for segment in &mut updated {
            if let Some(idx) = originals.iter().position(|orig| orig.id == segment.id) {
                segment.text = format!("{}\n[recovery id: {}]", segment.text, first_recovery + idx);
            }
        }
        result.recovery.extend(originals);
    }
    result.segments = updated;
    result.changed = true;
    if r.entry.action == Action::Mask {
        Outcome::Masked
    } else {
        Outcome::Redacted
    }
}
