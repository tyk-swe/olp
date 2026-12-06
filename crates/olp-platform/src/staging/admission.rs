use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

pub struct Admission {
    budget: u64,
    reserved: AtomicU64,
    active: Mutex<HashSet<String>>,
}

impl Admission {
    pub fn new(spool_capacity: u64) -> Arc<Self> {
        Arc::new(Self {
            budget: spool_capacity / 2,
            reserved: AtomicU64::new(0),
            active: Mutex::new(HashSet::new()),
        })
    }

    pub const fn budget(&self) -> u64 {
        self.budget
    }

    pub fn reserved(&self) -> u64 {
        self.reserved.load(Ordering::Acquire)
    }

    pub fn try_admit(
        self: &Arc<Self>,
        key_id: impl Into<String>,
        reservation_bytes: u64,
    ) -> Option<AdmissionLease> {
        if reservation_bytes == 0 || reservation_bytes > self.budget {
            return None;
        }
        let key_id = key_id.into();
        {
            let mut active = self
                .active
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if !active.insert(key_id.clone()) {
                return None;
            }
        }
        let mut current = self.reserved.load(Ordering::Acquire);
        loop {
            let Some(next) = current.checked_add(reservation_bytes) else {
                self.remove_active(&key_id);
                return None;
            };
            if next > self.budget {
                self.remove_active(&key_id);
                return None;
            }
            match self.reserved.compare_exchange_weak(
                current,
                next,
                Ordering::AcqRel,
                Ordering::Acquire,
            ) {
                Ok(_) => {
                    return Some(AdmissionLease {
                        admission: Arc::clone(self),
                        key_id,
                        reservation: reservation_bytes,
                        released: AtomicBool::new(false),
                    });
                }
                Err(observed) => current = observed,
            }
        }
    }

    fn remove_active(&self, key_id: &str) {
        let mut active = self
            .active
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        active.remove(key_id);
    }
}

pub struct AdmissionLease {
    admission: Arc<Admission>,
    key_id: String,
    reservation: u64,
    released: AtomicBool,
}

impl AdmissionLease {
    pub const fn reservation(&self) -> u64 {
        self.reservation
    }

    pub fn release(&self) {
        if self.released.swap(true, Ordering::AcqRel) {
            return;
        }
        self.admission
            .reserved
            .fetch_sub(self.reservation, Ordering::AcqRel);
        self.admission.remove_active(&self.key_id);
    }
}

impl Drop for AdmissionLease {
    fn drop(&mut self) {
        self.release();
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn admission_enforces_half_budget_and_per_key_exclusivity_with_raii_drop() {
        let admission = Admission::new(1000);
        assert_eq!(admission.budget(), 500);

        let lease1 = admission.try_admit("key-1", 300);
        assert!(lease1.is_some());
        assert_eq!(admission.reserved(), 300);

        assert!(admission.try_admit("key-1", 100).is_none());
        assert!(admission.try_admit("key-2", 250).is_none());
        assert!(admission.try_admit("key-2", 0).is_none());

        let lease2 = admission.try_admit("key-2", 200);
        assert!(lease2.is_some());
        assert_eq!(admission.reserved(), 500);

        drop(lease1);
        assert_eq!(admission.reserved(), 200);
        assert!(admission.try_admit("key-1", 300).is_some());

        drop(lease2);
        assert_eq!(admission.reserved(), 0);
    }
}
