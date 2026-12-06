use std::cell::RefCell;

use super::vocab::{NO_RANK, Vocab};

const NO_PREV: u32 = u32::MAX;
const SMALL_PIECE: usize = 32;
const MAX_PIECE: usize = 1 << 18;
const MAX_POOLED_PIECE: usize = 1 << 14;

struct Scratch {
    next: Vec<u32>,
    prev: Vec<u32>,
    rank: Vec<u32>,
    heap: Vec<u64>,
}

thread_local! {
    static SCRATCH: RefCell<Scratch> = const {
        RefCell::new(Scratch {
            next: Vec::new(),
            prev: Vec::new(),
            rank: Vec::new(),
            heap: Vec::new(),
        })
    };
}

impl Scratch {
    fn prepare(&mut self, n: usize) {
        if self.next.len() < n {
            let size = n.next_power_of_two().max(256);
            self.next.resize(size, 0);
            self.prev.resize(size, NO_PREV);
            self.rank.resize(size, NO_RANK);
            if self.heap.capacity() < size {
                self.heap.reserve(size - self.heap.capacity());
            }
        }
        self.heap.clear();
    }

    fn shrink_if_huge(&mut self) {
        if self.next.capacity() > MAX_POOLED_PIECE {
            self.next = Vec::new();
            self.prev = Vec::new();
            self.rank = Vec::new();
            self.heap = Vec::new();
        }
    }
}

impl Vocab {
    pub(crate) fn count_piece(&self, mut piece: &[u8]) -> usize {
        if self.rank(piece) != NO_RANK {
            return 1;
        }
        if piece.len() <= SMALL_PIECE {
            let mut bounds = [0u8; SMALL_PIECE + 1];
            return self.merge_small(piece, &mut bounds);
        }
        let mut count = 0usize;
        while piece.len() > MAX_PIECE {
            let n = chunk_len(piece);
            count += self.count_large(&piece[..n]);
            piece = &piece[n..];
        }
        count + self.count_large(piece)
    }

    pub(crate) fn encode_piece(&self, mut piece: &[u8], dst: &mut Vec<u32>) {
        let r = self.rank(piece);
        if r != NO_RANK {
            dst.push(r);
            return;
        }
        if piece.len() <= SMALL_PIECE {
            let mut bounds = [0u8; SMALL_PIECE + 1];
            let parts = self.merge_small(piece, &mut bounds);
            for i in 0..parts {
                let start = usize::from(bounds[i]);
                let end = usize::from(bounds[i + 1]);
                dst.push(self.rank(&piece[start..end]));
            }
            return;
        }
        while piece.len() > MAX_PIECE {
            let n = chunk_len(piece);
            self.encode_large(&piece[..n], dst);
            piece = &piece[n..];
        }
        self.encode_large(piece, dst);
    }

    fn count_large(&self, piece: &[u8]) -> usize {
        SCRATCH.with(|cell| {
            let mut sc = cell.borrow_mut();
            let count = self.merge_large(piece, &mut sc);
            sc.shrink_if_huge();
            count
        })
    }

    fn encode_large(&self, piece: &[u8], dst: &mut Vec<u32>) {
        SCRATCH.with(|cell| {
            let mut sc = cell.borrow_mut();
            self.merge_large(piece, &mut sc);
            let n = piece.len();
            let mut pos = 0usize;
            while pos < n {
                let next = sc.next[pos] as usize;
                dst.push(self.rank(&piece[pos..next]));
                pos = next;
            }
            sc.shrink_if_huge();
        });
    }

    fn merge_small(&self, piece: &[u8], bounds: &mut [u8; SMALL_PIECE + 1]) -> usize {
        let mut ranks = [NO_RANK; SMALL_PIECE];
        let mut parts = piece.len();
        for (i, b) in bounds.iter_mut().take(parts + 1).enumerate() {
            *b = u8::try_from(i).unwrap_or(0);
        }
        for (i, r) in ranks.iter_mut().take(parts.saturating_sub(1)).enumerate() {
            *r = self.rank(&piece[i..i + 2]);
        }
        while parts > 1 {
            let mut best = NO_RANK;
            let mut at: Option<usize> = None;
            for (i, &r) in ranks[..parts - 1].iter().enumerate() {
                if r < best {
                    best = r;
                    at = Some(i);
                }
            }
            let Some(at) = at else {
                break;
            };
            bounds.copy_within(at + 2..=parts, at + 1);
            if at + 2 < parts {
                ranks.copy_within(at + 2..parts - 1, at + 1);
            }
            parts -= 1;
            if at > 0 {
                let lo = usize::from(bounds[at - 1]);
                let hi = usize::from(bounds[at + 1]);
                ranks[at - 1] = self.rank(&piece[lo..hi]);
            }
            if at + 1 < parts {
                let lo = usize::from(bounds[at]);
                let hi = usize::from(bounds[at + 2]);
                ranks[at] = self.rank(&piece[lo..hi]);
            }
        }
        parts
    }

    fn merge_large(&self, piece: &[u8], sc: &mut Scratch) -> usize {
        let len = piece.len();
        sc.prepare(len);
        for idx in 0..len {
            let idx_u32 = u32::try_from(idx).unwrap_or(0);
            sc.next[idx] = idx_u32 + 1;
            sc.prev[idx] = if idx == 0 { NO_PREV } else { idx_u32 - 1 };
        }
        sc.rank[len - 1] = NO_RANK;
        for idx in 0..len - 1 {
            let r = self.rank(&piece[idx..idx + 2]);
            sc.rank[idx] = r;
            if r != NO_RANK {
                sc.heap.push((u64::from(r) << 32) | (idx as u64));
            }
        }
        heapify(&mut sc.heap);
        let mut parts = len;
        while let Some(entry) = pop_heap(&mut sc.heap) {
            let left = usize::try_from(entry & u64::from(u32::MAX)).unwrap_or(0);
            let rank = u32::try_from(entry >> 32).unwrap_or(NO_RANK);
            if sc.rank[left] != rank {
                continue;
            }
            let mid = sc.next[left] as usize;
            let right = sc.next[mid] as usize;
            sc.next[left] = u32::try_from(right).unwrap_or(0);
            sc.rank[mid] = NO_RANK;
            if right < len {
                sc.prev[right] = u32::try_from(left).unwrap_or(0);
            }
            parts -= 1;
            sc.rank[left] = NO_RANK;
            if right < len {
                let right_end = sc.next[right] as usize;
                let merged = self.rank(&piece[left..right_end]);
                if merged != NO_RANK {
                    sc.rank[left] = merged;
                    push_heap(&mut sc.heap, (u64::from(merged) << 32) | (left as u64));
                }
            }
            let prev_idx = sc.prev[left];
            if prev_idx != NO_PREV {
                let prev_pos = prev_idx as usize;
                sc.rank[prev_pos] = NO_RANK;
                let merged = self.rank(&piece[prev_pos..right]);
                if merged != NO_RANK {
                    sc.rank[prev_pos] = merged;
                    push_heap(&mut sc.heap, (u64::from(merged) << 32) | (prev_pos as u64));
                }
            }
        }
        parts
    }
}

fn chunk_len(piece: &[u8]) -> usize {
    for n in (MAX_PIECE - 3..=MAX_PIECE).rev() {
        if (piece[n] & 0xC0) != 0x80 {
            return n;
        }
    }
    MAX_PIECE
}

fn heapify(h: &mut [u64]) {
    let mut i = h.len() / 2;
    while i > 0 {
        i -= 1;
        sift_down(h, i);
    }
}

fn push_heap(h: &mut Vec<u64>, e: u64) {
    h.push(e);
    let mut i = h.len() - 1;
    while i > 0 {
        let parent = (i - 1) / 2;
        if h[parent] <= h[i] {
            break;
        }
        h.swap(parent, i);
        i = parent;
    }
}

fn pop_heap(h: &mut Vec<u64>) -> Option<u64> {
    if h.is_empty() {
        return None;
    }
    let top = h[0];
    let last = h.pop()?;
    if !h.is_empty() {
        h[0] = last;
        sift_down(h, 0);
    }
    Some(top)
}

fn sift_down(h: &mut [u64], mut i: usize) {
    let len = h.len();
    loop {
        let mut child = 2 * i + 1;
        if child >= len {
            return;
        }
        if child + 1 < len && h[child + 1] < h[child] {
            child += 1;
        }
        if h[i] <= h[child] {
            return;
        }
        h.swap(i, child);
        i = child;
    }
}
