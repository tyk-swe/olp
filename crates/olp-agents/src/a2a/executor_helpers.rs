use olp_domain::agent::Revision as AgentRevision;
use olp_domain::authority::Authority;

use crate::auth::UserAssertion;
use crate::boundaries::cost_boundaries_for;

use super::executor::{AgentCall, AgentExecutor, AgentFailure, OwnedTask};
use super::peers::Peer;
use super::protocol::{Message, MessageRole, SendMessageRequest};
use super::tasks::TaskRecord;

pub(crate) struct PreparedSend {
    pub(crate) params: SendMessageRequest,
    pub(crate) revision: AgentRevision,
    pub(crate) expected_upstream_id: String,
    pub(crate) public_task_id: String,
    pub(crate) binding: String,
}

impl AgentExecutor {
    pub(crate) async fn owned_task(
        &self,
        call: &AgentCall,
        id: &str,
    ) -> Result<OwnedTask, AgentFailure> {
        let task = self
            .tasks
            .find(&call.authority, &call.publication.publication_id, id)
            .await
            .map_err(|_| AgentFailure::TaskNotFound)?;
        let Some(revision) = self.pinned_revision(call, &task).await else {
            return Err(AgentFailure::TaskNotFound);
        };
        Ok(OwnedTask { task, revision })
    }

    pub(crate) async fn task_peer(
        &self,
        call: &AgentCall,
        owned: &OwnedTask,
    ) -> Result<Box<dyn Peer>, AgentFailure> {
        let mut credential = self
            .agent_task_credential(call, &owned.revision, &owned.task.binding)
            .await?;
        if !call.authorized(&owned.revision).await {
            credential.fill(0);
            return Err(AgentFailure::TaskNotFound);
        }
        let Some(def) = owned.revision.definition.agent.as_ref() else {
            credential.fill(0);
            return Err(AgentFailure::Internal);
        };
        let peer_result = self.peers.open(def, &credential, true).await;
        credential.fill(0);
        let peer = peer_result.map_err(|_| AgentFailure::Internal)?;
        if !call.authorized(&owned.revision).await {
            return Err(AgentFailure::TaskNotFound);
        }
        Ok(peer)
    }

    pub(crate) async fn prepare_send(
        &self,
        call: &AgentCall,
        params: SendMessageRequest,
    ) -> Result<PreparedSend, AgentFailure> {
        let Some(msg) = params.message.as_ref() else {
            return Err(AgentFailure::InvalidParameters);
        };
        let has_push = params
            .config
            .as_ref()
            .and_then(|c| c.push_config.as_ref())
            .is_some();
        if msg.id.is_empty()
            || msg.role != MessageRole::User
            || msg.parts.is_empty()
            || !msg.reference_tasks.is_empty()
            || !params.tenant.is_empty()
            || has_push
        {
            return Err(AgentFailure::InvalidParameters);
        }
        if msg.task_id.is_empty() {
            let matches_proto = call
                .publication
                .definition
                .agent
                .as_ref()
                .is_some_and(|a| a.protocol == call.version);
            if !msg.context_id.is_empty() || !matches_proto {
                return Err(AgentFailure::InvalidParameters);
            }
            if !remote_work_bounded(&call.authority, &call.publication) {
                return Err(AgentFailure::UnboundedWork);
            }
            return Ok(PreparedSend {
                params,
                revision: call.publication.clone(),
                expected_upstream_id: String::new(),
                public_task_id: String::new(),
                binding: String::new(),
            });
        }
        let owned = self
            .tasks
            .find(
                &call.authority,
                &call.publication.publication_id,
                &msg.task_id,
            )
            .await
            .map_err(|_| AgentFailure::TaskNotFound)?;
        let Some(pinned) = self.pinned_revision(call, &owned).await else {
            return Err(AgentFailure::TaskNotFound);
        };
        if !msg.context_id.is_empty() && msg.context_id != owned.id {
            return Err(AgentFailure::TaskNotFound);
        }
        if !remote_work_bounded(&call.authority, &pinned) {
            return Err(AgentFailure::UnboundedWork);
        }
        let translated = Message {
            id: msg.id.clone(),
            context_id: owned.context_id.clone(),
            extensions: msg.extensions.clone(),
            metadata: msg.metadata.clone(),
            parts: msg.parts.clone(),
            reference_tasks: Vec::new(),
            role: msg.role.clone(),
            task_id: owned.upstream_id.clone(),
        };
        Ok(PreparedSend {
            params: SendMessageRequest {
                config: params.config,
                message: Some(translated),
                metadata: params.metadata,
                tenant: String::new(),
            },
            revision: pinned,
            expected_upstream_id: owned.upstream_id,
            public_task_id: owned.id,
            binding: owned.binding,
        })
    }

    async fn pinned_revision(&self, call: &AgentCall, task: &TaskRecord) -> Option<AgentRevision> {
        for rev in &call.revisions {
            let matches_meta = rev.id == task.revision_id
                && rev.publication_id == call.publication.publication_id
                && rev.project_id == call.publication.project_id
                && rev
                    .definition
                    .agent
                    .as_ref()
                    .is_some_and(|a| a.protocol == call.version);
            if matches_meta
                && self.task_binding_matches(&call.authority, rev, &task.binding)
                && call.authorized(rev).await
            {
                return Some(rev.clone());
            }
        }
        None
    }

    fn task_binding_matches(
        &self,
        authority: &Authority,
        revision: &AgentRevision,
        binding: &str,
    ) -> bool {
        let Some(agent_def) = revision.definition.agent.as_ref() else {
            return false;
        };
        if agent_def.oauth.is_none() {
            return binding.is_empty();
        }
        if binding.is_empty() {
            return false;
        }
        if !authority.delegation_pair_digest.is_empty() {
            return true;
        }
        let Some(grants) = self.grants.as_ref() else {
            return false;
        };
        grants
            .agent_binding(authority, &revision.publication_id, agent_def)
            .is_ok_and(|expected| expected == binding)
    }

    pub(crate) async fn prepared_credential(
        &self,
        call: &AgentCall,
        prepared: &PreparedSend,
    ) -> Result<(Vec<u8>, String), AgentFailure> {
        if prepared.public_task_id.is_empty() {
            return self.agent_credential(call, &prepared.revision).await;
        }
        let cred = self
            .agent_task_credential(call, &prepared.revision, &prepared.binding)
            .await?;
        Ok((cred, prepared.binding.clone()))
    }

    async fn agent_credential(
        &self,
        call: &AgentCall,
        revision: &AgentRevision,
    ) -> Result<(Vec<u8>, String), AgentFailure> {
        let Some(agent_def) = revision.definition.agent.as_ref() else {
            return Ok((Vec::new(), String::new()));
        };
        let Some(oauth) = agent_def.oauth.as_ref() else {
            return Ok((Vec::new(), String::new()));
        };
        let Some(grants) = self.grants.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        let (cred, binding) = if let Some(entra_obo) = oauth.entra_obo.as_ref() {
            let assertion = self
                .verify_agent_entra(call, &entra_obo.issuer, &oauth.client_id)
                .await?;
            grants
                .resolve_agent_entra(
                    &call.authority,
                    &revision.publication_id,
                    agent_def,
                    assertion,
                )
                .await
                .map_err(|_| AgentFailure::Credential)?
        } else {
            grants
                .resolve_agent(&call.authority, &revision.publication_id, agent_def)
                .await
                .map_err(|_| AgentFailure::Credential)?
        };
        if cred.is_empty() || binding.is_empty() {
            return Err(AgentFailure::Credential);
        }
        Ok((cred, binding))
    }

    async fn agent_task_credential(
        &self,
        call: &AgentCall,
        revision: &AgentRevision,
        binding: &str,
    ) -> Result<Vec<u8>, AgentFailure> {
        let Some(agent_def) = revision.definition.agent.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        let Some(oauth) = agent_def.oauth.as_ref() else {
            return if binding.is_empty() {
                Ok(Vec::new())
            } else {
                Err(AgentFailure::Credential)
            };
        };
        let Some(grants) = self.grants.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        if binding.is_empty() {
            return Err(AgentFailure::Credential);
        }
        if let Some(entra_obo) = oauth.entra_obo.as_ref() {
            self.verify_agent_entra(call, &entra_obo.issuer, &oauth.client_id)
                .await?;
        }
        grants
            .resolve_agent_task(
                binding,
                &revision.publication_id,
                &revision.project_id,
                &revision.id,
                agent_def,
            )
            .await
            .map_err(|_| AgentFailure::Credential)
    }

    async fn verify_agent_entra(
        &self,
        call: &AgentCall,
        issuer: &str,
        client_id: &str,
    ) -> Result<UserAssertion, AgentFailure> {
        let Some(entra) = self.entra.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        entra
            .verify_entra_user(&call.assertion, &call.authority, issuer, client_id)
            .await
            .map_err(|_| AgentFailure::Credential)
    }
}

fn remote_work_bounded(authority: &Authority, revision: &AgentRevision) -> bool {
    let boundaries = cost_boundaries_for(authority, "");
    boundaries.resolved
        && revision.definition.agent.as_ref().is_some_and(|agent_def| {
            !boundaries.cost_budgeted() || agent_def.remote_work_bound_seconds.is_some()
        })
}
