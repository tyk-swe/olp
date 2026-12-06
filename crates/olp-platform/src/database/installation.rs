use std::time::Duration;

use sqlx::postgres::PgListener;
use sqlx::{PgPool, Postgres, Transaction};
use tokio_util::sync::CancellationToken;
use uuid::Uuid;

use super::pool::DbError;

pub const RUNTIME_CHANGE_CHANNEL: &str = "olp_runtime_change";

pub async fn complete_installation_setup(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
) -> Result<(), sqlx::Error> {
    sqlx::query("UPDATE olp.installation SET name=$1, setup_complete=true WHERE singleton")
        .bind(name)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub async fn bind_installation_keys(
    tx: &mut Transaction<'_, Postgres>,
    auth_fingerprint: &[u8],
    active_key_version: i32,
) -> Result<(), sqlx::Error> {
    sqlx::query(
        "UPDATE olp.installation SET auth_fingerprint=$1, active_key_version=$2 WHERE singleton",
    )
    .bind(auth_fingerprint)
    .bind(active_key_version)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn set_installation_branding(
    tx: &mut Transaction<'_, Postgres>,
    name: &str,
    logo: &str,
    accent: &str,
    etag: &str,
) -> Result<(), sqlx::Error> {
    sqlx::query(
        "UPDATE olp.installation SET name=$1, logo=$2, accent=$3, branding_etag=$4 WHERE singleton",
    )
    .bind(name)
    .bind(logo)
    .bind(accent)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn set_installation_budget_policy(
    tx: &mut Transaction<'_, Postgres>,
    id: Uuid,
    encoded_policy: &str,
    etag: &str,
) -> Result<(), sqlx::Error> {
    sqlx::query(
        "UPDATE olp.installation SET budget_policy=NULLIF($2::jsonb,'null'::jsonb), budget_etag=$3 WHERE id=$1",
    )
    .bind(id)
    .bind(encoded_policy)
    .bind(etag)
    .execute(&mut **tx)
    .await?;
    Ok(())
}

pub async fn advance_installation_authority(
    tx: &mut Transaction<'_, Postgres>,
    authority_id: Uuid,
) -> Result<(String, i64), sqlx::Error> {
    let row: (String, i64) = sqlx::query_as(
        "UPDATE olp.installation SET authority_id=$1, authority_sequence=authority_sequence+1 WHERE singleton RETURNING authority_id::text, authority_sequence",
    )
    .bind(authority_id)
    .fetch_one(&mut **tx)
    .await?;
    notify_runtime_change(tx).await?;
    Ok(row)
}

pub async fn next_release_sequence(tx: &mut Transaction<'_, Postgres>) -> Result<i64, sqlx::Error> {
    let sequence: i64 = sqlx::query_scalar(
        "UPDATE olp.installation SET release_sequence=release_sequence+1 WHERE singleton RETURNING release_sequence",
    )
    .fetch_one(&mut **tx)
    .await?;
    notify_runtime_change(tx).await?;
    Ok(sequence)
}

pub async fn notify_runtime_change(tx: &mut Transaction<'_, Postgres>) -> Result<(), sqlx::Error> {
    sqlx::query("SELECT pg_notify($1, '')")
        .bind(RUNTIME_CHANGE_CHANNEL)
        .execute(&mut **tx)
        .await?;
    Ok(())
}

pub struct RuntimeChangeListener {
    inner: PgListener,
}

impl RuntimeChangeListener {
    pub async fn connect(pool: &PgPool) -> Result<Self, DbError> {
        let mut inner = PgListener::connect_with(pool)
            .await
            .map_err(DbError::Listener)?;
        inner
            .listen(RUNTIME_CHANGE_CHANNEL)
            .await
            .map_err(DbError::Listener)?;
        Ok(Self { inner })
    }

    pub async fn connect_url(url: &str) -> Result<Self, DbError> {
        let mut inner = PgListener::connect(url).await.map_err(DbError::Listener)?;
        inner
            .listen(RUNTIME_CHANGE_CHANNEL)
            .await
            .map_err(DbError::Listener)?;
        Ok(Self { inner })
    }

    pub async fn recv(&mut self) -> Result<String, DbError> {
        let notification = self.inner.recv().await.map_err(DbError::Listener)?;
        Ok(notification.payload().to_owned())
    }
}

pub async fn watch_runtime_changes<F>(
    pool: PgPool,
    reconnect_delay: Duration,
    cancel: CancellationToken,
    mut on_change: F,
) where
    F: FnMut(String) + Send,
{
    loop {
        if cancel.is_cancelled() {
            return;
        }
        let result = listen_once(&pool, &cancel, &mut on_change).await;
        if cancel.is_cancelled() {
            return;
        }
        if let Err(err) = result {
            tracing::warn!(error = %err, "runtime change listener failed");
        }
        tokio::select! {
            () = cancel.cancelled() => return,
            () = tokio::time::sleep(reconnect_delay) => {}
        }
    }
}

async fn listen_once<F>(
    pool: &PgPool,
    cancel: &CancellationToken,
    on_change: &mut F,
) -> Result<(), DbError>
where
    F: FnMut(String) + Send,
{
    let mut listener = tokio::select! {
        () = cancel.cancelled() => return Ok(()),
        res = RuntimeChangeListener::connect(pool) => res?,
    };
    loop {
        tokio::select! {
            () = cancel.cancelled() => return Ok(()),
            res = listener.recv() => {
                let payload = res?;
                on_change(payload);
            }
        }
    }
}
