use olp_domain::code::{PaidTarget, Refusal, Route};

use crate::contract::{Operation, Pin};

pub trait RouteExt {
    fn validate_aliases(&self) -> Result<(), &'static str>;
    fn resolve_model(&self, operation: &Operation) -> Result<Operation, Refusal>;
    fn public_models(&self) -> Vec<String>;
    fn resolve_pinned_model(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Operation, Refusal>;
    fn validate_model_pools(&self) -> Result<(), &'static str>;
    fn recovery_models(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Vec<Operation>, Refusal>;
    fn paid_fallback_model(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Option<Operation>, Refusal>;
    fn paid_target(&self, model: &str, fallback: bool) -> Option<&PaidTarget>;
    fn all_paid_targets(&self) -> Vec<(String, PaidTarget)>;
}

impl RouteExt for Route {
    fn validate_aliases(&self) -> Result<(), &'static str> {
        if self.aliases.len() > 100 || (!self.aliases.is_empty() && !self.model_rewriting) {
            return Err("use at most 100 aliases and explicitly enable model rewriting");
        }
        for (alias, target) in &self.aliases {
            if !valid_identifier(alias)
                || alias.len() > 200
                || self.models.iter().any(|m| m == alias)
                || !self.models.iter().any(|m| m == target)
            {
                return Err("use distinct model aliases targeting one published native model");
            }
        }
        Ok(())
    }

    fn resolve_model(&self, operation: &Operation) -> Result<Operation, Refusal> {
        let requested = operation.public_model();
        if self.models.iter().any(|m| m == requested) {
            return Ok(operation.clone());
        }
        let Some(target) = self.aliases.get(requested) else {
            return Err(Refusal::new(403, "code_model_denied"));
        };
        if !self.model_rewriting || !self.models.iter().any(|m| m == target) {
            return Err(Refusal::new(403, "code_model_denied"));
        }
        Ok(Operation {
            name: operation.name.clone(),
            model: target.clone(),
            requested_model: requested.to_owned(),
            identity: operation.identity.clone(),
        })
    }

    fn public_models(&self) -> Vec<String> {
        if !self.model_rewriting {
            return self.models.clone();
        }
        let mut out = self.models.clone();
        out.extend(self.aliases.keys().cloned());
        out
    }

    fn resolve_pinned_model(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Operation, Refusal> {
        let resolved = self.resolve_model(operation)?;
        let Some(pin) = pins.iter().find(|p| p.model == resolved.public_model()) else {
            return Ok(resolved);
        };
        if !self.models.iter().any(|m| m == &pin.target_model) {
            return Err(Refusal::new(403, "code_model_denied"));
        }
        let requested = if pin.target_model == resolved.model {
            resolved.requested_model.clone()
        } else {
            resolved.public_model().to_owned()
        };
        Ok(Operation {
            name: resolved.name,
            model: pin.target_model.clone(),
            requested_model: requested,
            identity: resolved.identity,
        })
    }

    fn validate_model_pools(&self) -> Result<(), &'static str> {
        if self.model_pools.len() > 100 || (!self.model_pools.is_empty() && !self.model_rewriting) {
            return Err("use at most 100 model pools and explicitly enable model rewriting");
        }
        for (public, targets) in &self.model_pools {
            let primary = self.resolve_model(&Operation {
                model: public.clone(),
                ..Operation::default()
            });
            let Ok(primary) = primary else {
                return Err(
                    "each model pool must start with its published exact target and include an alternate",
                );
            };
            if !(2..=100).contains(&targets.len()) || targets[0] != primary.model {
                return Err(
                    "each model pool must start with its published exact target and include an alternate",
                );
            }
            for (i, target) in targets.iter().enumerate() {
                if !self.models.iter().any(|m| m == target)
                    || targets[..i].iter().any(|prev| prev == target)
                {
                    return Err("model pools require distinct published native targets");
                }
            }
        }
        Ok(())
    }

    fn recovery_models(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Vec<Operation>, Refusal> {
        let selected = self.resolve_pinned_model(operation, pins)?;
        let mut out = vec![selected.clone()];
        if !self.model_rewriting {
            return Ok(out);
        }
        if let Some(pool) = self.model_pools.get(selected.public_model()) {
            for model in pool {
                if model != &selected.model && self.models.iter().any(|m| m == model) {
                    out.push(Operation {
                        name: selected.name.clone(),
                        model: model.clone(),
                        requested_model: selected.public_model().to_owned(),
                        identity: selected.identity.clone(),
                    });
                }
            }
        }
        Ok(out)
    }

    fn paid_fallback_model(
        &self,
        operation: &Operation,
        pins: &[Pin],
    ) -> Result<Option<Operation>, Refusal> {
        let operations = self.recovery_models(operation, pins)?;
        Ok(operations
            .into_iter()
            .find(|candidate| self.paid_fallback_targets.contains_key(&candidate.model)))
    }

    fn paid_target(&self, model: &str, fallback: bool) -> Option<&PaidTarget> {
        if fallback {
            self.paid_fallback_targets.get(model)
        } else {
            self.paid_targets.get(model)
        }
    }

    fn all_paid_targets(&self) -> Vec<(String, PaidTarget)> {
        self.paid_targets
            .iter()
            .chain(self.paid_fallback_targets.iter())
            .map(|(k, v)| (k.clone(), v.clone()))
            .collect()
    }
}

pub fn valid_identifier(value: &str) -> bool {
    let bytes = value.as_bytes();
    (1..=256).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && bytes[1..]
            .iter()
            .all(|&b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'/' | b'-'))
}
