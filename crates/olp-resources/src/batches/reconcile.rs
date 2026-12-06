use std::sync::Arc;

use chrono::{DateTime, Utc};
use olp_platform::secrets::AuthKey;

use crate::batches::reconcile_types::{
    BatchUpstreamReader, ERROR_ADAPTER_UNAVAILABLE, ERROR_ADOPTION_UNAVAILABLE,
    ERROR_CHECKPOINT_UNAVAILABLE, ERROR_POLL_UNAVAILABLE, ERROR_RECONCILE_UNAVAILABLE,
    ERROR_RESULT_CONFLICT, ERROR_RESULT_READ_UNAVAILABLE, ERROR_RESULT_TOO_LARGE,
    ERROR_STORAGE_SCOPE, ERROR_SUBMISSION_AMBIGUOUS, ERROR_SUBMISSION_CONFLICT,
    ERROR_SUBMISSION_INTERRUPTED, PassSummary, ReconcileOutcome, UpstreamError, UpstreamSnapshot,
    adopted_expected, error_backoff, poll_backoff,
};
use crate::batches::{
    BatchError, BatchSettlement, BatchState, BatchStore, BatchSubmission, CloseDecision, Closing,
    PageResult, close_decision, compute_gap, custom_id_digest,
};
use crate::retained::{BatchRecoveryEvidence, KIND_STRICT_BATCH, ResourceError, ResourceStore};

pub struct BatchReconcileWorker {
    store: BatchStore,
    resources: ResourceStore,
    reader: Arc<dyn BatchUpstreamReader>,
    digest_key: Arc<AuthKey>,
    gap_digest: [u8; 32],
}

impl BatchReconcileWorker {
    pub fn new(
        store: BatchStore,
        resources: ResourceStore,
        reader: Arc<dyn BatchUpstreamReader>,
        digest_key: Arc<AuthKey>,
    ) -> Self {
        let gap_digest = custom_id_digest(&digest_key, "*");
        Self {
            store,
            resources,
            reader,
            digest_key,
            gap_digest,
        }
    }

    pub async fn reconcile_once(
        &self,
        now: DateTime<Utc>,
        limit: i64,
    ) -> Result<PassSummary, BatchError> {
        let claims = self.store.claim(now, limit).await?;
        let mut summary = PassSummary {
            claimed: claims.len(),
            ..PassSummary::default()
        };
        for settlement in &claims {
            match self.reconcile_claimed(settlement, now).await {
                ReconcileOutcome::Progress => summary.progressed += 1,
                ReconcileOutcome::Uncertain => summary.uncertain += 1,
                ReconcileOutcome::Failed => summary.failed += 1,
            }
        }
        Ok(summary)
    }

    pub async fn reconcile_claimed(
        &self,
        settlement: &BatchSettlement,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        if !self.reader.supports(settlement.intent.adapter) {
            return self
                .fail_or_close(settlement, ERROR_ADAPTER_UNAVAILABLE, now)
                .await;
        }
        match settlement.state {
            BatchState::Submitting => {
                if now < settlement.intent.creator_deadline {
                    return self
                        .finish(
                            settlement,
                            BatchState::Submitting,
                            settlement.intent.creator_deadline,
                            "",
                        )
                        .await;
                }
                return self
                    .finish(
                        settlement,
                        BatchState::SubmissionUnknown,
                        now,
                        ERROR_SUBMISSION_INTERRUPTED,
                    )
                    .await;
            }
            BatchState::Conflict => return self.handle_conflict(settlement, now).await,
            BatchState::SubmissionUnknown => {
                return self.reconcile_submission(settlement, now).await;
            }
            _ => {}
        }
        match self.reader.poll(settlement).await {
            Ok(snapshot) => self.reconcile_active(settlement, &snapshot, now).await,
            Err(err) => {
                self.handle_upstream_error(settlement, &err, ERROR_POLL_UNAVAILABLE, now)
                    .await
            }
        }
    }

    async fn reconcile_submission(
        &self,
        settlement: &BatchSettlement,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let matches = match self.reader.reconcile(settlement).await {
            Ok(m) => m,
            Err(UpstreamError::NoEvidence) => {
                if now >= settlement.intent.close_after {
                    return self.close_uncertain(settlement, "", now).await;
                }
                return self
                    .retry(settlement, BatchState::SubmissionUnknown, "", now)
                    .await;
            }
            Err(err) => {
                return self
                    .handle_upstream_error(settlement, &err, ERROR_RECONCILE_UNAVAILABLE, now)
                    .await;
            }
        };
        match matches.as_slice() {
            [] => {
                if now >= settlement.intent.close_after {
                    self.close_uncertain(settlement, "", now).await
                } else {
                    self.finish(
                        settlement,
                        BatchState::SubmissionUnknown,
                        now + poll_backoff(settlement.attempts),
                        "",
                    )
                    .await
                }
            }
            [single] => self.adopt_submission(settlement, single, now).await,
            _ => {
                self.finish(
                    settlement,
                    BatchState::Conflict,
                    settlement.intent.close_after,
                    ERROR_SUBMISSION_CONFLICT,
                )
                .await
            }
        }
    }

    async fn adopt_submission(
        &self,
        settlement: &BatchSettlement,
        snapshot: &UpstreamSnapshot,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let adoption = match self.reader.adopt(settlement, snapshot) {
            Ok(a) => a,
            Err(err) => {
                return self
                    .handle_upstream_error(settlement, &err, ERROR_ADOPTION_UNAVAILABLE, now)
                    .await;
            }
        };
        let submitted_file_id = match &settlement.intent.submission {
            BatchSubmission::Files { input_file_id, .. } => input_file_id.clone(),
            _ if settlement.intent.binding.kind == KIND_STRICT_BATCH => {
                return self
                    .fail_or_close(settlement, ERROR_ADOPTION_UNAVAILABLE, now)
                    .await;
            }
            _ => String::new(),
        };
        let candidate = settlement
            .intent
            .binding
            .to_resource(settlement.intent.resource_id, &snapshot.id);
        let recovery = match self
            .resources
            .prepare_batch_recovery(
                candidate,
                BatchRecoveryEvidence {
                    state: adoption.state,
                    metadata: adoption.metadata,
                    model: settlement.model().to_owned(),
                    created_at: settlement.created_at,
                    submitted_file_id,
                    observed_file_id: snapshot.input_file_id.clone(),
                    native_status: snapshot.status.clone(),
                    result_body: snapshot.body.clone(),
                },
            )
            .await
        {
            Ok(rec) => rec,
            Err(ResourceError::ContractUnavailable | _) => {
                return self
                    .fail_or_close(settlement, ERROR_ADOPTION_UNAVAILABLE, now)
                    .await;
            }
        };
        let expected = adopted_expected(settlement, snapshot);
        match self.store.adopt(settlement, &recovery, expected).await {
            Ok(()) => {
                let activated = settlement.activated(&snapshot.id).with_expected(expected);
                self.reconcile_active(&activated, snapshot, now).await
            }
            Err(BatchError::SubmissionAmbiguous) => {
                self.fail_or_close(settlement, ERROR_SUBMISSION_AMBIGUOUS, now)
                    .await
            }
            Err(_) => {
                self.fail_or_close(settlement, ERROR_ADOPTION_UNAVAILABLE, now)
                    .await
            }
        }
    }

    async fn reconcile_active(
        &self,
        settlement: &BatchSettlement,
        snapshot: &UpstreamSnapshot,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let provisional =
            snapshot.expected.is_none() || (!snapshot.terminal && snapshot.expected == Some(0));
        let expected = if settlement.intent.expected_results.is_some() || provisional {
            settlement.intent.expected_results
        } else if self
            .store
            .set_expected(settlement, snapshot.expected)
            .await
            .is_ok()
        {
            snapshot.expected
        } else {
            return self
                .fail_or_close(settlement, ERROR_CHECKPOINT_UNAVAILABLE, now)
                .await;
        };

        let counted = settlement.with_expected(expected);
        let has_files = !snapshot.output_file_id.is_empty() || !snapshot.error_file_id.is_empty();
        let (exhausted, progressed) = if has_files {
            match self.ingest_result_files(&counted, snapshot, now).await {
                Ok(pair) => pair,
                Err(outcome) => return outcome,
            }
        } else {
            (true, false)
        };

        let Ok(counts) = self.store.result_counts(counted.intent.resource_id).await else {
            return self
                .fail_or_close(&counted, ERROR_CHECKPOINT_UNAVAILABLE, now)
                .await;
        };
        let decision = close_decision(
            expected,
            &counts,
            false,
            snapshot.terminal && exhausted,
            now,
            counted.intent.close_after,
        );
        if decision.state.is_closed() {
            return self.close(&counted, decision, "", now).await;
        }
        let next_state = if snapshot.terminal || has_files {
            BatchState::Settling
        } else {
            BatchState::Active
        };
        let attempts = if progressed { 0 } else { counted.attempts };
        self.finish(&counted, next_state, now + poll_backoff(attempts), "")
            .await
    }

    async fn ingest_result_files(
        &self,
        counted: &BatchSettlement,
        snapshot: &UpstreamSnapshot,
        now: DateTime<Utc>,
    ) -> Result<(bool, bool), ReconcileOutcome> {
        let (pages, exhausted) = match self
            .reader
            .read_results(counted, snapshot, &counted.cursor)
            .await
        {
            Ok(pair) => pair,
            Err(err) => {
                return Err(self
                    .handle_upstream_error(counted, &err, ERROR_RESULT_READ_UNAVAILABLE, now)
                    .await);
            }
        };
        let mut progressed = false;
        for batch in pages {
            let page_results: Vec<PageResult> = batch
                .results
                .into_iter()
                .map(|r| PageResult {
                    custom_id_digest: custom_id_digest(&self.digest_key, &r.custom_id).to_vec(),
                    result: r,
                })
                .collect();
            if !page_results.is_empty() {
                progressed = true;
            }
            if let Err(err) = self
                .store
                .commit_page(counted, &page_results, &batch.next_cursor, now)
                .await
            {
                let outcome = match err {
                    BatchError::ResultConflict | BatchError::CursorConflict => {
                        self.handle_conflict(counted, now).await
                    }
                    _ => {
                        self.fail_or_close(counted, ERROR_RESULT_READ_UNAVAILABLE, now)
                            .await
                    }
                };
                return Err(outcome);
            }
        }
        Ok((exhausted, progressed))
    }

    async fn handle_upstream_error(
        &self,
        settlement: &BatchSettlement,
        err: &UpstreamError,
        fallback: &str,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        match err {
            UpstreamError::ProviderConflict | UpstreamError::ResultConflict => {
                self.handle_conflict(settlement, now).await
            }
            UpstreamError::TooLarge => {
                self.close_uncertain(settlement, ERROR_RESULT_TOO_LARGE, now)
                    .await
            }
            UpstreamError::StorageScope => {
                self.close_uncertain(settlement, ERROR_STORAGE_SCOPE, now)
                    .await
            }
            UpstreamError::NoEvidence | UpstreamError::Transport(_) => {
                self.fail_or_close(settlement, fallback, now).await
            }
        }
    }

    async fn handle_conflict(
        &self,
        settlement: &BatchSettlement,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        if now >= settlement.intent.close_after {
            return self
                .close_uncertain(settlement, ERROR_RESULT_CONFLICT, now)
                .await;
        }
        self.finish(
            settlement,
            BatchState::Conflict,
            settlement.intent.close_after,
            ERROR_RESULT_CONFLICT,
        )
        .await
    }

    async fn fail_or_close(
        &self,
        settlement: &BatchSettlement,
        error_class: &str,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        if now >= settlement.intent.close_after {
            return self.close_uncertain(settlement, "", now).await;
        }
        self.retry(settlement, settlement.state, error_class, now)
            .await
    }

    async fn retry(
        &self,
        settlement: &BatchSettlement,
        state: BatchState,
        error_class: &str,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let next = now + error_backoff(settlement.attempts);
        let outcome = self.finish(settlement, state, next, error_class).await;
        if outcome == ReconcileOutcome::Progress && !error_class.is_empty() {
            return ReconcileOutcome::Failed;
        }
        outcome
    }

    async fn finish(
        &self,
        settlement: &BatchSettlement,
        state: BatchState,
        next: DateTime<Utc>,
        error_class: &str,
    ) -> ReconcileOutcome {
        if self
            .store
            .finish(settlement, state, next, error_class)
            .await
            .is_ok()
        {
            ReconcileOutcome::Progress
        } else {
            ReconcileOutcome::Failed
        }
    }

    async fn close_uncertain(
        &self,
        settlement: &BatchSettlement,
        error_class: &str,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let Ok(counts) = self
            .store
            .result_counts(settlement.intent.resource_id)
            .await
        else {
            return ReconcileOutcome::Failed;
        };
        let complete = close_decision(
            settlement.intent.expected_results,
            &counts,
            false,
            false,
            now,
            settlement.intent.close_after,
        );
        if error_class.is_empty() && complete.state == BatchState::Settled {
            return self.close(settlement, complete, "", now).await;
        }
        let decision = CloseDecision {
            state: BatchState::Uncertain,
            gap: compute_gap(settlement.intent.expected_results, &counts),
        };
        self.close(settlement, decision, error_class, now).await
    }

    async fn close(
        &self,
        settlement: &BatchSettlement,
        decision: CloseDecision,
        error_class: &str,
        now: DateTime<Utc>,
    ) -> ReconcileOutcome {
        let closing = Closing {
            decision,
            gap_digest: self.gap_digest.to_vec(),
            error_class: error_class.to_owned(),
        };
        if self.store.close(settlement, &closing, now).await.is_err() {
            return ReconcileOutcome::Failed;
        }
        if decision.state == BatchState::Uncertain {
            ReconcileOutcome::Uncertain
        } else {
            ReconcileOutcome::Progress
        }
    }
}
