use std::collections::BTreeMap;

use serde::{Deserialize, Serialize};
use serde_json::Value;

pub use super::card::{
    A2A_PROTOCOL_VERSION, A2A_SPEC_VERSION, A2A_TRANSPORT_JSONRPC, AgentCapabilities, AgentCard,
    AgentInterface, AgentSkill, HttpAuthSecurityScheme, MAX_A2A_RPC_BYTES, SecurityRequirement,
    SecuritySchemeEnvelope, SecurityScopeList, normalize_protocol_version, request_protocol,
    supported_protocol,
};

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub enum MessageRole {
    #[default]
    #[serde(rename = "")]
    Unspecified,
    #[serde(rename = "ROLE_USER", alias = "user")]
    User,
    #[serde(rename = "ROLE_AGENT", alias = "agent")]
    Agent,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub enum TaskState {
    #[default]
    #[serde(rename = "")]
    Unspecified,
    #[serde(rename = "TASK_STATE_SUBMITTED", alias = "submitted")]
    Submitted,
    #[serde(rename = "TASK_STATE_WORKING", alias = "working")]
    Working,
    #[serde(rename = "TASK_STATE_INPUT_REQUIRED", alias = "input-required")]
    InputRequired,
    #[serde(rename = "TASK_STATE_COMPLETED", alias = "completed")]
    Completed,
    #[serde(rename = "TASK_STATE_CANCELED", alias = "canceled")]
    Canceled,
    #[serde(rename = "TASK_STATE_FAILED", alias = "failed")]
    Failed,
    #[serde(rename = "TASK_STATE_REJECTED", alias = "rejected")]
    Rejected,
    #[serde(rename = "TASK_STATE_AUTH_REQUIRED", alias = "auth-required")]
    AuthRequired,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Part {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub raw: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub data: Option<Value>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub url: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub filename: String,
    #[serde(
        default,
        rename = "mediaType",
        skip_serializing_if = "String::is_empty"
    )]
    pub media_type: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
}

impl Part {
    pub fn text(value: impl Into<String>) -> Self {
        Self {
            text: Some(value.into()),
            ..Self::default()
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Message {
    #[serde(rename = "messageId")]
    pub id: String,
    #[serde(
        default,
        rename = "contextId",
        skip_serializing_if = "String::is_empty"
    )]
    pub context_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub extensions: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
    #[serde(default)]
    pub parts: Vec<Part>,
    #[serde(
        default,
        rename = "referenceTaskIds",
        skip_serializing_if = "Vec::is_empty"
    )]
    pub reference_tasks: Vec<String>,
    pub role: MessageRole,
    #[serde(default, rename = "taskId", skip_serializing_if = "String::is_empty")]
    pub task_id: String,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct TaskStatus {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub message: Option<Message>,
    pub state: TaskState,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timestamp: Option<String>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Artifact {
    #[serde(rename = "artifactId")]
    pub id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub description: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub extensions: Vec<String>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub name: String,
    #[serde(default)]
    pub parts: Vec<Part>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct Task {
    pub id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub artifacts: Vec<Artifact>,
    #[serde(rename = "contextId")]
    pub context_id: String,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub history: Vec<Message>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
    pub status: TaskStatus,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct TaskStatusUpdateEvent {
    #[serde(rename = "contextId")]
    pub context_id: String,
    pub status: TaskStatus,
    #[serde(rename = "taskId")]
    pub task_id: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct TaskArtifactUpdateEvent {
    #[serde(default, skip_serializing_if = "is_false")]
    pub append: bool,
    pub artifact: Artifact,
    #[serde(rename = "contextId")]
    pub context_id: String,
    #[serde(default, rename = "lastChunk", skip_serializing_if = "is_false")]
    pub last_chunk: bool,
    #[serde(rename = "taskId")]
    pub task_id: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub enum StreamEvent {
    #[serde(rename = "task")]
    Task(Task),
    #[serde(rename = "message")]
    Message(Message),
    #[serde(rename = "statusUpdate")]
    StatusUpdate(TaskStatusUpdateEvent),
    #[serde(rename = "artifactUpdate")]
    ArtifactUpdate(TaskArtifactUpdateEvent),
}

impl StreamEvent {
    pub fn task_info(&self) -> (&str, &str) {
        match self {
            Self::Task(t) => (&t.id, &t.context_id),
            Self::Message(m) => (&m.task_id, &m.context_id),
            Self::StatusUpdate(u) => (&u.task_id, &u.context_id),
            Self::ArtifactUpdate(a) => (&a.task_id, &a.context_id),
        }
    }

    pub fn valid_initial(&self, continuation: bool) -> bool {
        match self {
            Self::Task(t) => !t.id.is_empty() && !t.context_id.is_empty(),
            Self::Message(m) => {
                !m.id.is_empty() && (m.task_id.is_empty() == m.context_id.is_empty())
            }
            Self::StatusUpdate(u) => {
                continuation && !u.task_id.is_empty() && !u.context_id.is_empty()
            }
            Self::ArtifactUpdate(a) => {
                continuation && !a.task_id.is_empty() && !a.context_id.is_empty()
            }
        }
    }

    pub fn matches_upstream(&self, upstream_id: &str, context_id: &str) -> bool {
        let (tid, cid) = self.task_info();
        tid == upstream_id && cid == context_id
    }

    pub fn with_public_id(&self, public_id: &str) -> Self {
        match self {
            Self::Task(t) => Self::Task(public_task(t, public_id)),
            Self::Message(m) => Self::Message(public_message(m, public_id)),
            Self::StatusUpdate(u) => Self::StatusUpdate(TaskStatusUpdateEvent {
                task_id: public_id.to_owned(),
                context_id: public_id.to_owned(),
                metadata: u.metadata.clone(),
                status: TaskStatus {
                    state: u.status.state.clone(),
                    message: u
                        .status
                        .message
                        .as_ref()
                        .map(|m| public_message(m, public_id)),
                    timestamp: u.status.timestamp.clone(),
                },
            }),
            Self::ArtifactUpdate(a) => Self::ArtifactUpdate(TaskArtifactUpdateEvent {
                task_id: public_id.to_owned(),
                context_id: public_id.to_owned(),
                artifact: a.artifact.clone(),
                append: a.append,
                last_chunk: a.last_chunk,
                metadata: a.metadata.clone(),
            }),
        }
    }
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct SendMessageConfig {
    #[serde(
        default,
        rename = "acceptedOutputModes",
        skip_serializing_if = "Vec::is_empty"
    )]
    pub accepted_output_modes: Vec<String>,
    #[serde(
        default,
        rename = "returnImmediately",
        skip_serializing_if = "is_false"
    )]
    pub return_immediately: bool,
    #[serde(
        default,
        rename = "historyLength",
        skip_serializing_if = "Option::is_none"
    )]
    pub history_length: Option<i32>,
    #[serde(
        default,
        rename = "taskPushNotificationConfig",
        skip_serializing_if = "Option::is_none"
    )]
    pub push_config: Option<Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct SendMessageRequest {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tenant: String,
    #[serde(
        default,
        rename = "configuration",
        skip_serializing_if = "Option::is_none"
    )]
    pub config: Option<SendMessageConfig>,
    pub message: Option<Message>,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct GetTaskRequest {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tenant: String,
    pub id: String,
    #[serde(
        default,
        rename = "historyLength",
        skip_serializing_if = "Option::is_none"
    )]
    pub history_length: Option<i32>,
}

#[derive(Debug, Clone, Default, PartialEq, Serialize, Deserialize)]
pub struct CancelTaskRequest {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tenant: String,
    pub id: String,
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub metadata: BTreeMap<String, Value>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct SubscribeToTaskRequest {
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub tenant: String,
    pub id: String,
}

pub fn public_message(message: &Message, id: &str) -> Message {
    Message {
        id: message.id.clone(),
        context_id: if message.context_id.is_empty() {
            String::new()
        } else {
            id.to_owned()
        },
        extensions: message.extensions.clone(),
        metadata: message.metadata.clone(),
        parts: message.parts.clone(),
        reference_tasks: Vec::new(),
        role: message.role.clone(),
        task_id: if message.task_id.is_empty() {
            String::new()
        } else {
            id.to_owned()
        },
    }
}

pub fn public_task(task: &Task, id: &str) -> Task {
    Task {
        id: id.to_owned(),
        context_id: id.to_owned(),
        artifacts: task.artifacts.clone(),
        history: task.history.iter().map(|m| public_message(m, id)).collect(),
        metadata: task.metadata.clone(),
        status: TaskStatus {
            state: task.status.state.clone(),
            message: task.status.message.as_ref().map(|m| public_message(m, id)),
            timestamp: task.status.timestamp.clone(),
        },
    }
}

#[allow(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde skip_serializing_if"
)]
const fn is_false(v: &bool) -> bool {
    !*v
}
