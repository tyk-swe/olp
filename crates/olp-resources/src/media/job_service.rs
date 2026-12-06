use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};

use chrono::{DateTime, Utc};

use crate::media::job_store::MediaJobStore;
use crate::media::jobs::{
    ClaimedJob, Fence, JobLifecycle, JobRecord, job_retired, observe_video_result,
};
use crate::media::transform::{VideoDeleteResult, VideoJobResult};

pub trait MediaJobTransport: Send + Sync {
    fn poll_video<'a>(
        &'a self,
        record: &'a JobRecord,
        upstream_id: &'a str,
    ) -> Pin<Box<dyn Future<Output = Result<VideoJobResult, String>> + Send + 'a>>;

    fn delete_video<'a>(
        &'a self,
        record: &'a JobRecord,
        upstream_id: &'a str,
    ) -> Pin<Box<dyn Future<Output = Result<VideoDeleteResult, String>> + Send + 'a>>;
}

pub struct MediaJobService {
    store: MediaJobStore,
    transport: Arc<dyn MediaJobTransport>,
    gaps: Arc<AtomicU64>,
}

impl MediaJobService {
    pub fn new(store: MediaJobStore, transport: Arc<dyn MediaJobTransport>) -> Self {
        Self {
            store,
            transport,
            gaps: Arc::new(AtomicU64::new(0)),
        }
    }

    pub const fn store(&self) -> &MediaJobStore {
        &self.store
    }

    pub fn gap_count(&self) -> u64 {
        self.gaps.load(Ordering::Acquire)
    }

    pub fn record_gap(&self) {
        self.gaps.fetch_add(1, Ordering::AcqRel);
    }

    pub async fn reconcile_step(
        &self,
        claimed: &ClaimedJob,
        now: DateTime<Utc>,
    ) -> Result<JobRecord, String> {
        let fence = claimed.fence();
        let record = &claimed.record;
        match record.lifecycle {
            JobLifecycle::Creating => match record.upstream() {
                None => {
                    let _ = self
                        .store
                        .mark_ambiguous(
                            &record.id,
                            &fence,
                            "upstream_create_outcome_unknown_after_restart",
                        )
                        .await
                        .map_err(|_| "persistence_unavailable".to_owned())?;
                    Err("upstream_create_outcome_unknown".to_owned())
                }
                Some(up) => {
                    let marked = self
                        .store
                        .mark_cleanup(&record.id, &fence, up, "stale_post_create_reservation")
                        .await
                        .map_err(|_| "persistence_unavailable".to_owned())?;
                    self.execute_delete(&marked, &fence, up).await
                }
            },
            JobLifecycle::CreateAmbiguous => match record.upstream() {
                None => Err("upstream_create_outcome_unknown".to_owned()),
                Some(up) => {
                    let marked = self
                        .store
                        .mark_cleanup(
                            &record.id,
                            &fence,
                            up,
                            "ambiguous_create_has_cleanup_identity",
                        )
                        .await
                        .map_err(|_| "persistence_unavailable".to_owned())?;
                    self.execute_delete(&marked, &fence, up).await
                }
            },
            JobLifecycle::Active => {
                if job_retired(record, now) {
                    let deleting = self
                        .store
                        .begin_deletion(&record.id, &fence)
                        .await
                        .map_err(|_| "persistence_unavailable".to_owned())?;
                    if deleting.lifecycle == JobLifecycle::Deleted {
                        return Ok(deleting);
                    }
                    let up = deleting
                        .upstream()
                        .ok_or_else(|| "media_job_upstream_id_unavailable".to_owned())?;
                    return self.execute_delete(&deleting, &fence, up).await;
                }
                let up = record
                    .upstream()
                    .ok_or_else(|| "media_job_upstream_id_unavailable".to_owned())?;
                let video = self.transport.poll_video(record, up).await?;
                let update = observe_video_result(&video, now)
                    .ok_or_else(|| "provider_protocol_error".to_owned())?;
                self.store
                    .refresh(&record.id, &fence, &update)
                    .await
                    .map_err(|_| "persistence_unavailable".to_owned())
            }
            JobLifecycle::CreateCleanupPending | JobLifecycle::DeletePending => {
                let up = record
                    .upstream()
                    .ok_or_else(|| "media_job_upstream_id_unavailable".to_owned())?;
                self.execute_delete(record, &fence, up).await
            }
            JobLifecycle::Deleted => Ok(record.clone()),
        }
    }

    async fn execute_delete(
        &self,
        record: &JobRecord,
        fence: &Fence,
        upstream_id: &str,
    ) -> Result<JobRecord, String> {
        let deleted = self.transport.delete_video(record, upstream_id).await?;
        if !deleted.deleted {
            return Err("video_delete_not_confirmed".to_owned());
        }
        self.store
            .finalize(&record.id, fence)
            .await
            .map_err(|_| "persistence_unavailable".to_owned())
    }
}
