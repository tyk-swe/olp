use std::cmp::Ordering;
use std::fmt;

const BASE: u64 = 1_000_000_000;
const BASE_DIGITS: usize = 9;

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BigUint {
    limbs: Vec<u32>,
}

impl BigUint {
    pub fn zero() -> Self {
        Self { limbs: Vec::new() }
    }

    pub fn from_u64(mut value: u64) -> Self {
        let mut limbs = Vec::new();
        while value > 0 {
            #[allow(
                clippy::cast_possible_truncation,
                reason = "modulo 1e9 always fits in u32"
            )]
            limbs.push((value % BASE) as u32);
            value /= BASE;
        }
        Self { limbs }
    }

    pub fn from_u128(mut value: u128) -> Self {
        let mut limbs = Vec::new();
        let base = u128::from(BASE);
        while value > 0 {
            #[allow(
                clippy::cast_possible_truncation,
                reason = "modulo 1e9 always fits in u32"
            )]
            limbs.push((value % base) as u32);
            value /= base;
        }
        Self { limbs }
    }

    pub fn pow10(exp: usize) -> Self {
        let mut digits = String::with_capacity(exp + 1);
        digits.push('1');
        for _ in 0..exp {
            digits.push('0');
        }
        Self::parse_digits(&digits).unwrap_or_else(Self::zero)
    }

    pub fn parse_digits(digits: &str) -> Option<Self> {
        if digits.is_empty() || !digits.bytes().all(|b| b.is_ascii_digit()) {
            return None;
        }
        let trimmed = digits.trim_start_matches('0');
        if trimmed.is_empty() {
            return Some(Self::zero());
        }
        let mut limbs = Vec::with_capacity(trimmed.len().div_ceil(BASE_DIGITS));
        let mut end = trimmed.len();
        while end > 0 {
            let start = end.saturating_sub(BASE_DIGITS);
            let limb: u32 = trimmed[start..end].parse().ok()?;
            limbs.push(limb);
            end = start;
        }
        Some(Self { limbs }.normalized())
    }

    pub fn is_zero(&self) -> bool {
        self.limbs.is_empty()
    }

    fn normalized(mut self) -> Self {
        while self.limbs.last() == Some(&0) {
            self.limbs.pop();
        }
        self
    }

    pub fn add(&self, other: &Self) -> Self {
        let max_len = self.limbs.len().max(other.limbs.len());
        let mut out = Vec::with_capacity(max_len + 1);
        let mut carry = 0_u64;
        for i in 0..max_len {
            let a = u64::from(self.limbs.get(i).copied().unwrap_or(0));
            let b = u64::from(other.limbs.get(i).copied().unwrap_or(0));
            let sum = a + b + carry;
            #[allow(
                clippy::cast_possible_truncation,
                reason = "modulo 1e9 always fits in u32"
            )]
            out.push((sum % BASE) as u32);
            carry = sum / BASE;
        }
        if carry > 0 {
            #[allow(clippy::cast_possible_truncation, reason = "carry is 1")]
            out.push(carry as u32);
        }
        Self { limbs: out }.normalized()
    }

    pub fn sub_checked(&self, other: &Self) -> Option<Self> {
        if self < other {
            return None;
        }
        let mut out = Vec::with_capacity(self.limbs.len());
        let mut borrow = 0_i64;
        for i in 0..self.limbs.len() {
            let a = i64::from(self.limbs[i]);
            let b = i64::from(other.limbs.get(i).copied().unwrap_or(0));
            let mut diff = a - b - borrow;
            if diff < 0 {
                #[allow(clippy::cast_possible_wrap, reason = "BASE fits in i64")]
                {
                    diff += BASE as i64;
                }
                borrow = 1;
            } else {
                borrow = 0;
            }
            #[allow(
                clippy::cast_sign_loss,
                clippy::cast_possible_truncation,
                reason = "diff is normalized into 0..BASE (< 1e9)"
            )]
            out.push(diff as u32);
        }
        Some(Self { limbs: out }.normalized())
    }

    pub fn mul(&self, other: &Self) -> Self {
        if self.is_zero() || other.is_zero() {
            return Self::zero();
        }
        let mut out = vec![0_u64; self.limbs.len() + other.limbs.len()];
        for (i, &a) in self.limbs.iter().enumerate() {
            let mut carry = 0_u64;
            for (j, &b) in other.limbs.iter().enumerate() {
                let prod = u64::from(a) * u64::from(b) + out[i + j] + carry;
                out[i + j] = prod % BASE;
                carry = prod / BASE;
            }
            out[i + other.limbs.len()] += carry;
        }
        let mut carry = 0_u64;
        let mut limbs = Vec::with_capacity(out.len());
        for value in out {
            let sum = value + carry;
            #[allow(
                clippy::cast_possible_truncation,
                reason = "remainder modulo BASE fits in u32"
            )]
            limbs.push((sum % BASE) as u32);
            carry = sum / BASE;
        }
        while carry > 0 {
            #[allow(
                clippy::cast_possible_truncation,
                reason = "remainder modulo BASE fits in u32"
            )]
            limbs.push((carry % BASE) as u32);
            carry /= BASE;
        }
        Self { limbs }.normalized()
    }

    pub fn mul_u64(&self, factor: u64) -> Self {
        self.mul(&Self::from_u64(factor))
    }

    pub fn div_rem(&self, divisor: &Self) -> (Self, Self) {
        assert!(!divisor.is_zero(), "division by zero");
        if self < divisor {
            return (Self::zero(), self.clone());
        }
        if divisor.limbs.len() == 1 {
            return self.div_rem_u32(divisor.limbs[0]);
        }
        let mut quotient_digits = Vec::new();
        let mut remainder = Self::zero();
        let dividend_str = self.to_string();
        for ch in dividend_str.bytes() {
            remainder = remainder
                .mul_u64(10)
                .add(&Self::from_u64(u64::from(ch - b'0')));
            let mut q = 0_u8;
            let mut lo = 0_u8;
            let mut hi = 9_u8;
            while lo <= hi {
                let mid = u8::midpoint(lo, hi);
                let prod = divisor.mul_u64(u64::from(mid));
                if prod <= remainder {
                    q = mid;
                    lo = mid + 1;
                } else {
                    if mid == 0 {
                        break;
                    }
                    hi = mid - 1;
                }
            }
            if q > 0 {
                let prod = divisor.mul_u64(u64::from(q));
                remainder = remainder.sub_checked(&prod).unwrap_or_else(Self::zero);
            }
            quotient_digits.push(b'0' + q);
        }
        let q_str = String::from_utf8(quotient_digits).unwrap_or_default();
        let quotient = Self::parse_digits(&q_str).unwrap_or_else(Self::zero);
        (quotient, remainder)
    }

    fn div_rem_u32(&self, divisor: u32) -> (Self, Self) {
        let d = u64::from(divisor);
        let mut q_limbs = vec![0_u32; self.limbs.len()];
        let mut rem = 0_u64;
        for i in (0..self.limbs.len()).rev() {
            let cur = rem * BASE + u64::from(self.limbs[i]);
            #[allow(
                clippy::cast_possible_truncation,
                reason = "cur / d is bounded by BASE - 1"
            )]
            {
                q_limbs[i] = (cur / d) as u32;
            }
            rem = cur % d;
        }
        (Self { limbs: q_limbs }.normalized(), Self::from_u64(rem))
    }

    pub fn div_round_half_up(&self, divisor: &Self) -> Self {
        let (q, r) = self.div_rem(divisor);
        if &r.mul_u64(2) >= divisor {
            q.add(&Self::from_u64(1))
        } else {
            q
        }
    }

    pub fn div_ceil(&self, divisor: &Self) -> Self {
        let (q, r) = self.div_rem(divisor);
        if r.is_zero() {
            q
        } else {
            q.add(&Self::from_u64(1))
        }
    }
}

impl Ord for BigUint {
    fn cmp(&self, other: &Self) -> Ordering {
        self.limbs.len().cmp(&other.limbs.len()).then_with(|| {
            for i in (0..self.limbs.len()).rev() {
                let ord = self.limbs[i].cmp(&other.limbs[i]);
                if ord != Ordering::Equal {
                    return ord;
                }
            }
            Ordering::Equal
        })
    }
}

impl PartialOrd for BigUint {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl fmt::Display for BigUint {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let Some((&most_sig, rest)) = self.limbs.split_last() else {
            return f.write_str("0");
        };
        write!(f, "{most_sig}")?;
        for &limb in rest.iter().rev() {
            write!(f, "{limb:09}")?;
        }
        Ok(())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BigRat {
    num: BigUint,
    den: BigUint,
}

impl BigRat {
    pub fn zero() -> Self {
        Self {
            num: BigUint::zero(),
            den: BigUint::from_u64(1),
        }
    }

    pub fn from_frac(num: BigUint, den: BigUint) -> Self {
        assert!(!den.is_zero(), "rational denominator cannot be zero");
        if num.is_zero() {
            return Self::zero();
        }
        Self { num, den }
    }

    pub fn parse_non_negative_decimal(text: &str) -> Option<Self> {
        let unsigned = text.strip_prefix('+').unwrap_or(text);
        let (is_neg, body) = match unsigned.strip_prefix('-') {
            Some(rest) => (true, rest),
            None => (false, unsigned),
        };
        let (integer, fraction) = if let Some((int_part, frac_part)) = body.split_once('.') {
            if int_part.is_empty() || frac_part.is_empty() {
                return None;
            }
            (int_part, frac_part)
        } else {
            if body.is_empty() {
                return None;
            }
            (body, "")
        };
        let combined = format!("{integer}{fraction}");
        let num = BigUint::parse_digits(&combined)?;
        if is_neg && !num.is_zero() {
            return None;
        }
        let den = BigUint::pow10(fraction.len());
        Some(Self::from_frac(num, den))
    }

    pub fn is_zero(&self) -> bool {
        self.num.is_zero()
    }

    pub fn add(&self, other: &Self) -> Self {
        if self.is_zero() {
            return other.clone();
        }
        if other.is_zero() {
            return self.clone();
        }
        if self.den == other.den {
            return Self::from_frac(self.num.add(&other.num), self.den.clone());
        }
        let num = self.num.mul(&other.den).add(&other.num.mul(&self.den));
        let den = self.den.mul(&other.den);
        Self::from_frac(num, den)
    }

    pub fn mul(&self, other: &Self) -> Self {
        Self::from_frac(self.num.mul(&other.num), self.den.mul(&other.den))
    }

    pub fn div_u64(&self, divisor: u64) -> Self {
        assert!(divisor > 0, "division by zero");
        if self.is_zero() {
            return Self::zero();
        }
        Self::from_frac(self.num.clone(), self.den.mul_u64(divisor))
    }

    pub fn round_half_up_to_uint(&self) -> BigUint {
        self.num.div_round_half_up(&self.den)
    }
}

impl Ord for BigRat {
    fn cmp(&self, other: &Self) -> Ordering {
        self.num.mul(&other.den).cmp(&other.num.mul(&self.den))
    }
}

impl PartialOrd for BigRat {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}
