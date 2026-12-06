use std::cmp::Ordering;
use std::fmt;
use std::sync::LazyLock;

use rust_decimal::Decimal;

use crate::util::bigint::BigUint;

pub const COST_DIGITS: usize = 12;
pub const MEDIA_DIGITS: usize = 6;
pub const QUOTIENT_DIGITS: usize = COST_DIGITS + 6;
pub const PER_MILLION: u64 = 1_000_000;

pub(crate) static COST_UNIT: LazyLock<BigUint> = LazyLock::new(|| BigUint::pow10(COST_DIGITS));
pub(crate) static MAX_COST_UNITS: LazyLock<BigUint> = LazyLock::new(|| {
    BigUint::pow10(24)
        .sub_checked(&BigUint::from_u64(1))
        .unwrap_or_else(BigUint::zero)
});

#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Cost {
    pub(crate) units: BigUint,
}

impl Cost {
    pub fn zero() -> Self {
        Self {
            units: BigUint::zero(),
        }
    }

    pub fn from_units(units: BigUint) -> Self {
        Self { units }
    }

    pub fn max_cost() -> Self {
        Self {
            units: MAX_COST_UNITS.clone(),
        }
    }

    pub fn for_storage(&self) -> Self {
        clamp_cost(self.units.clone())
    }

    pub fn parse(text: &str) -> Option<Self> {
        let units = super::parse::scaled_decimal(text, COST_DIGITS)?;
        if units > *MAX_COST_UNITS {
            return None;
        }
        Some(Self { units })
    }

    pub fn is_zero(&self) -> bool {
        self.units.is_zero()
    }

    pub fn add(&self, other: &Self) -> Self {
        if other.is_zero() {
            return self.clone();
        }
        if self.is_zero() {
            return other.clone();
        }
        clamp_cost(self.units.add(&other.units))
    }

    pub fn to_decimal(&self) -> Option<Decimal> {
        self.to_string().parse::<Decimal>().ok()
    }
}

impl Ord for Cost {
    fn cmp(&self, other: &Self) -> Ordering {
        self.units.cmp(&other.units)
    }
}

impl PartialOrd for Cost {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl fmt::Display for Cost {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.is_zero() {
            return f.write_str("0");
        }
        let mut digits = self.units.to_string();
        if digits.len() <= COST_DIGITS {
            let pad = "0".repeat(COST_DIGITS + 1 - digits.len());
            digits = format!("{pad}{digits}");
        }
        let split = digits.len() - COST_DIGITS;
        let integer = &digits[..split];
        let fraction = digits[split..].trim_end_matches('0');
        if fraction.is_empty() {
            f.write_str(integer)
        } else {
            write!(f, "{integer}.{fraction}")
        }
    }
}

pub(crate) fn clamp_cost(units: BigUint) -> Cost {
    if units > *MAX_COST_UNITS {
        Cost::max_cost()
    } else {
        Cost { units }
    }
}
