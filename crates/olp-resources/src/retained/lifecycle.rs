use chrono::{DateTime, Utc};
use olp_domain::oif::OifDocument;
use olp_domain::retained::Endpoint;
use uuid::Uuid;

use crate::retained::mutations::lookup_lifecycle_tx;
use crate::retained::observation::enrich_retained;
use crate::retained::store::ResourceStore;
use crate::retained::{Resource, ResourceError, STATE_DELETED};
use crate::util::sha256;

#[derive(Debug, Clone)]
pub struct CreationObservation {
    pub endpoint: Endpoint,
    pub document: OifDocument,
    pub at: DateTime<Utc>,
}

#[derive(Debug, Clone)]
pub struct CreationResult {
    pub ids: Vec<String>,
    pub observation: Option<CreationObservation>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Submission {
    pub operation: String,
    pub key: String,
    pub digest: Vec<u8>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum LifecycleAction {
    Read,
    Create,
    Mutation,
}

#[derive(Clone)]
pub struct Lifecycle {
    store: ResourceStore,
    resource: Resource,
    submission: Submission,
    action: LifecycleAction,
    fresh: bool,
}

#[derive(Clone)]
pub struct PreparedCreation {
    resource: Resource,
    children: Vec<Resource>,
    store: ResourceStore,
}

impl PreparedCreation {
    pub const fn resource(&self) -> &Resource {
        &self.resource
    }

    pub async fn commit(&mut self) -> Result<(), ResourceError> {
        self.store
            .complete_lifecycle_children(&mut self.resource, &self.children)
            .await
    }
}

impl Lifecycle {
    pub const fn resource(&self) -> &Resource {
        &self.resource
    }

    pub const fn existing(&self) -> bool {
        matches!(self.action, LifecycleAction::Create) && !self.fresh
    }

    pub async fn dispatch(&self) -> Result<(), ResourceError> {
        if !matches!(self.action, LifecycleAction::Create) || !self.fresh {
            return Err(ResourceError::SubmissionConflict);
        }
        let res = sqlx::query(
            "UPDATE olp.retained_submissions SET state='dispatched', updated_at=now() \
             WHERE resource_id=$1 AND state='prepared'",
        )
        .bind(self.resource.uuid)
        .execute(self.store.pool())
        .await?;
        if res.rows_affected() != 1 {
            return Err(ResourceError::SubmissionConflict);
        }
        Ok(())
    }

    pub async fn close(&self) -> Result<(), ResourceError> {
        match self.action {
            LifecycleAction::Create => {
                sqlx::query(
                    "WITH changed AS ( \
                         UPDATE olp.retained_submissions SET state='submission_unknown', updated_at=now() \
                         WHERE resource_id=$1 AND state='dispatched' RETURNING resource_id \
                     ) UPDATE olp.provider_resources SET state='submission_unknown', updated_at=now() \
                     WHERE id IN (SELECT resource_id FROM changed)",
                )
                .bind(self.resource.uuid)
                .execute(self.store.pool())
                .await?;
                Ok(())
            }
            LifecycleAction::Mutation => {
                sqlx::query(
                    "UPDATE olp.retained_mutations SET state='submission_unknown', updated_at=now() \
                     WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'",
                )
                .bind(self.resource.uuid)
                .bind(&self.submission.key)
                .bind(&self.submission.operation)
                .execute(self.store.pool())
                .await?;
                Ok(())
            }
            LifecycleAction::Read => Ok(()),
        }
    }

    pub async fn reject(&self) -> Result<(), ResourceError> {
        if matches!(self.action, LifecycleAction::Read) {
            return Ok(());
        }
        self.store
            .reject_retained(
                self.resource.uuid,
                &self.submission.key,
                &self.submission.operation,
                matches!(self.action, LifecycleAction::Create),
            )
            .await
    }

    pub async fn accept_mutation(&self) -> Result<(), ResourceError> {
        match self.action {
            LifecycleAction::Read => Ok(()),
            LifecycleAction::Create => Err(ResourceError::SubmissionConflict),
            LifecycleAction::Mutation => {
                let res = sqlx::query(
                    "UPDATE olp.retained_mutations SET state='accepted', updated_at=now() \
                     WHERE resource_id=$1 AND submission_key=$2 AND operation=$3 AND state='dispatched'",
                )
                .bind(self.resource.uuid)
                .bind(&self.submission.key)
                .bind(&self.submission.operation)
                .execute(self.store.pool())
                .await?;
                if res.rows_affected() != 1 {
                    return Err(ResourceError::SubmissionConflict);
                }
                Ok(())
            }
        }
    }

    pub fn prepare_created(
        &self,
        result: CreationResult,
    ) -> Result<PreparedCreation, ResourceError> {
        if !matches!(self.action, LifecycleAction::Create) {
            return Err(ResourceError::SubmissionConflict);
        }
        let mut resource = self.resource.clone();
        "active".clone_into(&mut resource.state);
        let mut children = Vec::new();
        if result.ids.is_empty() {
            resource.upstream_id = format!("empty:{}", resource.uuid);
            STATE_DELETED.clone_into(&mut resource.state);
        } else {
            resource.upstream_id.clone_from(&result.ids[0]);
            for id in &result.ids[1..] {
                let mut child = resource.clone();
                child.uuid = Uuid::nil();
                child.id.clear();
                child.upstream_id.clone_from(id);
                child.submission_id = None;
                children.push(child);
            }
        }
        if let Some(obs) = result.observation {
            resource = enrich_retained(&resource, &obs.endpoint, &obs.document, obs.at)
                .map_err(|e| ResourceError::InvalidRetainedMetadata(e.to_string()))?;
        }
        Ok(PreparedCreation {
            resource,
            children,
            store: self.store.clone(),
        })
    }
}

impl ResourceStore {
    pub async fn begin_create(
        &self,
        candidate: &Resource,
        submission: Submission,
    ) -> Result<Lifecycle, ResourceError> {
        if submission.key.is_empty() || submission.key.len() > 128 || submission.digest.len() != 32
        {
            return Err(ResourceError::SubmissionConflict);
        }
        let mut tx = self.pool().begin().await?;
        let lock_key = format!(
            "{}:{}:{}",
            candidate.api_key_id, submission.operation, submission.key
        );
        sqlx::query("SELECT pg_advisory_xact_lock(hashtextextended($1, 0))")
            .bind(&lock_key)
            .execute(&mut *tx)
            .await?;

        match lookup_lifecycle_tx(&mut tx, &candidate.api_key_id, &submission).await {
            Ok(prior) => {
                tx.commit().await?;
                return Ok(Lifecycle {
                    store: self.clone(),
                    resource: prior,
                    submission,
                    action: LifecycleAction::Create,
                    fresh: false,
                });
            }
            Err(ResourceError::NotFound) => {}
            Err(err) => return Err(err),
        }

        let mut prepared = candidate.clone();
        if prepared.uuid.is_nil() {
            prepared.uuid = Uuid::now_v7();
        }
        prepared.upstream_id = format!("pending:{}", prepared.uuid);
        "submitting".clone_into(&mut prepared.state);
        let out = self.put_tx(&mut tx, &prepared).await?;
        sqlx::query(
            "INSERT INTO olp.retained_submissions(resource_id,api_key_id,operation,submission_key,request_digest,state) \
             VALUES($1,$2::uuid,$3,$4,$5,'prepared')",
        )
        .bind(out.uuid)
        .bind(&out.api_key_id)
        .bind(&submission.operation)
        .bind(&submission.key)
        .bind(&submission.digest)
        .execute(&mut *tx)
        .await?;

        let mut persisted = out.clone();
        persisted
            .retained_accounting
            .clone_from(&candidate.retained_accounting);
        self.prepare_retained_tx(&mut tx, &persisted).await?;
        tx.commit().await?;
        Ok(Lifecycle {
            store: self.clone(),
            resource: out,
            submission,
            action: LifecycleAction::Create,
            fresh: true,
        })
    }

    pub async fn begin_mutation(
        &self,
        resource: &mut Resource,
        submission: Submission,
    ) -> Result<Lifecycle, ResourceError> {
        self.prepare_retained_mutation(resource, &submission, true)
            .await?;
        Ok(Lifecycle {
            store: self.clone(),
            resource: resource.clone(),
            submission,
            action: LifecycleAction::Mutation,
            fresh: true,
        })
    }

    pub async fn begin_deletion(
        &self,
        resource: &mut Resource,
    ) -> Result<Lifecycle, ResourceError> {
        if resource.kind != "context_cache" {
            return Err(ResourceError::ContractUnavailable);
        }
        let key = Uuid::now_v7().to_string();
        let digest = sha256(format!("{}:delete:{key}", resource.id).as_bytes()).to_vec();
        let submission = Submission {
            operation: "context_cache:delete".to_owned(),
            key,
            digest,
        };
        self.prepare_retained_mutation(resource, &submission, false)
            .await?;
        Ok(Lifecycle {
            store: self.clone(),
            resource: resource.clone(),
            submission,
            action: LifecycleAction::Mutation,
            fresh: true,
        })
    }

    pub async fn open_owned(
        &self,
        kind: &str,
        owner: &str,
        id: &str,
    ) -> Result<Lifecycle, ResourceError> {
        let resource = self.get(kind, owner, id).await?;
        Ok(Lifecycle {
            store: self.clone(),
            resource,
            submission: Submission {
                operation: String::new(),
                key: String::new(),
                digest: Vec::new(),
            },
            action: LifecycleAction::Read,
            fresh: false,
        })
    }

    pub async fn lookup_lifecycle(
        &self,
        owner: &str,
        submission: &Submission,
    ) -> Result<Resource, ResourceError> {
        let mut tx = self.pool().begin().await?;
        let out = lookup_lifecycle_tx(&mut tx, owner, submission).await;
        let _ = tx.rollback().await;
        out
    }
}
