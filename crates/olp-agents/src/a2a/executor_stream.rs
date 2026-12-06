use std::collections::BTreeMap;
use std::sync::Arc;
use std::time::Duration;

use olp_domain::agent::Revision as AgentRevision;
use tokio::sync::mpsc;

use super::executor::{AgentCall, AgentFailure};
use super::executor_helpers::PreparedSend;
use super::peers::{EventReceiver, Peer, PeerError};
use super::protocol::{CancelTaskRequest, GetTaskRequest, StreamEvent, Task, public_task};
use super::tasks::{
    SendOutcome, TaskDispatch, TaskError, TaskRecord, TaskStateRecord, TaskStates, TaskStore,
};

const REVALIDATE_INTERVAL: Duration = Duration::from_secs(5);
const SETTLE_TIMEOUT: Duration = Duration::from_secs(5);

pub(crate) async fn perform_task(
    store: &dyn TaskStates,
    peer: &dyn Peer,
    task: &TaskRecord,
    history_length: Option<i32>,
    cancel_task: bool,
    terminal_only: bool,
) -> Result<Task, AgentFailure> {
    if cancel_task {
        match store.record_state(&task.id, TaskStateRecord::Unknown).await {
            Ok(()) | Err(TaskError::NotFound) => {}
            Err(_) => return Err(AgentFailure::Internal),
        }
    }
    let remote = if cancel_task {
        let req = CancelTaskRequest {
            id: task.upstream_id.clone(),
            tenant: String::new(),
            metadata: BTreeMap::new(),
        };
        match peer.cancel(&req).await {
            Ok(t) => t,
            Err(PeerError::TaskNotCancelable) if terminal_only => peer
                .get(&GetTaskRequest {
                    id: task.upstream_id.clone(),
                    history_length: Some(0),
                    tenant: String::new(),
                })
                .await
                .map_err(|_| AgentFailure::Internal)?,
            Err(_) => return Err(AgentFailure::Internal),
        }
    } else {
        peer.get(&GetTaskRequest {
            id: task.upstream_id.clone(),
            history_length,
            tenant: String::new(),
        })
        .await
        .map_err(|_| AgentFailure::Internal)?
    };
    if remote.id != task.upstream_id {
        return Err(AgentFailure::Internal);
    }
    let state = TaskStateRecord::from_protocol_state(&remote.status.state);
    if terminal_only && !state.is_terminal() {
        return Err(AgentFailure::Internal);
    }
    tokio::time::timeout(SETTLE_TIMEOUT, store.record_state(&task.id, state))
        .await
        .map_err(|_| AgentFailure::Internal)?
        .map_err(|_| AgentFailure::Internal)?;
    Ok(public_task(&remote, &task.id))
}

#[allow(
    clippy::too_many_arguments,
    reason = "Stream forwarding threads task identity, call revalidator, upstream receiver, and downstream sender"
)]
pub(crate) async fn forward_stream(
    tasks: Arc<dyn TaskStore>,
    call: AgentCall,
    revision: AgentRevision,
    upstream_id: String,
    context_id: String,
    public_id: String,
    mut upstream_rx: EventReceiver,
    downstream_tx: mpsc::Sender<Result<StreamEvent, AgentFailure>>,
) {
    let mut ticker = tokio::time::interval(REVALIDATE_INTERVAL);
    ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    ticker.tick().await;
    loop {
        tokio::select! {
            _ = ticker.tick() => {
                if !call.authorized(&revision).await {
                    let _ = downstream_tx.send(Err(AgentFailure::Revoked)).await;
                    return;
                }
            }
            maybe = upstream_rx.recv() => {
                let Some(item) = maybe else {
                    return;
                };
                if !call.authorized(&revision).await {
                    let _ = downstream_tx.send(Err(AgentFailure::Revoked)).await;
                    return;
                }
                let event = match item {
                    Ok(ev) => ev,
                    Err(err) => {
                        let _ = downstream_tx.send(Err(execution_error(&err))).await;
                        return;
                    }
                };
                match validate_and_record_event(
                    &*tasks,
                    &call,
                    &revision,
                    &upstream_id,
                    &context_id,
                    &public_id,
                    &event,
                )
                .await
                {
                    Ok(public_event) => {
                        if downstream_tx.send(Ok(public_event)).await.is_err() {
                            return;
                        }
                    }
                    Err(err) => {
                        let _ = downstream_tx.send(Err(err)).await;
                        return;
                    }
                }
            }
        }
    }
}

pub(crate) async fn validate_and_record_event(
    tasks: &dyn TaskStore,
    call: &AgentCall,
    revision: &AgentRevision,
    upstream_id: &str,
    context_id: &str,
    public_id: &str,
    event: &StreamEvent,
) -> Result<StreamEvent, AgentFailure> {
    if !event.valid_initial(true) || !event.matches_upstream(upstream_id, context_id) {
        return Err(AgentFailure::InvalidStream);
    }
    if !call.authorized(revision).await {
        return Err(AgentFailure::Revoked);
    }
    if matches!(event, StreamEvent::Task(_) | StreamEvent::StatusUpdate(_))
        && tasks
            .record_state(public_id, task_event_state(event))
            .await
            .is_err()
    {
        return Err(AgentFailure::Internal);
    }
    Ok(event.with_public_id(public_id))
}

pub(crate) fn accepted_outcome(
    event: &StreamEvent,
    prepared: &PreparedSend,
    streaming: bool,
) -> Option<SendOutcome> {
    if !streaming {
        let (id, context_id) = match event {
            StreamEvent::Task(t) if !t.id.is_empty() && !t.context_id.is_empty() => {
                (t.id.clone(), t.context_id.clone())
            }
            StreamEvent::Message(m) if !m.id.is_empty() => {
                (m.task_id.clone(), m.context_id.clone())
            }
            _ => return None,
        };
        if !prepared.expected_upstream_id.is_empty() && id != prepared.expected_upstream_id {
            return None;
        }
        return Some(SendOutcome {
            upstream_id: id,
            context_id,
            state: task_event_state(event),
        });
    }
    if !event.valid_initial(true) {
        return None;
    }
    let expected_context = prepared
        .params
        .message
        .as_ref()
        .map_or("", |m| m.context_id.as_str());
    if !prepared.expected_upstream_id.is_empty()
        && !event.matches_upstream(&prepared.expected_upstream_id, expected_context)
    {
        return None;
    }
    let (tid, cid) = event.task_info();
    Some(SendOutcome {
        upstream_id: tid.to_owned(),
        context_id: cid.to_owned(),
        state: task_event_state(event),
    })
}

fn task_event_state(event: &StreamEvent) -> TaskStateRecord {
    match event {
        StreamEvent::Task(t) => TaskStateRecord::from_protocol_state(&t.status.state),
        StreamEvent::StatusUpdate(u) => TaskStateRecord::from_protocol_state(&u.status.state),
        StreamEvent::Message(_) | StreamEvent::ArtifactUpdate(_) => TaskStateRecord::Active,
    }
}

pub(crate) async fn settle_send(
    dispatch: &dyn TaskDispatch,
    outcome: SendOutcome,
) -> Result<String, TaskError> {
    tokio::time::timeout(SETTLE_TIMEOUT, dispatch.settle(outcome))
        .await
        .map_err(|_| TaskError::Conflict)?
}

pub(crate) fn execution_error(err: &PeerError) -> AgentFailure {
    match err {
        PeerError::StreamSize => AgentFailure::StreamSize,
        PeerError::InvalidStream => AgentFailure::InvalidStream,
        PeerError::Credential
        | PeerError::Card(_)
        | PeerError::TaskNotCancelable
        | PeerError::Transport(_) => AgentFailure::Internal,
    }
}
