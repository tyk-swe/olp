use std::collections::{BTreeMap, HashMap, HashSet};
use std::sync::Arc;

use olp_domain::guardrail::{MAX_ENTRIES, Phase, Scope, valid_identifier};
use serde::{Deserialize, Serialize};

use crate::compiled::CompiledEntry;
use crate::engine::{Engine, compile, compile_resolved};
use crate::spec::parse_revision;
use crate::types::{
    Attachment, Boundary, DEFAULT_WINDOW_BYTES, Entry, GuardrailError, INSTALLATION_PROJECT,
    MAX_WINDOW_BYTES, PolicyRevision, Revision,
};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Placement {
    pub scope: Scope,
    pub scope_id: String,
    pub project_id: String,
    pub policy_id: String,
    pub policy_revision_id: String,
}

impl Default for Placement {
    fn default() -> Self {
        Self {
            scope: Scope::Installation,
            scope_id: String::new(),
            project_id: String::new(),
            policy_id: String::new(),
            policy_revision_id: String::new(),
        }
    }
}

#[derive(Debug, Clone)]
pub(crate) struct ResolvedEntry {
    pub(crate) entry: Entry,
    pub(crate) placement: Placement,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Registry {
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub definitions: BTreeMap<String, Revision>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub policies: BTreeMap<String, PolicyRevision>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub attachments: Vec<Attachment>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub project_organizations: BTreeMap<String, String>,
    #[serde(default, skip_serializing_if = "is_zero_usize")]
    pub window_bytes: usize,
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if passes field by reference"
)]
const fn is_zero_usize(value: &usize) -> bool {
    *value == 0
}

pub const fn scope_rank(scope: Scope) -> u8 {
    match scope {
        Scope::Installation => 0,
        Scope::Organization => 1,
        Scope::Project => 2,
        Scope::Route | Scope::Toolset => 3,
        Scope::ApiKey => 4,
    }
}

impl Boundary {
    fn matches(&self, attachment: &Attachment, organization: &str) -> bool {
        match attachment.scope {
            Scope::Installation => true,
            Scope::Organization => !organization.is_empty() && attachment.scope_id == organization,
            Scope::Project => attachment.scope_id == self.project_id,
            Scope::Route => !self.route_id.is_empty() && attachment.scope_id == self.route_id,
            Scope::Toolset => !self.toolset_id.is_empty() && attachment.scope_id == self.toolset_id,
            Scope::ApiKey => !self.key_id.is_empty() && attachment.scope_id == self.key_id,
        }
    }
}

impl Registry {
    pub fn validate(&self) -> Result<(), GuardrailError> {
        if self.definitions.len() > 10_000
            || self.policies.len() > 10_000
            || self.attachments.len() > 10_000
        {
            return Err(GuardrailError::invalid_config(
                "guardrail registry exceeds publication bounds",
            ));
        }
        if self.window_bytes != 0 && !(1..=MAX_WINDOW_BYTES).contains(&self.window_bytes) {
            return Err(GuardrailError::invalid_config(
                "invalid guardrail stream window",
            ));
        }
        let mut plugin_modules = HashSet::new();
        for (id, def) in &self.definitions {
            if id != &def.id
                || !valid_identifier(id)
                || !valid_identifier(&def.guardrail_id)
                || !valid_identifier(&def.project_id)
            {
                return Err(GuardrailError::invalid_config("invalid guardrail identity"));
            }
            let spec = parse_revision(def)?;
            if let Some(plugin) = spec.as_plugin() {
                plugin_modules.insert(plugin.plugin_version.clone());
                if plugin_modules.len() > 16 {
                    return Err(GuardrailError::invalid_config(
                        "at most 16 guardrail plugin modules can be pinned",
                    ));
                }
            }
        }
        for (id, policy) in &self.policies {
            if id != &policy.id
                || !valid_identifier(id)
                || !valid_identifier(&policy.project_id)
                || policy.entries.len() > MAX_ENTRIES
            {
                return Err(GuardrailError::invalid_config("invalid guardrail policy"));
            }
            for entry in &policy.entries {
                let Some(def) = self.definitions.get(&entry.revision_id) else {
                    return Err(GuardrailError::invalid_config(
                        "guardrail policy crosses a project boundary",
                    ));
                };
                if def.project_id != policy.project_id {
                    return Err(GuardrailError::invalid_config(
                        "guardrail policy crosses a project boundary",
                    ));
                }
            }
            compile(&policy.entries, &self.definitions)?;
        }
        self.validate_attachments()
    }

    fn validate_attachments(&self) -> Result<(), GuardrailError> {
        let mut seen = HashSet::with_capacity(self.attachments.len());
        for attachment in &self.attachments {
            if !valid_identifier(&attachment.id)
                || !seen.insert(attachment.id.as_str())
                || attachment.order < 0
            {
                return Err(GuardrailError::invalid_config(
                    "invalid guardrail attachment",
                ));
            }
            let Some(policy) = self.policies.get(&attachment.policy_revision_id) else {
                return Err(GuardrailError::invalid_config(
                    "guardrail attachment has no policy revision",
                ));
            };
            match attachment.scope {
                Scope::Installation => {
                    if attachment.scope_id != INSTALLATION_PROJECT {
                        return Err(GuardrailError::invalid_config(
                            "invalid installation attachment",
                        ));
                    }
                }
                Scope::Organization => {
                    let org = self
                        .project_organizations
                        .get(&policy.project_id)
                        .map(String::as_str);
                    if org != Some(attachment.scope_id.as_str()) {
                        return Err(GuardrailError::invalid_config(
                            "organization attachment crosses a project boundary",
                        ));
                    }
                }
                Scope::Project => {
                    if attachment.scope_id != policy.project_id {
                        return Err(GuardrailError::invalid_config(
                            "project attachment crosses a project boundary",
                        ));
                    }
                }
                Scope::Route | Scope::Toolset | Scope::ApiKey => {
                    if !valid_identifier(&attachment.scope_id) {
                        return Err(GuardrailError::invalid_config(
                            "invalid attachment scope identity",
                        ));
                    }
                }
            }
        }
        Ok(())
    }

    pub fn entries(&self, boundary: &Boundary) -> Result<Vec<Entry>, GuardrailError> {
        let resolved = self.resolve(boundary)?;
        Ok(resolved.into_iter().map(|item| item.entry).collect())
    }

    fn resolve(&self, boundary: &Boundary) -> Result<Vec<ResolvedEntry>, GuardrailError> {
        let organization = self
            .project_organizations
            .get(&boundary.project_id)
            .map_or("", String::as_str);
        let mut matched: Vec<&Attachment> = self
            .attachments
            .iter()
            .filter(|a| boundary.matches(a, organization))
            .collect();
        matched.sort_by(|x, y| {
            scope_rank(x.scope)
                .cmp(&scope_rank(y.scope))
                .then_with(|| x.order.cmp(&y.order))
                .then_with(|| x.id.cmp(&y.id))
        });
        let mut entries = Vec::new();
        for attachment in matched {
            let Some(policy) = self.policies.get(&attachment.policy_revision_id) else {
                return Err(GuardrailError::invalid_config(
                    "unresolved guardrail policy",
                ));
            };
            if !matches!(attachment.scope, Scope::Installation | Scope::Organization)
                && policy.project_id != boundary.project_id
            {
                return Err(GuardrailError::invalid_config(
                    "guardrail attachment crosses request project",
                ));
            }
            let placement = Placement {
                scope: attachment.scope,
                scope_id: attachment.scope_id.clone(),
                project_id: policy.project_id.clone(),
                policy_id: policy.policy_id.clone(),
                policy_revision_id: policy.id.clone(),
            };
            for entry in &policy.entries {
                entries.push(ResolvedEntry {
                    entry: entry.clone(),
                    placement: placement.clone(),
                });
            }
            if entries.len() > MAX_ENTRIES {
                return Err(GuardrailError::invalid_config(
                    "effective guardrails exceed entry bound",
                ));
            }
        }
        Ok(entries)
    }

    pub fn engines(
        &self,
        boundary: &Boundary,
    ) -> Result<HashMap<String, Arc<Engine>>, GuardrailError> {
        let mut keys = vec![String::new()];
        for attachment in &self.attachments {
            if attachment.scope == Scope::ApiKey
                && self
                    .policies
                    .get(&attachment.policy_revision_id)
                    .is_some_and(|p| p.project_id == boundary.project_id)
                && !keys.contains(&attachment.scope_id)
            {
                keys.push(attachment.scope_id.clone());
            }
        }
        let mut engines = HashMap::with_capacity(keys.len());
        for key in keys {
            let key_boundary = Boundary {
                project_id: boundary.project_id.clone(),
                route_id: boundary.route_id.clone(),
                toolset_id: boundary.toolset_id.clone(),
                key_id: key.clone(),
            };
            let resolved = self.resolve(&key_boundary)?;
            if let Some(engine) = compile_resolved(&resolved, &self.definitions)? {
                engines.insert(key, Arc::new(engine));
            }
        }
        Ok(engines)
    }

    pub fn compile_policy(
        &self,
        id: &str,
    ) -> Result<(PolicyRevision, Option<Engine>), GuardrailError> {
        let Some(policy) = self.policies.get(id) else {
            return Err(GuardrailError::SurfaceUnavailable);
        };
        let engine = compile(&policy.entries, &self.definitions)?;
        Ok((policy.clone(), engine))
    }

    pub const fn window(&self) -> usize {
        if self.window_bytes > 0 {
            self.window_bytes
        } else {
            DEFAULT_WINDOW_BYTES
        }
    }

    pub fn with_staged(&self, staged: &[Attachment]) -> Self {
        if staged.is_empty() {
            return self.clone();
        }
        let mut out = self.clone();
        out.attachments
            .retain(|existing| !staged.iter().any(|s| existing.same_slot(s)));
        out.attachments.extend(staged.iter().cloned());
        out
    }
}

#[allow(
    clippy::struct_excessive_bools,
    reason = "mirrors the exact 5 compatibility flags from internal/guardrails/preview.go"
)]
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Compatibility {
    pub typed_unary: bool,
    pub retains_output: bool,
    pub uninspected: bool,
    pub stream_text_rewrite_unavailable: bool,
    pub typesafe_input: bool,
    pub stream_window: usize,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CompatibilityNote {
    RewriteUnavailable,
    RetainedOutputUninspected,
    StreamingUnavailable,
    SurfaceUninspected,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct PreviewEntry {
    pub policy_id: String,
    pub policy_revision_id: String,
    pub guardrail_id: String,
    pub revision_id: String,
    pub scope: Scope,
    pub phase: Phase,
    pub mode: String,
    pub notes: Vec<CompatibilityNote>,
}

impl Engine {
    pub fn preview<F>(&self, compat: &Compatibility, visible: F) -> Vec<PreviewEntry>
    where
        F: Fn(&Placement) -> bool,
    {
        let entries: Vec<&CompiledEntry> = self
            .entries
            .iter()
            .filter(|r| visible(&r.placement))
            .collect();
        let all_typesafe =
            !entries.is_empty() && entries.iter().all(|e| e.detector.as_typesafe().is_some());
        let uninspected = compat.uninspected && (!compat.typesafe_input || !all_typesafe);
        entries
            .into_iter()
            .map(|r| preview_entry(r, compat, uninspected))
            .collect()
    }
}

fn preview_entry(r: &CompiledEntry, compat: &Compatibility, uninspected: bool) -> PreviewEntry {
    let mode = if r.entry.monitor {
        "monitor"
    } else {
        "enforce"
    };
    let mut notes = Vec::new();
    if uninspected {
        if r.enforces_unavailable() {
            notes.push(CompatibilityNote::SurfaceUninspected);
        }
    } else {
        if (compat.typed_unary && r.rewrite_conflict())
            || (compat.stream_text_rewrite_unavailable && r.stream_text_rewrite_conflict())
        {
            notes.push(CompatibilityNote::RewriteUnavailable);
        }
        if compat.retains_output && r.retained_output_conflict() {
            notes.push(CompatibilityNote::RetainedOutputUninspected);
        }
        if compat.stream_window > 0 && r.stream_conflict(compat.stream_window) {
            notes.push(CompatibilityNote::StreamingUnavailable);
        }
    }
    PreviewEntry {
        policy_id: r.placement.policy_id.clone(),
        policy_revision_id: r.placement.policy_revision_id.clone(),
        guardrail_id: r.entry.guardrail_id.clone(),
        revision_id: r.entry.revision_id.clone(),
        scope: r.placement.scope,
        phase: r.entry.phase,
        mode: mode.to_owned(),
        notes,
    }
}
