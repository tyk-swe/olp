use std::sync::Arc;
use std::time::Instant;

use olp_platform::database::RuntimeChangeListener;
use olp_platform::secrets::SealPurpose;
use olp_routing::Eligibility;
use sqlx::PgPool;
use tokio::sync::{Notify, watch};
use tracing::warn;
use uuid::Uuid;

use crate::credentials::{
    BoxFuture, Credentials, read_external_references, read_grant_generations, read_ineligible,
    read_sealed_secret,
};
use crate::error::RuntimeError;
use crate::manager::RuntimeManager;
use crate::replica::POLL_INTERVAL;
use crate::snapshot::RuntimeSnapshot;

impl Credentials for RuntimeManager {
    fn eligibility(&self, credential_id: &str) -> Eligibility {
        let state = self.authority.load();
        if state.is_stale(Instant::now()) {
            return Eligibility::StaleAuthority;
        }
        if let Some(&elig) = state.ineligible.get(credential_id)
            && !elig.is_eligible()
        {
            return elig;
        }
        let (known, available) = self.external.available(credential_id);
        if known && !available {
            return Eligibility::ExternalUnavailable;
        }
        Eligibility::Eligible
    }

    fn secret<'a>(
        &'a self,
        release: Option<&'a RuntimeSnapshot>,
        credential_id: &'a str,
    ) -> BoxFuture<'a, Result<(Vec<u8>, i64), RuntimeError>> {
        Box::pin(async move {
            let elig = self.eligibility(credential_id);
            if !elig.is_eligible() {
                return Err(RuntimeError::credential_unavailable(format!(
                    "credential {credential_id}: {}",
                    elig.as_str()
                )));
            }
            if let Some(rel) = release
                && let Some(reference) = rel.reference(credential_id)
            {
                let value = self
                    .external
                    .read(self.external_secrets.as_deref(), credential_id, reference)
                    .await?;
                return Ok((value, 0));
            }
            if let Ok(grants) = self.grants.read()
                && let Some(grant) = grants.get(credential_id)
            {
                return Ok((grant.secret.clone(), grant.generation));
            }
            if let Some(rel) = release
                && let Some(secret) = rel.credential(credential_id)
            {
                return Ok((secret.to_vec(), 0));
            }
            self.secret_from_storage(credential_id).await
        })
    }

    fn network_secret<'a>(
        &'a self,
        release: Option<&'a RuntimeSnapshot>,
        provider_id: &'a str,
        credential_id: &'a str,
    ) -> BoxFuture<'a, Result<Vec<u8>, RuntimeError>> {
        Box::pin(async move {
            let elig = self.eligibility(credential_id);
            if !elig.is_eligible() {
                return Err(RuntimeError::credential_unavailable(format!(
                    "network credential {credential_id}: {}",
                    elig.as_str()
                )));
            }
            if let Some(rel) = release
                && let Some(secret) = rel.credential(credential_id)
            {
                return Ok(secret.to_vec());
            }
            self.network_secret_from_storage(provider_id, credential_id)
                .await
        })
    }
}

impl RuntimeManager {
    async fn secret_from_storage(
        &self,
        credential_id: &str,
    ) -> Result<(Vec<u8>, i64), RuntimeError> {
        let (Some(keys), Some(pool)) = (self.keys.as_deref(), self.pool.as_ref()) else {
            return Err(RuntimeError::credential_unavailable(format!(
                "credential {credential_id} is not installed"
            )));
        };
        let cid = Uuid::parse_str(credential_id)
            .map_err(|_| RuntimeError::credential_unavailable("invalid credential id"))?;
        let mut tx = pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *tx)
            .await?;
        let inelig = read_ineligible(&mut *tx, Some(&[cid])).await?;
        if let Some(&e) = inelig.get(credential_id)
            && !e.is_eligible()
        {
            return Err(RuntimeError::credential_unavailable(format!(
                "credential {credential_id}: {}",
                e.as_str()
            )));
        }
        let refs = read_external_references(&mut *tx, &[cid]).await?;
        if let Some(reference) = refs.get(credential_id) {
            tx.commit().await?;
            let value = self
                .external
                .read(self.external_secrets.as_deref(), credential_id, reference)
                .await?;
            return Ok((value, 0));
        }
        let gens = read_grant_generations(&mut *tx, &[cid]).await?;
        let secret = read_sealed_secret(
            &mut *tx,
            keys,
            &self.installation,
            cid,
            SealPurpose::ProviderCredential,
        )
        .await?;
        Ok((secret, gens.get(credential_id).copied().unwrap_or(0)))
    }

    async fn network_secret_from_storage(
        &self,
        provider_id: &str,
        credential_id: &str,
    ) -> Result<Vec<u8>, RuntimeError> {
        let (Some(keys), Some(pool)) = (self.keys.as_deref(), self.pool.as_ref()) else {
            return Err(RuntimeError::credential_unavailable(format!(
                "network credential {credential_id} is not installed"
            )));
        };
        let cid = Uuid::parse_str(credential_id)
            .map_err(|_| RuntimeError::credential_unavailable("invalid network credential id"))?;
        let mut tx = pool.begin().await?;
        sqlx::query("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            .execute(&mut *tx)
            .await?;
        let owner: String = sqlx::query_scalar(
            "SELECT provider_id::text FROM olp.provider_network_credentials WHERE id = $1",
        )
        .bind(cid)
        .fetch_one(&mut *tx)
        .await?;
        if owner != provider_id {
            return Err(RuntimeError::credential_unavailable(
                "network credential belongs to another provider",
            ));
        }
        let inelig = read_ineligible(&mut *tx, Some(&[cid])).await?;
        if let Some(&e) = inelig.get(credential_id)
            && !e.is_eligible()
        {
            return Err(RuntimeError::credential_unavailable(format!(
                "network credential {credential_id}: {}",
                e.as_str()
            )));
        }
        read_sealed_secret(
            &mut *tx,
            keys,
            &self.installation,
            cid,
            SealPurpose::ProviderCredential,
        )
        .await
    }
}

pub(crate) async fn run_change_listener(
    pool: PgPool,
    notify: Arc<Notify>,
    shutdown: &mut watch::Receiver<bool>,
) {
    loop {
        if *shutdown.borrow() {
            return;
        }
        match RuntimeChangeListener::connect(&pool).await {
            Ok(mut listener) => loop {
                tokio::select! {
                    _ = shutdown.changed() => {
                        if *shutdown.borrow() {
                            return;
                        }
                    }
                    msg = listener.recv() => {
                        match msg {
                            Ok(_) => notify.notify_one(),
                            Err(err) => {
                                warn!(error = %err, "runtime change listener failed");
                                break;
                            }
                        }
                    }
                }
            },
            Err(err) => {
                warn!(error = %err, "runtime change listener connect failed");
            }
        }
        tokio::select! {
            _ = shutdown.changed() => {
                if *shutdown.borrow() {
                    return;
                }
            }
            () = tokio::time::sleep(POLL_INTERVAL) => {}
        }
    }
}
