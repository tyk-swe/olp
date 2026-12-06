pub const MAX_TIERS: usize = 8;
pub const MAX_WINDOW_PERIODS: usize = 32;
pub const MAX_CONTAINER_TIERS: usize = 16;

pub fn valid_container_tier(value: &str) -> bool {
    let Some(digits) = value.strip_suffix('g') else {
        return false;
    };
    let bytes = digits.as_bytes();
    (1..=5).contains(&bytes.len())
        && matches!(bytes[0], b'1'..=b'9')
        && bytes[1..].iter().all(u8::is_ascii_digit)
}

pub fn valid_currency(value: &str) -> bool {
    value.len() == 3 && value.bytes().all(|b| b.is_ascii_uppercase())
}

pub fn normalize_amount(value: &str) -> Option<&str> {
    let trimmed = value.trim();
    valid_amount(trimmed).then_some(trimmed)
}

pub fn valid_amount(value: &str) -> bool {
    match value.split_once('.') {
        Some((integer, fraction)) => {
            (1..=12).contains(&integer.len())
                && (1..=12).contains(&fraction.len())
                && all_ascii_digits(integer)
                && all_ascii_digits(fraction)
        }
        None => (1..=12).contains(&value.len()) && all_ascii_digits(value),
    }
}

pub fn window_minutes(value: &str, allow_end_of_day: bool) -> Option<u16> {
    let b = value.as_bytes();
    if b.len() != 5
        || b[2] != b':'
        || !b[0].is_ascii_digit()
        || !b[1].is_ascii_digit()
        || !b[3].is_ascii_digit()
        || !b[4].is_ascii_digit()
    {
        return None;
    }
    let hours = u16::from(b[0] - b'0') * 10 + u16::from(b[1] - b'0');
    let minutes = u16::from(b[3] - b'0') * 10 + u16::from(b[4] - b'0');
    if allow_end_of_day && hours == 24 && minutes == 0 {
        return Some(24 * 60);
    }
    if hours > 23 || minutes > 59 {
        return None;
    }
    Some(hours * 60 + minutes)
}

fn all_ascii_digits(value: &str) -> bool {
    value.bytes().all(|b| b.is_ascii_digit())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn validates_currency_amounts_and_tiers() {
        assert!(valid_currency("USD"));
        assert!(!valid_currency("usd"));
        assert!(!valid_currency("US"));

        assert!(valid_amount("0"));
        assert!(valid_amount("123456789012.123456789012"));
        assert!(!valid_amount("1234567890123"));
        assert!(!valid_amount("1."));
        assert!(!valid_amount("-1.0"));
        assert_eq!(normalize_amount("  12.50 "), Some("12.50"));

        assert!(valid_container_tier("1g"));
        assert!(valid_container_tier("64000g"));
        assert!(!valid_container_tier("0g"));
        assert!(!valid_container_tier("100000g"));
    }

    #[test]
    fn parses_window_minutes_with_optional_end_of_day() {
        assert_eq!(window_minutes("00:00", false), Some(0));
        assert_eq!(window_minutes("23:59", false), Some(23 * 60 + 59));
        assert_eq!(window_minutes("24:00", false), None);
        assert_eq!(window_minutes("24:00", true), Some(1440));
        assert_eq!(window_minutes("24:01", true), None);
    }
}
