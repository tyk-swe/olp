use std::sync::Arc;

use olp_domain::agent::{Definition as AgentDefinition, Revision as AgentRevision};
use olp_domain::authority::Authority;
use thiserror::Error;
use tokio::sync::mpsc;

use crate::auth::{BoxFuture, UserAssertion};

use super::executor_helpers::PreparedSend;
use super::executor_stream::{
    accepted_outcome, execution_error, forward_stream, perform_task, settle_send,
    validate_and_record_event,
};
use super::peers::{Peer, Peers};
use super::protocol::{
    CancelTaskRequest, GetTaskRequest, SendMessageRequest, StreamEvent, SubscribeToTaskRequest,
    Task,
};
use super::tasks::{SendIntent, TaskDispatch, TaskError, TaskRecord, TaskStore};

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum AgentFailure {
    #[error("Invalid parameters")]
    InvalidParameters,
    #[error("Task not found")]
    TaskNotFound,
    #[error("A finite budget requires a declared remote work bound")]
    UnboundedWork,
    #[error("Authorization revoked")]
    Revoked,
    #[error("Agent credential unavailable")]
    Credential,
    #[error("Internal error")]
    Internal,
    #[error("Streaming unavailable")]
    Streaming,
    #[error("Invalid upstream stream")]
    InvalidStream,
    #[error("stream event exceeds one MiB")]
    StreamSize,
    #[error("Agent task limit reached")]
    TaskLimit,
    #[error("Agent send rate exceeded")]
    RateLimit,
}

impl From<TaskError> for AgentFailure {
    fn from(value: TaskError) -> Self {
        match value {
            TaskError::TaskLimit => Self::TaskLimit,
            TaskError::RateLimit => Self::RateLimit,
            TaskError::NotFound => Self::TaskNotFound,
            TaskError::Authority | TaskError::Conflict | TaskError::Database(_) => Self::Internal,
        }
    }
}

pub trait AgentGrants: Send + Sync {
    fn agent_binding(
        &self,
        authority: &Authority,
        publication_id: &str,
        definition: &AgentDefinition,
    ) -> Result<String, AgentFailure>;

    fn resolve_agent<'a>(
        &'a self,
        authority: &'a Authority,
        publication_id: &'a str,
        definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<(Vec<u8>, String), AgentFailure>>;

    fn resolve_agent_entra<'a>(
        &'a self,
        authority: &'a Authority,
        publication_id: &'a str,
        definition: &'a AgentDefinition,
        assertion: UserAssertion,
    ) -> BoxFuture<'a, Result<(Vec<u8>, String), AgentFailure>>;

    fn resolve_agent_task<'a>(
        &'a self,
        binding: &'a str,
        publication_id: &'a str,
        project_id: &'a str,
        revision_id: &'a str,
        definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<Vec<u8>, AgentFailure>>;
}

pub trait EntraVerifier: Send + Sync {
    fn verify_entra_user<'a>(
        &'a self,
        assertion: &'a str,
        authority: &'a Authority,
        issuer: &'a str,
        client_id: &'a str,
    ) -> BoxFuture<'a, Result<UserAssertion, AgentFailure>>;
}

pub trait CallRevalidator: Send + Sync {
    fn is_authorized<'a>(&'a self, revision: &'a AgentRevision) -> BoxFuture<'a, bool>;
}

#[derive(Clone)]
pub struct AgentCall {
    pub authority: Authority,
    pub publication: AgentRevision,
    pub revisions: Vec<AgentRevision>,
    pub release_id: String,
    pub version: String,
    pub assertion: String,
    pub revalidate: Option<Arc<dyn CallRevalidator>>,
}

impl AgentCall {
    pub async fn authorized(&self, revision: &AgentRevision) -> bool {
        match self.revalidate.as_ref() {
            Some(check) => check.is_authorized(revision).await,
            None => false,
        }
    }
}

pub struct AgentExecutorOptions {
    pub tasks: Arc<dyn TaskStore>,
    pub peers: Arc<dyn Peers>,
    pub grants: Option<Arc<dyn AgentGrants>>,
    pub entra: Option<Arc<dyn EntraVerifier>>,
}

pub struct AgentExecutor {
    pub(crate) tasks: Arc<dyn TaskStore>,
    pub(crate) peers: Arc<dyn Peers>,
    pub(crate) grants: Option<Arc<dyn AgentGrants>>,
    pub(crate) entra: Option<Arc<dyn EntraVerifier>>,
}

pub type AgentStream = (
    StreamEvent,
    mpsc::Receiver<Result<StreamEvent, AgentFailure>>,
);

pub(crate) struct OwnedTask {
    pub(crate) task: TaskRecord,
    pub(crate) revision: AgentRevision,
}

impl AgentExecutor {
    pub fn new(options: AgentExecutorOptions) -> Self {
        Self {
            tasks: options.tasks,
            peers: options.peers,
            grants: options.grants,
            entra: options.entra,
        }
    }

    pub async fn send(
        &self,
        call: &AgentCall,
        params: SendMessageRequest,
    ) -> Result<StreamEvent, AgentFailure> {
        let prepared = self.prepare_send(call, params).await?;
        let (peer, dispatch) = self.open_and_admit(call, &prepared, false).await?;
        let raw = peer.send(&prepared.params, dispatch.capability()).await;
        let first = match raw {
            Ok(ev) => ev,
            Err(err) => {
                dispatch.unknown().await;
                dispatch.finish().await;
                return Err(execution_error(&err));
            }
        };
        let Some(outcome) = accepted_outcome(&first, &prepared, false) else {
            dispatch.unknown().await;
            dispatch.finish().await;
            return Err(AgentFailure::Internal);
        };
        let Ok(public_id) = settle_send(&*dispatch, outcome).await else {
            dispatch.unknown().await;
            dispatch.finish().await;
            return Err(AgentFailure::Internal);
        };
        dispatch.finish().await;
        if !call.authorized(&prepared.revision).await {
            return Err(AgentFailure::Revoked);
        }
        Ok(first.with_public_id(&public_id))
    }

    pub async fn send_stream(
        &self,
        call: AgentCall,
        params: SendMessageRequest,
    ) -> Result<AgentStream, AgentFailure> {
        let prepared = self.prepare_send(&call, params).await?;
        let (peer, dispatch) = self.open_and_admit(&call, &prepared, true).await?;
        let rx_result = peer
            .stream(prepared.params.clone(), dispatch.capability().to_owned())
            .await;
        let mut upstream_rx = match rx_result {
            Ok(rx) => rx,
            Err(err) => {
                dispatch.unknown().await;
                dispatch.finish().await;
                return Err(execution_error(&err));
            }
        };
        let Some(first_res) = upstream_rx.recv().await else {
            dispatch.unknown().await;
            dispatch.finish().await;
            return Err(AgentFailure::Internal);
        };
        let first = match first_res {
            Ok(ev) => ev,
            Err(err) => {
                dispatch.unknown().await;
                dispatch.finish().await;
                return Err(execution_error(&err));
            }
        };
        let Some(outcome) = accepted_outcome(&first, &prepared, true) else {
            dispatch.unknown().await;
            dispatch.finish().await;
            return Err(AgentFailure::InvalidStream);
        };
        let Ok(public_id) = settle_send(&*dispatch, outcome.clone()).await else {
            dispatch.unknown().await;
            dispatch.finish().await;
            return Err(AgentFailure::Internal);
        };
        if !call.authorized(&prepared.revision).await {
            dispatch.finish().await;
            return Err(AgentFailure::Revoked);
        }
        let first_public = first.with_public_id(&public_id);
        let (tx, rx) = mpsc::channel(32);
        let tasks = Arc::clone(&self.tasks);
        tokio::spawn(async move {
            let _peer_guard = peer;
            forward_stream(
                tasks,
                call,
                prepared.revision,
                outcome.upstream_id,
                outcome.context_id,
                public_id,
                upstream_rx,
                tx,
            )
            .await;
            dispatch.finish().await;
        });
        Ok((first_public, rx))
    }

    pub async fn get(
        &self,
        call: &AgentCall,
        params: GetTaskRequest,
    ) -> Result<Task, AgentFailure> {
        self.task_op(call, params, false).await
    }

    pub async fn cancel(
        &self,
        call: &AgentCall,
        params: CancelTaskRequest,
    ) -> Result<Task, AgentFailure> {
        self.task_op(
            call,
            GetTaskRequest {
                id: params.id,
                history_length: None,
                tenant: params.tenant,
            },
            true,
        )
        .await
    }

    pub async fn subscribe(
        &self,
        call: AgentCall,
        params: SubscribeToTaskRequest,
    ) -> Result<AgentStream, AgentFailure> {
        if params.id.is_empty() || !params.tenant.is_empty() {
            return Err(AgentFailure::InvalidParameters);
        }
        let owned = self.owned_task(&call, &params.id).await?;
        let peer = self.task_peer(&call, &owned).await?;
        if !peer.streaming() {
            return Err(AgentFailure::Streaming);
        }
        let mut upstream_rx = peer
            .subscribe(SubscribeToTaskRequest {
                id: owned.task.upstream_id.clone(),
                tenant: String::new(),
            })
            .await
            .map_err(|err| execution_error(&err))?;
        let Some(first_res) = upstream_rx.recv().await else {
            return Err(AgentFailure::Internal);
        };
        let first = first_res.map_err(|err| execution_error(&err))?;
        let first_public = validate_and_record_event(
            &*self.tasks,
            &call,
            &owned.revision,
            &owned.task.upstream_id,
            &owned.task.context_id,
            &owned.task.id,
            &first,
        )
        .await?;
        let (tx, rx) = mpsc::channel(32);
        let tasks = Arc::clone(&self.tasks);
        tokio::spawn(async move {
            let _peer_guard = peer;
            forward_stream(
                tasks,
                call,
                owned.revision,
                owned.task.upstream_id,
                owned.task.context_id,
                owned.task.id,
                upstream_rx,
                tx,
            )
            .await;
        });
        Ok((first_public, rx))
    }

    async fn open_and_admit(
        &self,
        call: &AgentCall,
        prepared: &PreparedSend,
        streaming: bool,
    ) -> Result<(Box<dyn Peer>, Box<dyn TaskDispatch>), AgentFailure> {
        if !call.authorized(&prepared.revision).await {
            return Err(AgentFailure::Revoked);
        }
        let (mut credential, binding) = self.prepared_credential(call, prepared).await?;
        if !call.authorized(&prepared.revision).await {
            credential.fill(0);
            return Err(AgentFailure::Revoked);
        }
        let Some(def) = prepared.revision.definition.agent.as_ref() else {
            credential.fill(0);
            return Err(AgentFailure::Internal);
        };
        let peer_result = self.peers.open(def, &credential, true).await;
        credential.fill(0);
        let Ok(peer) = peer_result else {
            return Err(if streaming {
                AgentFailure::Streaming
            } else {
                AgentFailure::Internal
            });
        };
        if streaming && !peer.streaming() {
            return Err(AgentFailure::Streaming);
        }
        let dispatch = self
            .tasks
            .prepare(SendIntent {
                authority: call.authority.clone(),
                revision: prepared.revision.clone(),
                release_id: call.release_id.clone(),
                task_id: prepared.public_task_id.clone(),
                binding,
            })
            .await
            .map_err(AgentFailure::from)?;
        if !call.authorized(&prepared.revision).await {
            dispatch.abort().await;
            return Err(AgentFailure::Revoked);
        }
        if dispatch.mark_dispatched().await.is_err() {
            dispatch.abort().await;
            return Err(AgentFailure::Internal);
        }
        Ok((peer, dispatch))
    }

    async fn task_op(
        &self,
        call: &AgentCall,
        params: GetTaskRequest,
        cancel_task: bool,
    ) -> Result<Task, AgentFailure> {
        if params.id.is_empty() || !params.tenant.is_empty() {
            return Err(AgentFailure::InvalidParameters);
        }
        let owned = self.owned_task(call, &params.id).await?;
        let peer = self.task_peer(call, &owned).await?;
        let result = perform_task(
            &*self.tasks,
            &*peer,
            &owned.task,
            params.history_length,
            cancel_task,
            false,
        )
        .await?;
        if !call.authorized(&owned.revision).await {
            return Err(AgentFailure::Revoked);
        }
        Ok(result)
    }
}
