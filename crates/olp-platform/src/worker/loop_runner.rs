use std::future::Future;
use std::time::Duration;

use tokio_util::sync::CancellationToken;

use super::health::{CheckpointStore, Outcome, Reporter, Task};

pub const CHECKPOINT_WINDOW: Duration = Duration::from_secs(2);

#[derive(Debug, Clone)]
pub struct LoopConfig {
    pub task: Task,
    pub region: Option<String>,
    pub interval: Duration,
    pub budget: Option<Duration>,
    pub continue_on_progress: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct PassResult {
    pub outcome: Outcome,
    pub progress: bool,
}

impl PassResult {
    pub const fn success(progress: bool) -> Self {
        Self {
            outcome: Outcome::Success,
            progress,
        }
    }

    pub const fn failure(progress: bool) -> Self {
        Self {
            outcome: Outcome::Failure,
            progress,
        }
    }

    pub const fn skipped() -> Self {
        Self {
            outcome: Outcome::Skipped,
            progress: false,
        }
    }
}

pub async fn run_loop<F, Fut>(
    cancel: CancellationToken,
    config: LoopConfig,
    store: Option<&dyn CheckpointStore>,
    mut pass_outcome: F,
) where
    F: FnMut(CancellationToken) -> Fut,
    Fut: Future<Output = PassResult>,
{
    let reporter = Reporter::new(config.task, config.region.clone());
    loop {
        if cancel.is_cancelled() {
            return;
        }
        let result = run_single_pass(&cancel, config.budget, &mut pass_outcome).await;
        record_checkpoint(&reporter, store, result).await;
        if config.continue_on_progress
            && result.outcome == Outcome::Success
            && result.progress
            && !cancel.is_cancelled()
        {
            continue;
        }
        tokio::select! {
            () = cancel.cancelled() => return,
            () = tokio::time::sleep(config.interval) => {}
        }
    }
}

pub async fn run_pass_loop<F, Fut, E>(
    cancel: CancellationToken,
    config: LoopConfig,
    store: Option<&dyn CheckpointStore>,
    mut pass: F,
) where
    F: FnMut(CancellationToken) -> Fut,
    Fut: Future<Output = Result<bool, E>>,
{
    let task = config.task;
    let outer_cancel = cancel.clone();
    run_loop(cancel, config, store, move |pass_cancel| {
        let fut = pass(pass_cancel);
        let parent_cancel = outer_cancel.clone();
        async move {
            if let Ok(progress) = fut.await {
                PassResult::success(progress)
            } else {
                if !parent_cancel.is_cancelled() {
                    tracing::warn!(
                        task = task.as_str(),
                        code = "database",
                        "worker pass failed"
                    );
                }
                PassResult::failure(false)
            }
        }
    })
    .await;
}

async fn run_single_pass<F, Fut>(
    cancel: &CancellationToken,
    budget: Option<Duration>,
    pass_outcome: &mut F,
) -> PassResult
where
    F: FnMut(CancellationToken) -> Fut,
    Fut: Future<Output = PassResult>,
{
    let pass_token = cancel.child_token();
    if let Some(limit) = budget {
        let timer_token = pass_token.clone();
        let fut = pass_outcome(pass_token);
        if let Ok(result) = tokio::time::timeout(limit, fut).await {
            result
        } else {
            timer_token.cancel();
            PassResult::failure(false)
        }
    } else {
        pass_outcome(pass_token).await
    }
}

async fn record_checkpoint(
    reporter: &Reporter,
    store: Option<&dyn CheckpointStore>,
    result: PassResult,
) {
    let Some(store) = store else {
        return;
    };
    let outcome = tokio::time::timeout(
        CHECKPOINT_WINDOW,
        reporter.checkpoint(store, result.outcome, result.progress),
    )
    .await;
    match outcome {
        Ok(Ok(())) => {}
        Ok(Err(_)) | Err(_) => {
            tracing::warn!(
                task = reporter.task().as_str(),
                code = "database",
                "worker checkpoint failed"
            );
        }
    }
}

#[cfg(test)]
mod tests {
    use std::pin::Pin;
    use std::sync::{Arc, Mutex};

    use super::*;
    use crate::worker::health::{CheckpointRecord, WorkerError};

    #[derive(Default)]
    struct MockStore {
        records: Mutex<Vec<CheckpointRecord>>,
    }

    impl MockStore {
        fn snapshot(&self) -> Vec<CheckpointRecord> {
            match self.records.lock() {
                Ok(guard) => guard.clone(),
                Err(_) => Vec::new(),
            }
        }
    }

    impl CheckpointStore for MockStore {
        fn record<'a>(
            &'a self,
            record: CheckpointRecord,
        ) -> Pin<Box<dyn Future<Output = Result<(), WorkerError>> + Send + 'a>> {
            Box::pin(async move {
                if let Ok(mut guard) = self.records.lock() {
                    guard.push(record);
                }
                Ok(())
            })
        }
    }

    #[tokio::test]
    async fn run_loop_exits_immediately_when_pre_cancelled() {
        let cancel = CancellationToken::new();
        cancel.cancel();
        let store = MockStore::default();
        let ran = Arc::new(Mutex::new(false));
        let ran_ref = Arc::clone(&ran);

        run_loop(
            cancel,
            LoopConfig {
                task: Task::NotificationDelivery,
                region: None,
                interval: Duration::from_secs(3600),
                budget: None,
                continue_on_progress: false,
            },
            Some(&store),
            move |_| {
                let ran_ref = Arc::clone(&ran_ref);
                async move {
                    if let Ok(mut flag) = ran_ref.lock() {
                        *flag = true;
                    }
                    PassResult::failure(false)
                }
            },
        )
        .await;

        assert_eq!(ran.lock().ok().map(|g| *g), Some(false));
        assert_eq!(store.snapshot(), Vec::<CheckpointRecord>::new());
    }

    #[tokio::test]
    async fn run_loop_continues_on_progress_and_checkpoints_on_shutdown() {
        let cancel = CancellationToken::new();
        let trigger = cancel.clone();
        let store = MockStore::default();
        let passes = Arc::new(Mutex::new(0_u32));
        let passes_ref = Arc::clone(&passes);

        run_loop(
            cancel,
            LoopConfig {
                task: Task::ManagedExportDelivery,
                region: None,
                interval: Duration::from_secs(3600),
                budget: Some(Duration::from_secs(1)),
                continue_on_progress: true,
            },
            Some(&store),
            move |_| {
                let trigger = trigger.clone();
                let passes_ref = Arc::clone(&passes_ref);
                async move {
                    let count = match passes_ref.lock() {
                        Ok(mut guard) => {
                            *guard += 1;
                            *guard
                        }
                        Err(_) => 0,
                    };
                    if count == 1 {
                        PassResult::success(true)
                    } else {
                        trigger.cancel();
                        PassResult::skipped()
                    }
                }
            },
        )
        .await;

        assert_eq!(passes.lock().ok().map(|g| *g), Some(2));
        let records = store.snapshot();
        assert_eq!(records.len(), 2);
        assert_eq!(records[0].outcome, Outcome::Success);
        assert!(records[0].progress);
        assert_eq!(records[1].outcome, Outcome::Skipped);
        assert!(!records[1].progress);
    }

    #[tokio::test]
    async fn run_pass_loop_records_failure_and_exits_on_cancel() {
        let cancel = CancellationToken::new();
        let trigger = cancel.clone();
        let store = MockStore::default();

        run_pass_loop(
            cancel,
            LoopConfig {
                task: Task::GrantRefresh,
                region: Some("us-east-1".to_owned()),
                interval: Duration::from_secs(3600),
                budget: None,
                continue_on_progress: false,
            },
            Some(&store),
            move |_| {
                let trigger = trigger.clone();
                async move {
                    trigger.cancel();
                    Err::<bool, &str>("shutdown")
                }
            },
        )
        .await;

        let records = store.snapshot();
        assert_eq!(records.len(), 1);
        assert_eq!(records[0].task, Task::GrantRefresh);
        assert_eq!(records[0].outcome, Outcome::Failure);
        assert_eq!(records[0].region.as_deref(), Some("us-east-1"));
    }
}
