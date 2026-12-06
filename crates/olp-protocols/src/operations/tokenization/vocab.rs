use thiserror::Error;

const RANK_MAGIC: &[u8] = b"OLPRANK1";
const RANK_BITS: u32 = 18;
const RANK_MASK: u32 = (1 << RANK_BITS) - 1;
const TAG_BITS: u32 = 32 - RANK_BITS;
pub(crate) const NO_RANK: u32 = u32::MAX;

const HASH_MUL1: u64 = 0xa076_1d64_78bd_642f;
const HASH_MUL2: u64 = 0xe703_7ed1_a0b4_28db;

#[derive(Debug, Clone, PartialEq, Eq, Error)]
#[error("tokenizer rank error: {0}")]
pub struct TokenizerError(pub String);

pub(crate) struct Vocab {
    blob: &'static [u8],
    offsets: Vec<u32>,
    table: Vec<u32>,
    mask: u32,
    longest: usize,
    bytes: [u32; 256],
    pairs: Vec<u32>,
}

impl Vocab {
    pub(crate) fn from_static(data: &'static [u8]) -> Result<Self, TokenizerError> {
        let Some(mut rest) = data.strip_prefix(RANK_MAGIC) else {
            return Err(TokenizerError("not a rank file".to_owned()));
        };
        let (count, n) = uvarint(rest);
        if n == 0 || count == 0 || count >= u64::from(RANK_MASK) {
            return Err(TokenizerError("rank file has a bad token count".to_owned()));
        }
        rest = &rest[n..];
        let count_usize = usize::try_from(count)
            .map_err(|_| TokenizerError("token count overflow".to_owned()))?;
        let mut offsets = vec![0u32; count_usize + 1];
        let mut total = 0u64;
        for (i, slot) in offsets.iter_mut().skip(1).enumerate() {
            let (length, width) = uvarint(rest);
            if width == 0 || length == 0 {
                return Err(TokenizerError(format!(
                    "rank file has a bad length for token {i}"
                )));
            }
            rest = &rest[width..];
            total += length;
            let total_u32 = u32::try_from(total)
                .map_err(|_| TokenizerError("rank file is too large".to_owned()))?;
            *slot = total_u32;
        }
        if rest.len() as u64 != total {
            return Err(TokenizerError(format!(
                "rank file holds {} token bytes, want {total}",
                rest.len()
            )));
        }
        let mut size = 1u32 << 8;
        while u64::from(size) < count * 5 / 2 {
            size <<= 1;
        }
        let mut vocab = Self {
            blob: rest,
            offsets,
            table: vec![0u32; size as usize],
            mask: size - 1,
            longest: 0,
            bytes: [NO_RANK; 256],
            pairs: vec![0u32; 1 << 16],
        };
        let count_u32 =
            u32::try_from(count).map_err(|_| TokenizerError("token count overflow".to_owned()))?;
        vocab.populate_tables(count_u32)?;
        Ok(vocab)
    }

    fn populate_tables(&mut self, count: u32) -> Result<(), TokenizerError> {
        for r in 0..count {
            let token = self.token(r);
            self.longest = self.longest.max(token.len());
            match token.len() {
                1 => {
                    let b = usize::from(token[0]);
                    if self.bytes[b] != NO_RANK {
                        return Err(TokenizerError(format!("rank file repeats byte {b:#x}")));
                    }
                    self.bytes[b] = r;
                }
                2 => {
                    let idx = (usize::from(token[0]) << 8) | usize::from(token[1]);
                    if self.pairs[idx] != 0 {
                        return Err(TokenizerError(format!(
                            "rank file repeats pair token {token:?}"
                        )));
                    }
                    self.pairs[idx] = r + 1;
                }
                _ => {
                    if !self.insert(token, r) {
                        return Err(TokenizerError(format!("rank file repeats token {token:?}")));
                    }
                }
            }
        }
        for (b, &r) in self.bytes.iter().enumerate() {
            if r == NO_RANK {
                return Err(TokenizerError(format!(
                    "rank file has no token for byte {b:#x}"
                )));
            }
        }
        Ok(())
    }

    #[inline]
    fn token(&self, rank: u32) -> &'static [u8] {
        let idx = rank as usize;
        let start = self.offsets[idx] as usize;
        let end = self.offsets[idx + 1] as usize;
        &self.blob[start..end]
    }

    #[inline]
    fn hash(&self, token: &[u8]) -> (u32, u32) {
        let h = hash_token(token);
        let low = u32::try_from(h & u64::from(u32::MAX)).unwrap_or(0);
        let high = u32::try_from((h >> 40) & ((1u64 << TAG_BITS) - 1)).unwrap_or(0);
        (low & self.mask, high)
    }

    fn insert(&mut self, token: &[u8], rank: u32) -> bool {
        let (mut slot, tag) = self.hash(token);
        while self.table[slot as usize] != 0 {
            let e = self.table[slot as usize];
            if e >> RANK_BITS == tag && self.token((e & RANK_MASK) - 1) == token {
                return false;
            }
            slot = (slot + 1) & self.mask;
        }
        self.table[slot as usize] = (tag << RANK_BITS) | (rank + 1);
        true
    }

    #[inline]
    pub(crate) fn rank(&self, token: &[u8]) -> u32 {
        match token.len() {
            0 => return NO_RANK,
            1 => return self.bytes[usize::from(token[0])],
            2 => {
                let r = self.pairs[(usize::from(token[0]) << 8) | usize::from(token[1])];
                return if r != 0 { r - 1 } else { NO_RANK };
            }
            len if len > self.longest => return NO_RANK,
            _ => {}
        }
        let (mut slot, tag) = self.hash(token);
        loop {
            let e = self.table[slot as usize];
            if e == 0 {
                return NO_RANK;
            }
            if e >> RANK_BITS == tag {
                let r = (e & RANK_MASK) - 1;
                if self.token(r) == token {
                    return r;
                }
            }
            slot = (slot + 1) & self.mask;
        }
    }
}

fn uvarint(data: &[u8]) -> (u64, usize) {
    let mut value = 0u64;
    for (i, &b) in data.iter().take(10).enumerate() {
        value |= u64::from(b & 0x7f) << (7 * i);
        if b < 0x80 {
            return (value, i + 1);
        }
    }
    (0, 0)
}

#[inline]
fn mul_mix(a: u64, b: u64) -> u64 {
    let full = u128::from(a) * u128::from(b);
    let hi = u64::try_from(full >> 64).unwrap_or(0);
    let lo = u64::try_from(full & u128::from(u64::MAX)).unwrap_or(0);
    hi ^ lo
}

#[inline]
fn load32(s: &[u8], i: usize) -> u32 {
    u32::from_le_bytes([s[i], s[i + 1], s[i + 2], s[i + 3]])
}

#[inline]
fn load64(s: &[u8], i: usize) -> u64 {
    u64::from_le_bytes([
        s[i],
        s[i + 1],
        s[i + 2],
        s[i + 3],
        s[i + 4],
        s[i + 5],
        s[i + 6],
        s[i + 7],
    ])
}

fn hash_token(mut s: &[u8]) -> u64 {
    let mut h = s.len() as u64;
    while s.len() > 16 {
        h = mul_mix(load64(s, 0) ^ HASH_MUL1, load64(s, 8) ^ h);
        s = &s[16..];
    }
    let (a, b) = if s.len() >= 8 {
        (load64(s, 0), load64(s, s.len() - 8))
    } else if s.len() >= 4 {
        (u64::from(load32(s, 0)), u64::from(load32(s, s.len() - 4)))
    } else if !s.is_empty() {
        (
            (u64::from(s[0]) << 16) | (u64::from(s[s.len() >> 1]) << 8) | u64::from(s[s.len() - 1]),
            0,
        )
    } else {
        (0, 0)
    };
    mul_mix(a ^ HASH_MUL2, b ^ h ^ HASH_MUL1)
}
