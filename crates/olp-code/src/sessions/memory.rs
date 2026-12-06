use std::collections::BTreeMap;

use chrono::{DateTime, Duration, Utc};
use olp_domain::code::{
    Allowance, AllowanceEvidence, HealthObservation, Identity, Refusal, Route, Usage,
};
use olp_domain::ids;

use crate::adapter::{Classification, CooldownScope};
use crate::aliases::RouteExt;
use crate::contract::{Account, Attempt, Binding, Operation, Pin, empty_allowance};
use crate::cooldowns::{CooldownClass, merge_allowance};
use crate::decisions::{Candidate, Decision, DecisionReason, skipped_accounts};
use crate::sessions::allowance::is_due;
pub use crate::sessions::memory_select::{MemoryAccount, MemoryCooldown, MemoryPermit};
use crate::sessions::memory_select::{account_evidence, select_memory_account, tree_accounts};
use crate::threadstatus::{ThreadStatus, assess_thread_status};

#[derive(Debug, Clone, Default)]
pub struct MemoryStore {
    pub accounts: BTreeMap<String, MemoryAccount>,
    pub bindings: BTreeMap<(String, String, String), Binding>,
    pub pins: BTreeMap<String, Vec<Pin>>,
    pub attempts: BTreeMap<String, Attempt>,
    pub decisions: Vec<Decision>,
}

impl MemoryStore {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn upsert_account(&mut self, entry: MemoryAccount) {
        self.accounts.insert(entry.account.id.clone(), entry);
    }

    pub fn observe_health(
        &mut self,
        account_id: &str,
        observation: &HealthObservation,
        now: DateTime<Utc>,
    ) -> Result<(), Refusal> {
        observation.validate()?;
        let Some(entry) = self.accounts.get_mut(account_id) else {
            return Ok(());
        };
        if entry
            .account
            .health_observed_at
            .is_some_and(|prev| prev >= observation.observed_at)
        {
            return Ok(());
        }
        if observation.status == "healthy"
            && entry
                .account
                .unavailable_until
                .is_some_and(|until| until > now)
        {
            return Ok(());
        }
        entry.account.health.clone_from(&observation.status);
        entry.account.health_observed_at = Some(observation.observed_at);
        entry.account.unavailable_until = if observation.status == "healthy" {
            None
        } else {
            let floor = observation
                .retry_at
                .unwrap_or_else(|| observation.observed_at + Duration::minutes(1));
            Some(
                entry
                    .account
                    .unavailable_until
                    .map_or(floor, |prev| prev.max(floor)),
            )
        };
        Ok(())
    }

    pub fn observe_cooldown_class(
        &mut self,
        account_id: &str,
        model: &str,
        classification: &Classification,
        observed_at: DateTime<Utc>,
    ) -> Result<(), Refusal> {
        let Some(retry_at) = classification.retry_at else {
            return Err(Refusal::new(400, "code_cooldown_invalid"));
        };
        if classification.scope == CooldownScope::Model && model.is_empty() {
            return Err(Refusal::new(400, "code_cooldown_invalid"));
        }
        let key = (classification.scope == CooldownScope::Model).then(|| model.to_owned());
        if let Some(entry) = self.accounts.get_mut(account_id) {
            let next = match entry.cooldowns.get(&key) {
                Some(prev) if prev.retry_at > retry_at => MemoryCooldown {
                    class: prev.class,
                    retry_at: prev.retry_at,
                    observed_at: prev.observed_at,
                },
                _ => MemoryCooldown {
                    class: classification.class,
                    retry_at,
                    observed_at,
                },
            };
            entry.cooldowns.insert(key, next);
        }
        if classification.scope == CooldownScope::Credential {
            let status = if classification.class == CooldownClass::Quota {
                "quota_limited"
            } else {
                "unavailable"
            };
            self.observe_health(
                account_id,
                &HealthObservation {
                    status: status.to_owned(),
                    observed_at,
                    retry_at: Some(retry_at),
                },
                observed_at,
            )?;
        }
        Ok(())
    }

    pub fn observe_allowance(
        &mut self,
        account_id: &str,
        allowance: &Allowance,
    ) -> Result<(), Refusal> {
        allowance
            .validate()
            .map_err(|_| Refusal::new(400, "code_allowance_invalid"))?;
        if let Some(entry) = self.accounts.get_mut(account_id) {
            let current = entry
                .account
                .allowance
                .clone()
                .unwrap_or_else(|| empty_allowance(DateTime::<Utc>::UNIX_EPOCH));
            let merged = merge_allowance(&current, allowance);
            merged
                .validate()
                .map_err(|_| Refusal::new(400, "code_allowance_invalid"))?;
            entry.account.allowance = Some(merged);
        }
        Ok(())
    }

    pub fn invalidate_active_allowance(&mut self, account_id: &str) {
        if let Some(entry) = self.accounts.get_mut(account_id)
            && let Some(current) = &mut entry.account.allowance
        {
            current
                .windows
                .retain(|window| window.evidence != AllowanceEvidence::Active);
        }
    }

    pub fn complete_allowance_read(&mut self, account_id: &str, read_at: DateTime<Utc>) {
        if let Some(entry) = self.accounts.get_mut(account_id) {
            entry.account.allowance_read_at = Some(read_at);
            if entry
                .account
                .allowance_read_requested_at
                .is_some_and(|req| req <= read_at)
            {
                entry.account.allowance_read_requested_at = None;
            }
        }
    }

    pub fn due_accounts(&self, now: DateTime<Utc>) -> Vec<Account> {
        self.accounts
            .values()
            .filter(|entry| entry.account.enabled && is_due(&entry.account, now))
            .map(|entry| entry.account.clone())
            .collect()
    }

    pub fn admit(
        &mut self,
        route: &Route,
        api_key_id: &str,
        operation: &Operation,
        providers: &[String],
        now: DateTime<Utc>,
    ) -> Result<MemoryPermit, Refusal> {
        operation.identity.validate()?;
        let resolved = route.resolve_model(operation)?;
        let binding = self.ensure_binding(route, api_key_id, &resolved, providers, now)?;
        let existing_pins = self.pins.get(&binding.root_id).cloned().unwrap_or_default();
        let active_op = route.resolve_pinned_model(&resolved, &existing_pins)?;
        let (pin, selected, candidates, reason) = self.resolve_pin(
            route,
            api_key_id,
            &binding,
            &existing_pins,
            &active_op,
            providers,
            now,
        )?;
        if selected.account.principal != pin.principal {
            return Err(Refusal::new(403, "code_principal_changed"));
        }
        if let Some(entry) = self.accounts.get_mut(&selected.account.id) {
            entry.active_generations += 1;
        }
        Ok(self.record_permit(
            route,
            api_key_id,
            binding,
            pin,
            selected.account,
            &active_op,
            &candidates,
            reason,
            now,
        ))
    }

    pub fn settle(&mut self, attempt_id: &str, usage: &Usage) -> Result<(), Refusal> {
        usage
            .validate()
            .map_err(|_| Refusal::new(400, "code_usage_invalid"))?;
        let Some(attempt) = self.attempts.get_mut(attempt_id) else {
            return Err(Refusal::new(404, "code_attempt_not_found"));
        };
        let account_id = attempt.account_id.clone();
        "settled".clone_into(&mut attempt.state);
        attempt.input_tokens = usage.input;
        attempt.output_tokens = usage.output;
        attempt.cached_tokens = usage.cached;
        attempt.reasoning_tokens = usage.reasoning;
        if let Some(entry) = self.accounts.get_mut(&account_id) {
            entry.active_generations = entry.active_generations.saturating_sub(1);
        }
        Ok(())
    }

    pub fn thread_status(
        &self,
        route: &Route,
        api_key_id: &str,
        identity: &Identity,
        now: DateTime<Utc>,
    ) -> Result<ThreadStatus, Refusal> {
        identity.validate()?;
        let key = (
            route.id.clone(),
            api_key_id.to_owned(),
            identity.conversation.clone(),
        );
        let Some(binding) = self.bindings.get(&key) else {
            return Err(Refusal::new(404, "code_thread_not_found"));
        };
        let pins = self.pins.get(&binding.root_id).cloned().unwrap_or_default();
        let tree = tree_accounts(binding, &pins);
        let evidence: Vec<_> = tree
            .iter()
            .map(|account_id| account_evidence(&self.accounts, route, account_id))
            .collect();
        Ok(assess_thread_status(
            now,
            binding.retired_at.is_some(),
            &evidence,
        ))
    }

    fn ensure_binding(
        &mut self,
        route: &Route,
        api_key_id: &str,
        resolved: &Operation,
        providers: &[String],
        now: DateTime<Utc>,
    ) -> Result<Binding, Refusal> {
        let binding_key = (
            route.id.clone(),
            api_key_id.to_owned(),
            resolved.identity.conversation.clone(),
        );
        if let Some(existing) = self.bindings.get(&binding_key) {
            if existing.retired_at.is_some() {
                return Err(Refusal::new(410, "code_binding_retired"));
            }
            if !resolved.identity.parent.is_empty() {
                let parent_conv = existing.parent_id.as_ref().and_then(|pid| {
                    self.bindings
                        .values()
                        .find(|b| &b.id == pid)
                        .map(|b| b.conversation.as_str())
                });
                if parent_conv != Some(resolved.identity.parent.as_str()) {
                    return Err(Refusal::new(409, "code_parent_conflict"));
                }
            }
            return Ok(existing.clone());
        }
        let id = ids::new_uuid_v7();
        let (parent_id, root_id, account_id, principal) = if resolved.identity.parent.is_empty() {
            let (selection, _) = select_memory_account(
                &self.accounts,
                route,
                api_key_id,
                resolved,
                providers,
                "",
                &[],
                now,
            )?;
            (
                None,
                id.clone(),
                selection.account.id,
                selection.account.principal,
            )
        } else {
            let pkey = (
                route.id.clone(),
                api_key_id.to_owned(),
                resolved.identity.parent.clone(),
            );
            let Some(parent) = self.bindings.get(&pkey).cloned() else {
                return Err(Refusal::new(409, "code_parent_unresolved"));
            };
            if parent.retired_at.is_some() {
                return Err(Refusal::new(410, "code_binding_retired"));
            }
            (
                Some(parent.id),
                parent.root_id,
                parent.account_id,
                parent.principal,
            )
        };
        let binding = Binding {
            id,
            root_id,
            project_id: route.project_id.clone(),
            route_id: route.id.clone(),
            api_key_id: api_key_id.to_owned(),
            conversation: resolved.identity.conversation.clone(),
            parent_id,
            account_id,
            principal,
            created_at: now,
            retired_at: None,
        };
        self.bindings.insert(binding_key, binding.clone());
        Ok(binding)
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "resolves or creates a model pin for the active conversation tree"
    )]
    fn resolve_pin(
        &mut self,
        route: &Route,
        api_key_id: &str,
        binding: &Binding,
        existing_pins: &[Pin],
        active_op: &Operation,
        providers: &[String],
        now: DateTime<Utc>,
    ) -> Result<(Pin, MemoryAccount, Vec<Candidate>, DecisionReason), Refusal> {
        let tree = tree_accounts(binding, existing_pins);
        if let Some(pin) = existing_pins
            .iter()
            .find(|p| p.model == active_op.public_model())
        {
            let (entry, outcomes) = select_memory_account(
                &self.accounts,
                route,
                api_key_id,
                active_op,
                providers,
                &pin.account_id,
                &tree,
                now,
            )?;
            return Ok((pin.clone(), entry, outcomes, DecisionReason::Pin));
        }
        let (entry, outcomes) = select_memory_account(
            &self.accounts,
            route,
            api_key_id,
            active_op,
            providers,
            "",
            &tree,
            now,
        )?;
        let pin = Pin {
            model: active_op.public_model().to_owned(),
            target_model: active_op.model.clone(),
            account_id: entry.account.id.clone(),
            principal: entry.account.principal.clone(),
            created_at: now,
        };
        self.pins
            .entry(binding.root_id.clone())
            .or_default()
            .push(pin.clone());
        Ok((pin, entry, outcomes, DecisionReason::Chosen))
    }

    #[allow(
        clippy::too_many_arguments,
        reason = "constructs and records attempt and decision artifacts for an admitted permit"
    )]
    fn record_permit(
        &mut self,
        route: &Route,
        api_key_id: &str,
        binding: Binding,
        pin: Pin,
        account: Account,
        active_op: &Operation,
        candidates: &[Candidate],
        reason: DecisionReason,
        now: DateTime<Utc>,
    ) -> MemoryPermit {
        let attempt = Attempt {
            id: ids::new_uuid_v7(),
            project_id: route.project_id.clone(),
            route_id: route.id.clone(),
            route_revision_id: route.revision_id.clone(),
            api_key_id: api_key_id.to_owned(),
            binding_id: binding.id.clone(),
            account_id: account.id.clone(),
            operation: active_op.name.clone(),
            model: active_op.model.clone(),
            requested_model: Some(active_op.public_model().to_owned()),
            state: "prepared".to_owned(),
            created_at: now,
            ..Attempt::default()
        };
        let chosen = candidates
            .iter()
            .find(|c| c.account_id == account.id)
            .cloned()
            .unwrap_or(Candidate {
                account_id: account.id.clone(),
                available: true,
                cooldown: false,
                busy: false,
                position: i32::MAX,
                score: 0.0,
            });
        let decision = Decision {
            id: ids::new_uuid_v7(),
            attempt_id: Some(attempt.id.clone()),
            project_id: route.project_id.clone(),
            route_id: route.id.clone(),
            route_revision_id: route.revision_id.clone(),
            api_key_id: api_key_id.to_owned(),
            binding_id: binding.id.clone(),
            root_id: binding.root_id.clone(),
            chosen_account_id: account.id.clone(),
            reason,
            skipped: skipped_accounts(candidates, &chosen),
            recovery_envelope: None,
            recovery_ordinal: None,
            created_at: now,
        };
        self.attempts.insert(attempt.id.clone(), attempt.clone());
        self.decisions.push(decision.clone());
        MemoryPermit {
            binding,
            pin,
            account,
            attempt,
            decision,
        }
    }
}
