use std::collections::VecDeque;
use std::sync::Mutex;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::time::Duration;

use olp_domain::priority::Priority;
use tokio::sync::oneshot;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ClassQueueSnapshot {
    pub priority: Priority,
    pub depth: usize,
    pub waits: u64,
    pub wait_nanos: u64,
    pub expired: u64,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct QueueSnapshot {
    pub capacity: usize,
    pub reserved: usize,
    pub waiting: usize,
    pub classes: [ClassQueueSnapshot; Priority::COUNT],
}

pub(crate) struct Waiter {
    pub(crate) id: u64,
    granted: oneshot::Sender<()>,
}

struct QueueState {
    lines: [VecDeque<Waiter>; Priority::COUNT],
    credit: [i32; Priority::COUNT],
    next_id: u64,
}

pub(crate) struct PriorityQueue {
    depth: usize,
    timeout: Duration,
    reserved: AtomicUsize,
    waiting: AtomicUsize,
    state: Mutex<QueueState>,
    waits: [AtomicU64; Priority::COUNT],
    wait_nanos: [AtomicU64; Priority::COUNT],
    expired: [AtomicU64; Priority::COUNT],
}

impl PriorityQueue {
    pub(crate) fn new(depth: usize, timeout: Duration) -> Self {
        Self {
            depth,
            timeout,
            reserved: AtomicUsize::new(0),
            waiting: AtomicUsize::new(0),
            state: Mutex::new(QueueState {
                lines: std::array::from_fn(|_| VecDeque::new()),
                credit: [0; Priority::COUNT],
                next_id: 1,
            }),
            waits: std::array::from_fn(|_| AtomicU64::new(0)),
            wait_nanos: std::array::from_fn(|_| AtomicU64::new(0)),
            expired: std::array::from_fn(|_| AtomicU64::new(0)),
        }
    }

    pub(crate) const fn timeout(&self) -> Duration {
        self.timeout
    }

    pub(crate) fn waiting_count(&self) -> usize {
        self.waiting.load(Ordering::Acquire)
    }

    pub(crate) fn try_reserve(&self) -> bool {
        let mut current = self.reserved.load(Ordering::Acquire);
        loop {
            if current >= self.depth {
                return false;
            }
            match self.reserved.compare_exchange_weak(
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

    pub(crate) fn release_reservation(&self) {
        self.reserved.fetch_sub(1, Ordering::AcqRel);
    }

    pub(crate) fn enqueue(&self, priority: Priority) -> (u64, oneshot::Receiver<()>) {
        let (tx, rx) = oneshot::channel();
        let rank = priority.rank();
        let mut guard = self.lock_state();
        let id = guard.next_id;
        guard.next_id = guard.next_id.wrapping_add(1).max(1);
        guard.lines[rank].push_back(Waiter { id, granted: tx });
        self.waiting.fetch_add(1, Ordering::Release);
        drop(guard);
        (id, rx)
    }

    pub(crate) fn handoff(&self) -> bool {
        loop {
            let waiter = {
                let mut guard = self.lock_state();
                let Some(rank) = select_next_rank(&mut guard) else {
                    return false;
                };
                let waiter = guard.lines[rank].pop_front();
                if waiter.is_some() {
                    self.record_left(&mut guard, rank);
                }
                waiter
            };
            let Some(waiter) = waiter else {
                return false;
            };
            if waiter.granted.send(()).is_ok() {
                return true;
            }
        }
    }

    pub(crate) fn withdraw(&self, priority: Priority, waiter_id: u64) -> bool {
        let rank = priority.rank();
        let mut guard = self.lock_state();
        let Some(pos) = guard.lines[rank].iter().position(|w| w.id == waiter_id) else {
            return false;
        };
        guard.lines[rank].remove(pos);
        self.record_left(&mut guard, rank);
        true
    }

    pub(crate) fn observe_wait(&self, priority: Priority, elapsed: Duration) {
        let rank = priority.rank();
        self.waits[rank].fetch_add(1, Ordering::Relaxed);
        let nanos = u64::try_from(elapsed.as_nanos()).unwrap_or(u64::MAX);
        self.wait_nanos[rank].fetch_add(nanos, Ordering::Relaxed);
    }

    pub(crate) fn observe_expired(&self, priority: Priority) {
        self.expired[priority.rank()].fetch_add(1, Ordering::Relaxed);
    }

    pub(crate) fn snapshot(&self) -> QueueSnapshot {
        let depths = {
            let guard = self.lock_state();
            std::array::from_fn::<usize, { Priority::COUNT }, _>(|i| guard.lines[i].len())
        };
        let classes = std::array::from_fn(|i| ClassQueueSnapshot {
            priority: Priority::ALL[i],
            depth: depths[i],
            waits: self.waits[i].load(Ordering::Relaxed),
            wait_nanos: self.wait_nanos[i].load(Ordering::Relaxed),
            expired: self.expired[i].load(Ordering::Relaxed),
        });
        QueueSnapshot {
            capacity: self.depth,
            reserved: self.reserved.load(Ordering::Acquire),
            waiting: self.waiting.load(Ordering::Acquire),
            classes,
        }
    }

    fn record_left(&self, guard: &mut QueueState, rank: usize) {
        self.waiting.fetch_sub(1, Ordering::AcqRel);
        if guard.lines[rank].is_empty() {
            guard.credit[rank] = 0;
        }
    }

    fn lock_state(&self) -> std::sync::MutexGuard<'_, QueueState> {
        self.state
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner)
    }
}

fn select_next_rank(state: &mut QueueState) -> Option<usize> {
    let mut best: Option<usize> = None;
    let mut total_weight: i32 = 0;
    for priority in Priority::ALL {
        let rank = priority.rank();
        if state.lines[rank].is_empty() {
            continue;
        }
        let weight = i32::from(priority.weight());
        state.credit[rank] += weight;
        total_weight += weight;
        if best.is_none_or(|current| state.credit[rank] > state.credit[current]) {
            best = Some(rank);
        }
    }
    if let Some(chosen) = best {
        state.credit[chosen] -= total_weight;
    }
    best
}
