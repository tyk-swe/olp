use std::time::Duration;

use chrono::{DateTime, NaiveDateTime, Utc};

const MAX_RETRY_AFTER_SECONDS: u64 = (i64::MAX as u64) / 1_000_000_000;

pub fn retry_after(value: &str, now: DateTime<Utc>) -> Duration {
    parse_retry_after(value, now).unwrap_or(Duration::ZERO)
}

pub fn parse_retry_after(value: &str, now: DateTime<Utc>) -> Option<Duration> {
    let trimmed = value.trim();
    if trimmed.is_empty() {
        return None;
    }
    if trimmed.bytes().all(|b| b.is_ascii_digit()) {
        let seconds = trimmed
            .parse::<u64>()
            .unwrap_or(MAX_RETRY_AFTER_SECONDS)
            .min(MAX_RETRY_AFTER_SECONDS);
        return Some(Duration::from_secs(seconds));
    }
    let parsed = parse_http_date(trimmed)?;
    let delta = parsed.signed_duration_since(now);
    Some(delta.to_std().unwrap_or(Duration::ZERO))
}

fn parse_http_date(value: &str) -> Option<DateTime<Utc>> {
    if let Ok(dt) = DateTime::parse_from_rfc2822(value) {
        return Some(dt.with_timezone(&Utc));
    }
    for format in [
        "%a, %d %b %Y %H:%M:%S GMT",
        "%A, %d-%b-%y %H:%M:%S GMT",
        "%a %b %e %H:%M:%S %Y",
    ] {
        if let Ok(naive) = NaiveDateTime::parse_from_str(value, format) {
            return Some(naive.and_utc());
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_seconds_dates_and_rejects_invalid_values() {
        let now = DateTime::from_timestamp(1_700_000_000, 0).unwrap_or(DateTime::UNIX_EPOCH);
        assert_eq!(
            parse_retry_after(" 42 ", now),
            Some(Duration::from_secs(42))
        );
        assert_eq!(parse_retry_after("0", now), Some(Duration::ZERO));
        assert_eq!(
            parse_retry_after("99999999999999999999999999999", now),
            Some(Duration::from_secs(MAX_RETRY_AFTER_SECONDS))
        );
        assert_eq!(parse_retry_after("-5", now), None);
        assert_eq!(parse_retry_after("", now), None);

        let future = now + chrono::TimeDelta::seconds(30);
        let http_date = future.format("%a, %d %b %Y %H:%M:%S GMT").to_string();
        assert_eq!(
            parse_retry_after(&http_date, now),
            Some(Duration::from_secs(30))
        );

        let past = now - chrono::TimeDelta::seconds(10);
        let past_date = past.format("%a, %d %b %Y %H:%M:%S GMT").to_string();
        assert_eq!(parse_retry_after(&past_date, now), Some(Duration::ZERO));
        assert_eq!(retry_after("not-a-date", now), Duration::ZERO);
    }
}
