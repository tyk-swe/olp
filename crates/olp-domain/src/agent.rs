use std::collections::BTreeSet;
use std::str::FromStr;

use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use thiserror::Error;
use url::Url;

use crate::ids::{self, is_lower_hex};
use crate::pricing;
use crate::prompts;

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("{field}: {detail}")]
pub struct AgentValidationError {
    pub field: &'static str,
    pub detail: &'static str,
}

impl AgentValidationError {
    const fn new(field: &'static str, detail: &'static str) -> Self {
        Self { field, detail }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct EntraObo {
    pub issuer: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct OAuth {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub entra_obo: Option<EntraObo>,
    pub client_id: String,
    pub audience: String,
    pub scopes: Vec<String>,
    pub authorization_endpoint: String,
    pub token_endpoint: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub device_authorization_endpoint: String,
}

impl OAuth {
    pub fn is_valid(&self) -> bool {
        if self.client_id.is_empty()
            || self.client_id.len() > 256
            || self.audience.is_empty()
            || self.audience.len() > 2048
            || self.token_endpoint.is_empty()
            || self.scopes.is_empty()
            || self.scopes.len() > 32
        {
            return false;
        }
        if self.entra_obo.is_none() && self.authorization_endpoint.is_empty() {
            return false;
        }
        if let Some(entra) = &self.entra_obo
            && (entra.issuer.is_empty()
                || entra.issuer.len() > 2048
                || !self.authorization_endpoint.is_empty()
                || !self.device_authorization_endpoint.is_empty())
        {
            return false;
        }
        let audience_prefix = format!("{}/", self.audience.trim_end_matches('/'));
        for scope in &self.scopes {
            if self.entra_obo.is_some() && !scope.starts_with(&audience_prefix) {
                return false;
            }
            if scope.is_empty()
                || scope.len() > 256
                || scope
                    .chars()
                    .any(|c| !('\x21'..='\x7e').contains(&c) || c == '"' || c == '\\')
            {
                return false;
            }
        }
        true
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Tool {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub classification: String,
    pub server_id: String,
    pub revision_id: String,
    pub catalog_digest: String,
    pub name: String,
    pub alias: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Toolset {
    pub tools: Vec<Tool>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Definition {
    pub protocol: String,
    pub endpoint: String,
    pub card_digest: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub oauth: Option<OAuth>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub credential_id: Option<String>,
    pub toolset_revisions: Vec<String>,
    pub route_revisions: Vec<String>,
    pub pricing_revision_id: String,
    pub max_cost: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub message_price: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub remote_work_bound_seconds: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub max_task_continuations: Option<i32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub task_deadline_seconds: Option<i32>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Draft {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub project_id: String,
    pub name: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub toolset: Option<Toolset>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub agent: Option<Definition>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub prompt: Option<prompts::Definition>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CallbackAttempt {
    pub dispatch_id: String,
    pub task_id: String,
    pub kind: String,
    pub accounting_id: String,
    pub limit: i32,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Publication {
    pub id: String,
    pub kind: String,
    pub project_id: String,
    pub name: String,
    pub etag: String,
    pub draft: Draft,
    pub revision_id: Option<String>,
    pub retired: bool,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Revision {
    pub id: String,
    pub publication_id: String,
    pub project_id: String,
    pub kind: String,
    pub digest: String,
    pub definition: Draft,
    pub current: bool,
    pub labels: Vec<String>,
}

impl Draft {
    pub fn validate(&self, kind: &str) -> Result<(), AgentValidationError> {
        if !ids::valid(&self.project_id) {
            return Err(AgentValidationError::new(
                "project_id",
                "Choose an owning project.",
            ));
        }
        if self.name.trim().is_empty()
            || self.name.len() > 100
            || self.name.contains(['\0', '\r', '\n'])
        {
            return Err(AgentValidationError::new(
                "name",
                "Use 1\u{2013}100 characters.",
            ));
        }
        let defined = usize::from(self.toolset.is_some())
            + usize::from(self.agent.is_some())
            + usize::from(self.prompt.is_some());
        if defined != 1 {
            return Err(AgentValidationError::new(
                "draft",
                "Supply exactly one resource definition.",
            ));
        }
        match kind {
            "toolset" => validate_toolset(self.toolset.as_ref()),
            "agent" => validate_agent_definition(self.agent.as_ref()),
            "prompt" => validate_prompt(self.prompt.as_ref()),
            _ => Err(AgentValidationError::new(
                "kind",
                "Unknown publication kind.",
            )),
        }
    }

    pub fn digest(&self) -> String {
        let data = serde_json::to_vec(self).unwrap_or_default();
        hex::encode(Sha256::digest(&data))
    }
}

fn validate_toolset(toolset: Option<&Toolset>) -> Result<(), AgentValidationError> {
    let Some(ts) = toolset else {
        return Err(AgentValidationError::new(
            "toolset",
            "Supply at most 128 pinned tools.",
        ));
    };
    if ts.tools.len() > 128 {
        return Err(AgentValidationError::new(
            "toolset",
            "Supply at most 128 pinned tools.",
        ));
    }
    let mut seen = BTreeSet::new();
    for tool in &ts.tools {
        if !matches!(
            tool.classification.as_str(),
            "" | "read_only" | "approval_required"
        ) {
            return Err(AgentValidationError::new(
                "toolset",
                "Use a supported operator classification for each tool.",
            ));
        }
        if !ids::valid(&tool.server_id)
            || !ids::valid(&tool.revision_id)
            || !ids::valid_tool_catalog_digest(&tool.catalog_digest)
            || tool.name.is_empty()
            || tool.name.len() > 256
            || tool.alias != ids::tool_alias(&tool.server_id, &tool.name)
            || !seen.insert(tool.alias.as_str())
        {
            return Err(AgentValidationError::new(
                "toolset",
                "Use unique aliases and exact certified server revisions.",
            ));
        }
    }
    Ok(())
}

fn validate_agent_definition(def: Option<&Definition>) -> Result<(), AgentValidationError> {
    let Some(a) = def else {
        return Err(AgentValidationError::new(
            "agent",
            "Supply an agent definition.",
        ));
    };
    if a.protocol != "a2a-1.0.0"
        || !is_lower_hex(&a.card_digest, 64)
        || !ids::valid(&a.pricing_revision_id)
        || !valid_positive_cost(&a.max_cost)
    {
        return Err(AgentValidationError::new(
            "agent",
            "Supply pinned protocol, card, pricing and a finite positive cost bound.",
        ));
    }
    if !a.message_price.is_empty()
        && (!pricing::valid_amount(&a.message_price)
            || !price_within_bound(&a.message_price, &a.max_cost))
    {
        return Err(AgentValidationError::new(
            "message_price",
            "Supply a nonnegative price within the cost bound.",
        ));
    }
    validate_agent_bounds(a)?;
    validate_agent_auth(a)?;
    validate_revision_refs(&a.toolset_revisions)?;
    validate_revision_refs(&a.route_revisions)
}

fn validate_agent_bounds(a: &Definition) -> Result<(), AgentValidationError> {
    if a.remote_work_bound_seconds
        .is_some_and(|v| !(1..=3600).contains(&v))
    {
        return Err(AgentValidationError::new(
            "remote_work_bound_seconds",
            "Use a remote-work duration between one second and one hour.",
        ));
    }
    if a.max_task_continuations
        .is_some_and(|v| !(1..=128).contains(&v))
    {
        return Err(AgentValidationError::new(
            "max_task_continuations",
            "Use between 1 and 128 task continuations.",
        ));
    }
    if a.task_deadline_seconds
        .is_some_and(|v| !(1..=3600).contains(&v))
    {
        return Err(AgentValidationError::new(
            "task_deadline_seconds",
            "Use a task deadline between one second and one hour.",
        ));
    }
    Ok(())
}

fn validate_agent_auth(a: &Definition) -> Result<(), AgentValidationError> {
    if a.credential_id.as_deref().is_some_and(|id| !ids::valid(id)) {
        return Err(AgentValidationError::new(
            "credential_id",
            "Use an agent credential reference.",
        ));
    }
    if let Some(oauth) = &a.oauth {
        if !oauth.is_valid() || (oauth.entra_obo.is_none() && a.credential_id.is_some()) {
            return Err(AgentValidationError::new(
                "oauth",
                "Use browser or device OAuth without a static credential, or supply an Entra client secret.",
            ));
        }
        if let Some(entra) = &oauth.entra_obo {
            let valid_issuer = Url::parse(&entra.issuer).is_ok_and(|u| {
                u.host_str().is_some()
                    && matches!(u.scheme(), "https" | "http")
                    && u.username().is_empty()
                    && u.password().is_none()
                    && u.query().is_none()
                    && u.fragment().is_none()
            });
            if !valid_issuer {
                return Err(AgentValidationError::new(
                    "oauth",
                    "Supply the exact registered workload issuer URL.",
                ));
            }
        }
    }
    Ok(())
}

fn validate_revision_refs(revisions: &[String]) -> Result<(), AgentValidationError> {
    if revisions.len() > 100 {
        return Err(AgentValidationError::new(
            "agent",
            "Use at most 100 revision references.",
        ));
    }
    let mut seen = BTreeSet::new();
    for id in revisions {
        if !ids::valid(id) || !seen.insert(id.as_str()) {
            return Err(AgentValidationError::new(
                "agent",
                "Use unique immutable revision UUIDs.",
            ));
        }
    }
    Ok(())
}

fn validate_prompt(prompt: Option<&prompts::Definition>) -> Result<(), AgentValidationError> {
    if prompt.is_none_or(|p| p.validate().is_err()) {
        return Err(AgentValidationError::new(
            "prompt",
            "Use bounded templates with declared simple string variables.",
        ));
    }
    Ok(())
}

pub fn validate_revisions(values: &[Revision]) -> Result<(), &'static str> {
    if values.len() > 8192 {
        return Err("too many published agent revisions");
    }
    let mut seen = BTreeSet::new();
    let mut current = BTreeSet::new();
    for rev in values {
        if !ids::valid(&rev.id)
            || !ids::valid(&rev.publication_id)
            || !seen.insert(rev.id.as_str())
            || rev.project_id != rev.definition.project_id
            || rev.digest != rev.definition.digest()
        {
            return Err("invalid published agent revision");
        }
        if rev.definition.validate(&rev.kind).is_err() {
            return Err("invalid published agent revision");
        }
        if rev.current && !current.insert(rev.publication_id.as_str()) {
            return Err("duplicate current agent revision");
        }
        let mut labels = BTreeSet::new();
        for label in &rev.labels {
            if rev.kind != "prompt"
                || !matches!(label.as_str(), "production" | "staging")
                || !labels.insert(label.as_str())
            {
                return Err("invalid prompt label");
            }
        }
    }
    Ok(())
}

fn valid_positive_cost(v: &str) -> bool {
    pricing::valid_amount(v) && v.bytes().any(|b| matches!(b, b'1'..=b'9'))
}

fn price_within_bound(price: &str, bound: &str) -> bool {
    matches!(
        (Decimal::from_str(price), Decimal::from_str(bound)),
        (Ok(p), Ok(b)) if p <= b
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_toolset_and_agent_drafts() {
        let project_id = ids::new_uuid_v7();
        let server_id = ids::new_uuid_v7();
        let revision_id = ids::new_uuid_v7();
        let draft = Draft {
            project_id: project_id.clone(),
            name: "ops-tools".to_owned(),
            toolset: Some(Toolset {
                tools: vec![Tool {
                    classification: "read_only".to_owned(),
                    server_id: server_id.clone(),
                    revision_id,
                    catalog_digest: "a".repeat(64),
                    name: "query".to_owned(),
                    alias: ids::tool_alias(&server_id, "query"),
                }],
            }),
            agent: None,
            prompt: None,
        };
        assert!(draft.validate("toolset").is_ok());

        let rev = Revision {
            id: ids::new_uuid_v7(),
            publication_id: ids::new_uuid_v7(),
            project_id,
            kind: "toolset".to_owned(),
            digest: draft.digest(),
            definition: draft,
            current: true,
            labels: Vec::new(),
        };
        assert!(validate_revisions(&[rev]).is_ok());
    }

    #[test]
    fn rejects_agent_message_price_above_max_cost() {
        let draft = Draft {
            project_id: ids::new_uuid_v7(),
            name: "helper".to_owned(),
            toolset: None,
            agent: Some(Definition {
                protocol: "a2a-1.0.0".to_owned(),
                endpoint: "https://agent.example.com".to_owned(),
                card_digest: "b".repeat(64),
                oauth: None,
                credential_id: None,
                toolset_revisions: Vec::new(),
                route_revisions: Vec::new(),
                pricing_revision_id: ids::new_uuid_v7(),
                max_cost: "1.00".to_owned(),
                message_price: "1.50".to_owned(),
                remote_work_bound_seconds: Some(60),
                max_task_continuations: Some(4),
                task_deadline_seconds: Some(120),
            }),
            prompt: None,
        };
        let err = draft.validate("agent").expect_err("price exceeds bound");
        assert_eq!(err.field, "message_price");
    }
}
