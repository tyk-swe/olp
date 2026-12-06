use std::sync::Arc;

use olp_domain::guardrail::{Action, Phase};

use crate::detectors::{LocalDetector, TypeSafeConfig};
use crate::external::Evaluator;
use crate::registry::Placement;
use crate::spec::{ExternalSpec, KindInfo};
use crate::types::{Entry, Revision};

#[derive(Clone)]
pub(crate) enum CompiledDetector {
    Local(LocalDetector),
    External {
        definition: Box<Revision>,
        spec: Box<ExternalSpec>,
        evaluator: Option<Arc<dyn Evaluator>>,
    },
}

impl CompiledDetector {
    pub(crate) const fn width(&self) -> usize {
        match self {
            Self::Local(d) => d.width(),
            Self::External { .. } => 0,
        }
    }

    pub(crate) const fn is_external(&self) -> bool {
        matches!(self, Self::External { .. })
    }

    pub(crate) const fn as_typesafe(&self) -> Option<&TypeSafeConfig> {
        match self {
            Self::Local(d) => d.as_typesafe(),
            Self::External { .. } => None,
        }
    }
}

#[derive(Clone)]
pub(crate) struct CompiledEntry {
    pub(crate) placement: Placement,
    pub(crate) entry: Entry,
    pub(crate) definition: Revision,
    pub(crate) kind: KindInfo,
    pub(crate) detector: CompiledDetector,
}

impl CompiledEntry {
    pub(crate) fn bound(&self, external: &Arc<dyn Evaluator>) -> Self {
        let detector = match &self.detector {
            CompiledDetector::Local(d) => CompiledDetector::Local(d.clone()),
            CompiledDetector::External {
                definition, spec, ..
            } => CompiledDetector::External {
                definition: definition.clone(),
                spec: spec.clone(),
                evaluator: Some(Arc::clone(external)),
            },
        };
        Self {
            placement: self.placement.clone(),
            entry: self.entry.clone(),
            definition: self.definition.clone(),
            kind: self.kind,
            detector,
        }
    }

    pub(crate) const fn enforces_unavailable(&self) -> bool {
        !self.entry.monitor && !matches!(self.entry.action, Action::Annotate)
    }

    pub(crate) fn stream_conflict(&self, window: usize) -> bool {
        if !self.enforces_unavailable()
            || (self.entry.phase == Phase::OutputStream && self.definition.kind == "builtin.tools")
        {
            return false;
        }
        if self.entry.phase == Phase::Output {
            return true;
        }
        if self.entry.phase != Phase::OutputStream {
            return false;
        }
        let width = self.detector.width();
        width == 0 || width + 4 > window
    }

    pub(crate) const fn rewrite_conflict(&self) -> bool {
        !self.entry.monitor
            && !matches!(self.entry.phase, Phase::InputParallel)
            && matches!(self.entry.action, Action::Redact | Action::Mask)
    }

    pub(crate) fn stream_text_rewrite_conflict(&self) -> bool {
        !self.entry.monitor
            && ((self.entry.phase == Phase::Input && self.entry.action == Action::Mask)
                || (self.entry.phase == Phase::OutputStream
                    && self.entry.action == Action::Redact
                    && self.definition.kind != "builtin.tools"))
    }

    pub(crate) const fn retained_output_conflict(&self) -> bool {
        matches!(self.entry.phase, Phase::Output | Phase::OutputStream)
            || (matches!(self.entry.phase, Phase::Input)
                && !self.entry.monitor
                && matches!(self.entry.action, Action::Mask))
    }
}
