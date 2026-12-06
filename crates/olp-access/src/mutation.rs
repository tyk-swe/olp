use serde::Serialize;
use sqlx::{Postgres, Transaction};

use crate::audit::{AuditTarget, audit_for_project};
use crate::authz::Principal;
use crate::error::AccessError;
use crate::http_guard::RequestMeta;
use crate::replay::{check_replay, complete_replay};
use crate::reply::{RawReply, Reply};
use crate::server::{AccessServer, BoxFuture};

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct AuditEvent {
    pub action: String,
    pub resource: String,
    pub id: String,
    pub project_id: Option<String>,
    pub failed: bool,
}

impl AuditEvent {
    pub fn success(
        action: impl Into<String>,
        resource: impl Into<String>,
        id: impl Into<String>,
    ) -> Self {
        Self {
            action: action.into(),
            resource: resource.into(),
            id: id.into(),
            project_id: None,
            failed: false,
        }
    }

    pub fn failure(
        action: impl Into<String>,
        resource: impl Into<String>,
        id: impl Into<String>,
    ) -> Self {
        Self {
            action: action.into(),
            resource: resource.into(),
            id: id.into(),
            project_id: None,
            failed: true,
        }
    }

    pub fn with_project(mut self, project_id: Option<String>) -> Self {
        self.project_id = project_id;
        self
    }

    pub fn is_empty(&self) -> bool {
        self.action.is_empty()
            && self.resource.is_empty()
            && self.id.is_empty()
            && self.project_id.is_none()
            && !self.failed
    }
}

pub enum PreflightOutcome<T> {
    Proceed(T),
    Replayed(RawReply),
}

pub fn unlocked<'a>(
    _tx: &'a mut Transaction<'_, Postgres>,
    _principal: &'a Principal,
) -> BoxFuture<'a, Result<(), AccessError>> {
    Box::pin(async { Ok(()) })
}

impl AccessServer {
    async fn begin_mutation(
        &self,
        meta: &RequestMeta,
    ) -> Result<(Transaction<'_, Postgres>, Principal), AccessError> {
        let Some(requirement) = meta.requirement.as_ref() else {
            return Err(AccessError::Unexpected("unadmitted_secured_route"));
        };
        let mut tx = self.begin_installation_lock().await?;
        let principal = self
            .authenticate_tx(&mut tx, &meta.method, &meta.headers)
            .await?;
        requirement.admits(&principal)?;
        Ok((tx, principal))
    }

    async fn record_event(
        &self,
        meta: &RequestMeta,
        tx: &mut Transaction<'_, Postgres>,
        principal: &Principal,
        event: &AuditEvent,
    ) -> Result<(), AccessError> {
        if event.is_empty() {
            return Ok(());
        }
        let outcome = if event.failed { "failure" } else { "success" };
        audit_for_project(
            tx,
            meta,
            &principal.actor(),
            AuditTarget {
                action: &event.action,
                resource: &event.resource,
                id: &event.id,
                outcome,
                project_id: event.project_id.as_deref(),
            },
        )
        .await
    }

    pub async fn mutate<I, T, R, L, A>(
        &self,
        meta: &RequestMeta,
        input: &I,
        lock: L,
        apply: A,
    ) -> Result<RawReply, AccessError>
    where
        I: Serialize + Sync,
        T: Send,
        R: Serialize + Send,
        L: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
        ) -> BoxFuture<'a, Result<T, AccessError>>,
        A: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
            T,
        ) -> BoxFuture<'a, Result<(Reply<R>, AuditEvent), AccessError>>,
    {
        let (mut tx, principal) = self.begin_mutation(meta).await?;
        let current = lock(&mut tx, &principal).await?;
        let (claim, replayed) = check_replay(
            self.auth_key(),
            self.key_ring(),
            self.installation(),
            meta,
            &mut tx,
            &principal,
            input,
        )
        .await?;
        if let Some(reply) = replayed {
            tx.commit().await?;
            return Ok(reply);
        }
        let (reply, event) = apply(&mut tx, &principal, current).await?;
        self.record_event(meta, &mut tx, &principal, &event).await?;
        let raw = reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
        complete_replay(self.key_ring(), self.installation(), &mut tx, &claim, &raw).await?;
        tx.commit().await?;
        Ok(raw)
    }

    pub async fn remove<I, T, R, L, A>(
        &self,
        meta: &RequestMeta,
        input: &I,
        lock: L,
        apply: A,
    ) -> Result<RawReply, AccessError>
    where
        I: Serialize + Sync,
        T: Send,
        R: Serialize + Send,
        L: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
        ) -> BoxFuture<'a, Result<T, AccessError>>,
        A: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
            T,
        ) -> BoxFuture<'a, Result<(Reply<R>, AuditEvent), AccessError>>,
    {
        let (mut tx, principal) = self.begin_mutation(meta).await?;
        let (claim, replayed) = check_replay(
            self.auth_key(),
            self.key_ring(),
            self.installation(),
            meta,
            &mut tx,
            &principal,
            input,
        )
        .await?;
        if let Some(reply) = replayed {
            tx.commit().await?;
            return Ok(reply);
        }
        let current = lock(&mut tx, &principal).await?;
        let (reply, event) = apply(&mut tx, &principal, current).await?;
        self.record_event(meta, &mut tx, &principal, &event).await?;
        let raw = reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
        complete_replay(self.key_ring(), self.installation(), &mut tx, &claim, &raw).await?;
        tx.commit().await?;
        Ok(raw)
    }

    pub async fn transact<T, R, L, A>(
        &self,
        meta: &RequestMeta,
        lock: L,
        apply: A,
    ) -> Result<RawReply, AccessError>
    where
        T: Send,
        R: Serialize + Send,
        L: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
        ) -> BoxFuture<'a, Result<T, AccessError>>,
        A: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
            T,
        ) -> BoxFuture<'a, Result<(Reply<R>, AuditEvent), AccessError>>,
    {
        let (mut tx, principal) = self.begin_mutation(meta).await?;
        let current = lock(&mut tx, &principal).await?;
        let (reply, event) = apply(&mut tx, &principal, current).await?;
        self.record_event(meta, &mut tx, &principal, &event).await?;
        let raw = reply
            .into_raw()
            .map_err(|_| AccessError::Unexpected("reply_marshal_failed"))?;
        tx.commit().await?;
        Ok(raw)
    }

    pub async fn preflight<I, T, L>(
        &self,
        meta: &RequestMeta,
        input: &I,
        lock: L,
    ) -> Result<PreflightOutcome<T>, AccessError>
    where
        I: Serialize + Sync,
        T: Send,
        L: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
        ) -> BoxFuture<'a, Result<T, AccessError>>,
    {
        let (mut tx, principal) = self.begin_mutation(meta).await?;
        let current = lock(&mut tx, &principal).await?;
        let (_claim, replayed) = check_replay(
            self.auth_key(),
            self.key_ring(),
            self.installation(),
            meta,
            &mut tx,
            &principal,
            input,
        )
        .await?;
        if let Some(reply) = replayed {
            tx.commit().await?;
            return Ok(PreflightOutcome::Replayed(reply));
        }
        drop(tx);
        Ok(PreflightOutcome::Proceed(current))
    }

    pub async fn run<T, F>(&self, meta: &RequestMeta, step: F) -> Result<T, AccessError>
    where
        T: Send,
        F: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
            &'a Principal,
        ) -> BoxFuture<'a, Result<(T, AuditEvent), AccessError>>,
    {
        let (mut tx, principal) = self.begin_mutation(meta).await?;
        let (result, event) = step(&mut tx, &principal).await?;
        self.record_event(meta, &mut tx, &principal, &event).await?;
        tx.commit().await?;
        Ok(result)
    }

    pub async fn serialize<T, F>(&self, step: F) -> Result<T, AccessError>
    where
        T: Send,
        F: for<'a> FnOnce(
            &'a mut Transaction<'_, Postgres>,
        ) -> BoxFuture<'a, Result<(T, bool), AccessError>>,
    {
        let mut tx = self.begin_installation_lock().await?;
        let (result, should_commit) = step(&mut tx).await?;
        if should_commit {
            tx.commit().await?;
        }
        Ok(result)
    }
}
