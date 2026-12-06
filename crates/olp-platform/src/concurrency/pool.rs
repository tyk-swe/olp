use std::sync::Arc;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::time::{Duration, Instant};

use olp_domain::priority::Priority;
use tokio::sync::oneshot;

use super::queue::{PriorityQueue, QueueSnapshot};

pub const RETRY_AFTER_OVERLOAD: &str = "1";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PoolSnapshot {
    pub capacity: usize,
    pub admitted: usize,
    pub rejected: u64,
    pub queue: Option<QueueSnapshot>,
}

pub struct Pool {
    capacity: usize,
    admitted: AtomicUsize,
    rejected: AtomicU64,
    queue: Option<PriorityQueue>,
}

impl Pool {
    pub fn new(capacity: usize) -> Arc<Self> {
        Arc::new(Self {
            capacity,
            admitted: AtomicUsize::new(0),
            rejected: AtomicU64::new(0),
            queue: None,
        })
    }

    pub fn with_queue(capacity: usize, queue_depth: usize, queue_timeout: Duration) -> Arc<Self> {
        let queue = (queue_depth > 0).then(|| PriorityQueue::new(queue_depth, queue_timeout));
        Arc::new(Self {
            capacity,
            admitted: AtomicUsize::new(0),
            rejected: AtomicU64::new(0),
            queue,
        })
    }

    pub const fn capacity(&self) -> usize {
        self.capacity
    }

    pub fn admitted(&self) -> usize {
        self.admitted.load(Ordering::Acquire)
    }

    pub fn rejected(&self) -> u64 {
        self.rejected.load(Ordering::Relaxed)
    }

    pub fn snapshot(&self) -> PoolSnapshot {
        PoolSnapshot {
            capacity: self.capacity,
            admitted: self.admitted(),
            rejected: self.rejected(),
            queue: self.queue.as_ref().map(PriorityQueue::snapshot),
        }
    }

    pub fn acquire_permit(self: &Arc<Self>) -> Option<AdmissionPermit> {
        if self.try_acquire_slot() {
            return Some(AdmissionPermit::new(Arc::clone(self), PermitState::Held));
        }
        self.rejected.fetch_add(1, Ordering::Relaxed);
        None
    }

    pub fn enter(self: &Arc<Self>) -> Option<AdmissionPermit> {
        if self.try_acquire_slot() {
            return Some(AdmissionPermit::new(Arc::clone(self), PermitState::Held));
        }
        if let Some(ref queue) = self.queue
            && queue.try_reserve()
        {
            return Some(AdmissionPermit::new(Arc::clone(self), PermitState::Queued));
        }
        self.rejected.fetch_add(1, Ordering::Relaxed);
        None
    }

    fn try_acquire_slot(&self) -> bool {
        let mut current = self.admitted.load(Ordering::Acquire);
        loop {
            if current >= self.capacity {
                return false;
            }
            match self.admitted.compare_exchange_weak(
                current,
                current + 1,
                Ordering::AcqRel,
                Ordering::Acquire,
            ) {
                Ok(_) => return true,
                Err(observed) => current = observed,
            }
        }
    }

    pub(crate) fn release_slot(&self) {
        loop {
            if let Some(ref queue) = self.queue
                && queue.waiting_count() > 0
                && queue.handoff()
            {
                return;
            }
            self.admitted.fetch_sub(1, Ordering::AcqRel);
            let should_retry = self
                .queue
                .as_ref()
                .is_some_and(|queue| queue.waiting_count() > 0)
                && self.try_acquire_slot();
            if !should_retry {
                return;
            }
        }
    }

    async fn await_queued_slot(
        &self,
        priority: Priority,
        deadline: Option<Instant>,
    ) -> Option<Duration> {
        let queue = self.queue.as_ref()?;
        let started = Instant::now();
        let queue_limit = started + queue.timeout();
        let limit = deadline.map_or(queue_limit, |d| d.min(queue_limit));
        if Instant::now() >= limit {
            queue.observe_expired(priority);
            return None;
        }
        if self.try_acquire_slot() {
            return self.finalize_admitted(queue, priority, started, limit);
        }

        let (waiter_id, mut rx) = queue.enqueue(priority);
        if self.try_acquire_slot() {
            if !queue.withdraw(priority, waiter_id) {
                // Handoff already raced and sent a second slot; return one immediately.
                if rx.try_recv().is_ok() {
                    self.release_slot();
                } else {
                    let _ = rx.await;
                    self.release_slot();
                }
            }
            return self.finalize_admitted(queue, priority, started, limit);
        }

        let mut guard = WaitCancelGuard {
            pool: self,
            queue,
            priority,
            waiter_id,
            rx,
            armed: true,
        };
        let remaining = limit.saturating_duration_since(Instant::now());
        let outcome = tokio::time::timeout(remaining, &mut guard.rx).await;

        guard.armed = false;
        if let Ok(Ok(())) = outcome {
            return self.finalize_admitted(queue, priority, started, limit);
        }
        if !queue.withdraw(priority, waiter_id) && guard.rx.try_recv().is_ok() {
            self.release_slot();
        }
        queue.observe_expired(priority);
        None
    }

    fn finalize_admitted(
        &self,
        queue: &PriorityQueue,
        priority: Priority,
        started: Instant,
        limit: Instant,
    ) -> Option<Duration> {
        if Instant::now() >= limit {
            self.release_slot();
            queue.observe_expired(priority);
            return None;
        }
        let elapsed = started.elapsed();
        queue.observe_wait(priority, elapsed);
        Some(elapsed)
    }
}

struct WaitCancelGuard<'a> {
    pool: &'a Pool,
    queue: &'a PriorityQueue,
    priority: Priority,
    waiter_id: u64,
    rx: oneshot::Receiver<()>,
    armed: bool,
}

impl Drop for WaitCancelGuard<'_> {
    fn drop(&mut self) {
        if !self.armed {
            return;
        }
        if !self.queue.withdraw(self.priority, self.waiter_id) && self.rx.try_recv().is_ok() {
            self.pool.release_slot();
        }
        self.queue.observe_expired(self.priority);
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum PermitState {
    Released,
    Held,
    Queued,
}

pub struct AdmissionPermit {
    pool: Arc<Pool>,
    state: PermitState,
    waited: Duration,
}

impl AdmissionPermit {
    const fn new(pool: Arc<Pool>, state: PermitState) -> Self {
        Self {
            pool,
            state,
            waited: Duration::ZERO,
        }
    }

    pub const fn is_queued(&self) -> bool {
        matches!(self.state, PermitState::Queued)
    }

    pub const fn is_held(&self) -> bool {
        matches!(self.state, PermitState::Held)
    }

    pub const fn queue_wait(&self) -> Duration {
        self.waited
    }

    pub async fn await_slot(&mut self, priority: Priority, deadline: Option<Instant>) -> bool {
        match self.state {
            PermitState::Held => return true,
            PermitState::Released => return false,
            PermitState::Queued => {}
        }
        let started = Instant::now();
        let admitted = self.pool.await_queued_slot(priority, deadline).await;
        self.waited = admitted.unwrap_or_else(|| started.elapsed());
        if admitted.is_some() {
            self.state = PermitState::Held;
            if let Some(ref queue) = self.pool.queue {
                queue.release_reservation();
            }
            return true;
        }
        false
    }

    pub fn release(&mut self) {
        match std::mem::replace(&mut self.state, PermitState::Released) {
            PermitState::Held => self.pool.release_slot(),
            PermitState::Queued => {
                if let Some(ref queue) = self.pool.queue {
                    queue.release_reservation();
                }
            }
            PermitState::Released => {}
        }
    }

    pub fn transfer(&mut self) -> Option<Self> {
        if self.state != PermitState::Held {
            return None;
        }
        self.state = PermitState::Released;
        Some(Self {
            pool: Arc::clone(&self.pool),
            state: PermitState::Held,
            waited: self.waited,
        })
    }
}

impl Drop for AdmissionPermit {
    fn drop(&mut self) {
        self.release();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn raii_permit_releases_capacity_on_drop_and_supports_transfer() {
        let pool = Pool::new(2);
        let p1 = pool.acquire_permit();
        let Some(mut p1) = p1 else {
            panic!("first permit should be admitted");
        };
        let p2 = pool.acquire_permit();
        assert!(p2.is_some());
        assert_eq!(pool.admitted(), 2);
        assert!(pool.acquire_permit().is_none());
        assert_eq!(pool.rejected(), 1);

        let moved = p1.transfer();
        assert!(moved.is_some());
        assert!(!p1.is_held());
        drop(p1);
        assert_eq!(pool.admitted(), 2);

        drop(moved);
        assert_eq!(pool.admitted(), 1);
        drop(p2);
        assert_eq!(pool.admitted(), 0);
    }

    #[tokio::test]
    async fn weighted_fair_handoff_preserves_eight_four_two_one_ratio() {
        let pool = Pool::with_queue(1, 64, Duration::from_secs(5));
        let Some(holder) = pool.enter() else {
            panic!("initial slot should be acquired");
        };

        let (order_tx, mut order_rx) = tokio::sync::mpsc::unbounded_channel();
        let mut tasks = Vec::new();
        for priority in Priority::ALL {
            for _ in 0..8 {
                let Some(mut permit) = pool.enter() else {
                    panic!("queue position should be reserved");
                };
                assert!(permit.is_queued());
                let tx = order_tx.clone();
                tasks.push(tokio::spawn(async move {
                    if permit.await_slot(priority, None).await {
                        let _ = tx.send((priority, permit));
                    }
                }));
            }
        }
        drop(order_tx);

        while pool.snapshot().queue.as_ref().map_or(0, |q| q.waiting) < 32 {
            tokio::task::yield_now().await;
        }

        drop(holder);

        let mut served = Vec::with_capacity(15);
        for _ in 0..15 {
            let Some((next, permit)) = order_rx.recv().await else {
                panic!("expected 15 handed-off slots");
            };
            served.push(next);
            drop(permit);
        }

        let counts: [usize; Priority::COUNT] =
            std::array::from_fn(|i| served.iter().filter(|&&p| p == Priority::ALL[i]).count());
        assert_eq!(counts, [8, 4, 2, 1]);

        while let Some((_p, permit)) = order_rx.recv().await {
            drop(permit);
        }
        for task in tasks {
            let _ = task.await;
        }
        assert_eq!(pool.admitted(), 0);
    }

    #[tokio::test]
    async fn queued_permit_times_out_and_releases_reservation() {
        let pool = Pool::with_queue(1, 1, Duration::from_millis(25));
        let Some(holder) = pool.enter() else {
            panic!("holder should acquire slot");
        };
        let Some(mut waiter) = pool.enter() else {
            panic!("waiter should reserve queue slot");
        };
        assert!(pool.enter().is_none());
        assert_eq!(pool.rejected(), 1);

        let admitted = waiter.await_slot(Priority::Low, None).await;
        assert!(!admitted);
        drop(waiter);

        let snap = pool.snapshot();
        let Some(q) = snap.queue else {
            panic!("queue snapshot must exist");
        };
        assert_eq!(q.reserved, 0);
        assert_eq!(q.classes[Priority::Low.rank()].expired, 1);

        drop(holder);
        assert_eq!(pool.admitted(), 0);
    }

    #[tokio::test]
    async fn cancelled_await_withdraws_waiter_without_leaking_capacity() {
        let pool = Pool::with_queue(1, 2, Duration::from_secs(5));
        let Some(holder) = pool.enter() else {
            panic!("holder should acquire slot");
        };
        let Some(mut waiter) = pool.enter() else {
            panic!("waiter should reserve queue slot");
        };

        let task = tokio::spawn(async move {
            let _ = waiter.await_slot(Priority::Normal, None).await;
        });

        while pool.snapshot().queue.as_ref().map_or(0, |q| q.waiting) < 1 {
            tokio::task::yield_now().await;
        }
        task.abort();
        let _ = task.await;

        drop(holder);
        assert_eq!(pool.admitted(), 0);
        assert!(pool.acquire_permit().is_some());
    }
}
