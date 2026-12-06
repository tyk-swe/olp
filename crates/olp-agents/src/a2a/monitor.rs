use std::sync::Arc;
use std::time::Duration;

use chrono::{DateTime, Utc};
use tokio::sync::{Semaphore, watch};
use tokio::task::JoinSet;
use tracing::warn;

use crate::auth::BoxFuture;

use super::executor::{AgentFailure, AgentGrants};
use super::executor_stream::perform_task;
use super::peers::Peers;
use super::protocol::Task;
use super::tasks::{MonitorTasks, RemoteTask, TaskError, TaskRecord, TaskStateRecord, TaskStates};

const MONITOR_POLL_INTERVAL: Duration = Duration::from_secs(5);
const MONITOR_MAX_WORKERS: usize = 16;
const MONITOR_PAGE_SIZE: usize = 128;
const CANCEL_TIMEOUT: Duration = Duration::from_secs(10);
const FALLBACK_RECORD_TIMEOUT: Duration = Duration::from_secs(5);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TaskAuthorityError {
    StaleAuthority,
    Denied,
}

pub trait TaskAuthority: Send + Sync {
    fn authorize_agent_task(
        &self,
        key_id: &str,
        project_id: &str,
        publication_id: &str,
        revision_id: &str,
        workload_revision: &str,
        caller_expires_at: Option<DateTime<Utc>>,
    ) -> Result<(), TaskAuthorityError>;

    fn authorize_delegated_agent_task<'a>(
        &'a self,
        delegation: &'a str,
        key_id: &'a str,
        project_id: &'a str,
        publication_id: &'a str,
    ) -> BoxFuture<'a, Result<(), TaskAuthorityError>>;
}

pub struct TaskOperations {
    states: Arc<dyn TaskStates>,
    peers: Arc<dyn Peers>,
    grants: Option<Arc<dyn AgentGrants>>,
}

impl TaskOperations {
    pub fn new(
        states: Arc<dyn TaskStates>,
        peers: Arc<dyn Peers>,
        grants: Option<Arc<dyn AgentGrants>>,
    ) -> Self {
        Self {
            states,
            peers,
            grants,
        }
    }

    pub async fn get(&self, task: &RemoteTask) -> Result<Task, AgentFailure> {
        self.perform(task, false, false).await
    }

    pub async fn cancel(&self, task: &RemoteTask) -> Result<Task, AgentFailure> {
        self.perform(task, true, false).await
    }

    pub(crate) async fn perform(
        &self,
        task: &RemoteTask,
        cancel_task: bool,
        monitor: bool,
    ) -> Result<Task, AgentFailure> {
        let Some(agent_def) = task.definition.agent.as_ref() else {
            return Err(AgentFailure::Internal);
        };
        if task.definition.project_id != task.project_id {
            return Err(AgentFailure::Internal);
        }
        let mut credential = self.credential(task).await?;
        let peer_res = self.peers.open(agent_def, &credential, !monitor).await;
        credential.fill(0);
        let peer = peer_res.map_err(|_| AgentFailure::Internal)?;
        let record = TaskRecord {
            id: task.id.clone(),
            upstream_id: task.upstream_id.clone(),
            context_id: String::new(),
            revision_id: task.revision_id.clone(),
            binding: task.binding.clone(),
        };
        perform_task(&*self.states, &*peer, &record, None, cancel_task, monitor).await
    }

    async fn credential(&self, task: &RemoteTask) -> Result<Vec<u8>, AgentFailure> {
        let Some(agent_def) = task.definition.agent.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        if agent_def.oauth.is_none() && task.binding.is_empty() {
            return Ok(Vec::new());
        }
        if agent_def.oauth.is_none() || task.binding.is_empty() {
            return Err(AgentFailure::Credential);
        }
        let Some(grants) = self.grants.as_ref() else {
            return Err(AgentFailure::Credential);
        };
        grants
            .resolve_agent_task(
                &task.binding,
                &task.publication_id,
                &task.project_id,
                &task.revision_id,
                agent_def,
            )
            .await
            .map_err(|_| AgentFailure::Credential)
    }
}

pub struct TaskMonitor {
    store: Arc<dyn MonitorTasks>,
    operations: Arc<TaskOperations>,
    authority: Arc<dyn TaskAuthority>,
    cursor: String,
    horizon: String,
}

impl TaskMonitor {
    pub fn new(
        store: Arc<dyn MonitorTasks>,
        operations: Arc<TaskOperations>,
        authority: Arc<dyn TaskAuthority>,
    ) -> Self {
        Self {
            store,
            operations,
            authority,
            cursor: String::new(),
            horizon: String::new(),
        }
    }

    pub async fn run(&mut self, mut shutdown: watch::Receiver<bool>) {
        let workers = Arc::new(Semaphore::new(MONITOR_MAX_WORKERS));
        let mut outstanding = JoinSet::new();
        let mut ticker = tokio::time::interval(MONITOR_POLL_INTERVAL);
        ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        loop {
            self.poll(&workers, &mut outstanding).await;
            while outstanding.try_join_next().is_some() {}
            tokio::select! {
                _ = shutdown.changed() => {
                    if *shutdown.borrow() {
                        break;
                    }
                }
                _ = ticker.tick() => {}
            }
        }
        while outstanding.join_next().await.is_some() {}
    }

    pub async fn poll_once(&mut self) {
        let workers = Arc::new(Semaphore::new(MONITOR_MAX_WORKERS));
        let mut outstanding = JoinSet::new();
        self.poll(&workers, &mut outstanding).await;
        while outstanding.join_next().await.is_some() {}
    }

    async fn poll(&mut self, workers: &Arc<Semaphore>, outstanding: &mut JoinSet<()>) {
        if self.horizon.is_empty() {
            match self.store.horizon().await {
                Ok(h) if h.is_empty() => return,
                Ok(h) => self.horizon = h,
                Err(_) => {
                    warn!("agent task monitor could not read tasks");
                    return;
                }
            }
        }
        while self.poll_page(workers, outstanding).await {}
    }

    async fn poll_page(&mut self, workers: &Arc<Semaphore>, outstanding: &mut JoinSet<()>) -> bool {
        let Ok(page) = self.store.page(&self.cursor, &self.horizon).await else {
            warn!("agent task monitor could not read tasks");
            return false;
        };
        let page_len = page.len();
        for task in page {
            let now = Utc::now();
            let within_time =
                now < task.deadline && task.caller_expires_at.is_none_or(|exp| now < exp);
            if within_time {
                match self.authorize(&task).await {
                    Ok(()) | Err(TaskAuthorityError::StaleAuthority) => {
                        self.cursor = task.id;
                        continue;
                    }
                    Err(TaskAuthorityError::Denied) => {}
                }
            }
            let Ok(permit) = Arc::clone(workers).try_acquire_owned() else {
                return false;
            };
            let claim_result = self.store.claim(&task.id).await;
            self.cursor.clone_from(&task.id);
            match claim_result {
                Ok(true) => {
                    let operations = Arc::clone(&self.operations);
                    outstanding.spawn(async move {
                        let _permit = permit;
                        cancel_remote_task(&operations, &task).await;
                    });
                }
                Ok(false) => drop(permit),
                Err(_) => {
                    drop(permit);
                    warn!("agent task monitor could not claim a task");
                }
            }
        }
        if page_len < MONITOR_PAGE_SIZE {
            self.cursor.clear();
            self.horizon.clear();
            return false;
        }
        true
    }

    async fn authorize(&self, task: &RemoteTask) -> Result<(), TaskAuthorityError> {
        self.authority.authorize_agent_task(
            &task.key_id,
            &task.project_id,
            &task.publication_id,
            &task.revision_id,
            &task.workload_revision,
            task.caller_expires_at,
        )?;
        if task.delegation.is_empty() {
            return Ok(());
        }
        self.authority
            .authorize_delegated_agent_task(
                &task.delegation,
                &task.key_id,
                &task.project_id,
                &task.publication_id,
            )
            .await
    }
}

async fn cancel_remote_task(operations: &TaskOperations, task: &RemoteTask) {
    let result = tokio::time::timeout(CANCEL_TIMEOUT, operations.perform(task, true, true)).await;
    if !matches!(result, Ok(Ok(_))) {
        let recorded = tokio::time::timeout(
            FALLBACK_RECORD_TIMEOUT,
            operations
                .states
                .record_state(&task.id, TaskStateRecord::Unknown),
        )
        .await;
        if !matches!(recorded, Ok(Ok(()) | Err(TaskError::NotFound))) {
            warn!("agent task monitor could not record task state");
        }
    }
}
