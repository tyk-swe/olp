use std::sync::Arc;
use std::time::Duration;

use olp_domain::agent::Definition as AgentDefinition;
use olp_platform::egress::{FingerprintConfig, Policy as EgressPolicy};
use thiserror::Error;
use tokio::sync::mpsc;

use crate::auth::BoxFuture;
use crate::mcp::executor::CredentialLoader;

use super::peers_http::HttpPeer;
pub use super::peers_http::load_card;
use super::protocol::{
    AgentCard, CancelTaskRequest, GetTaskRequest, SendMessageRequest, StreamEvent,
    SubscribeToTaskRequest, Task, supported_protocol,
};

pub type EventReceiver = mpsc::Receiver<Result<StreamEvent, PeerError>>;

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum PeerError {
    #[error("agent credential unavailable")]
    Credential,
    #[error("agent card unavailable: {0}")]
    Card(String),
    #[error("task not cancelable")]
    TaskNotCancelable,
    #[error("invalid upstream stream")]
    InvalidStream,
    #[error("stream event exceeds one MiB")]
    StreamSize,
    #[error("upstream peer error: {0}")]
    Transport(String),
}

pub trait Peer: Send + Sync {
    fn streaming(&self) -> bool;

    fn send<'a>(
        &'a self,
        request: &'a SendMessageRequest,
        capability: &'a str,
    ) -> BoxFuture<'a, Result<StreamEvent, PeerError>>;

    fn stream(
        &self,
        request: SendMessageRequest,
        capability: String,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>>;

    fn get<'a>(&'a self, request: &'a GetTaskRequest) -> BoxFuture<'a, Result<Task, PeerError>>;

    fn cancel<'a>(
        &'a self,
        request: &'a CancelTaskRequest,
    ) -> BoxFuture<'a, Result<Task, PeerError>>;

    fn subscribe(
        &self,
        request: SubscribeToTaskRequest,
    ) -> BoxFuture<'_, Result<EventReceiver, PeerError>>;
}

pub trait Peers: Send + Sync {
    fn card<'a>(
        &'a self,
        definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<AgentCard, PeerError>>;

    fn open<'a>(
        &'a self,
        definition: &'a AgentDefinition,
        oauth: &'a [u8],
        validate_card: bool,
    ) -> BoxFuture<'a, Result<Box<dyn Peer>, PeerError>>;
}

pub struct HttpPeers {
    policy: EgressPolicy,
    credentials: Option<Arc<dyn CredentialLoader>>,
}

impl HttpPeers {
    pub fn new(policy: EgressPolicy, credentials: Option<Arc<dyn CredentialLoader>>) -> Self {
        Self {
            policy,
            credentials,
        }
    }

    pub async fn validate_card(&self, definition: &AgentDefinition) -> Result<(), PeerError> {
        self.card(definition).await.map(|_| ())
    }

    async fn resolve_credential(
        &self,
        definition: &AgentDefinition,
        oauth: &[u8],
    ) -> Result<Vec<u8>, PeerError> {
        if !oauth.is_empty() {
            return Ok(oauth.to_vec());
        }
        if definition.oauth.is_some() {
            return Ok(Vec::new());
        }
        let Some(cred_id) = definition.credential_id.as_deref() else {
            return Ok(Vec::new());
        };
        let Some(loader) = self.credentials.as_ref() else {
            return Err(PeerError::Credential);
        };
        let cred = loader
            .load(cred_id)
            .await
            .map_err(|_| PeerError::Credential)?;
        if cred.is_empty() {
            return Err(PeerError::Credential);
        }
        Ok(cred)
    }
}

impl Peers for HttpPeers {
    fn card<'a>(
        &'a self,
        definition: &'a AgentDefinition,
    ) -> BoxFuture<'a, Result<AgentCard, PeerError>> {
        Box::pin(async move {
            let mut cred = self.resolve_credential(definition, &[]).await?;
            let result = load_card(&self.policy, definition, &cred).await;
            cred.fill(0);
            result
        })
    }

    fn open<'a>(
        &'a self,
        definition: &'a AgentDefinition,
        oauth: &'a [u8],
        validate_card: bool,
    ) -> BoxFuture<'a, Result<Box<dyn Peer>, PeerError>> {
        Box::pin(async move {
            if !supported_protocol(&definition.protocol) {
                return Err(PeerError::Transport("unsupported protocol".to_owned()));
            }
            if definition.oauth.is_some() && oauth.is_empty() {
                return Err(PeerError::Credential);
            }
            self.policy
                .validate_endpoint(&definition.endpoint)
                .map_err(|e| PeerError::Transport(e.to_string()))?;
            let mut cred = self.resolve_credential(definition, oauth).await?;
            let streaming = if validate_card {
                match load_card(&self.policy, definition, &cred).await {
                    Ok(card) => card.capabilities.streaming,
                    Err(err) => {
                        cred.fill(0);
                        return Err(err);
                    }
                }
            } else {
                false
            };
            let client = match self.policy.build_client(
                &FingerprintConfig::default(),
                None,
                &[],
                Some(Duration::from_secs(30)),
            ) {
                Ok(c) => c,
                Err(err) => {
                    cred.fill(0);
                    return Err(PeerError::Transport(err.to_string()));
                }
            };
            let token = String::from_utf8(cred).map_err(|_| PeerError::Credential)?;
            Ok(Box::new(HttpPeer::new(
                client,
                definition.endpoint.clone(),
                token,
                streaming,
            )) as Box<dyn Peer>)
        })
    }
}
