use chrono::{DateTime, Datelike, NaiveDate, TimeZone, Utc};

pub fn parse_cycle_anchor(anchor: &str) -> Option<NaiveDate> {
    let parsed = NaiveDate::parse_from_str(anchor, "%Y-%m-%d").ok()?;
    (parsed.format("%Y-%m-%d").to_string() == anchor).then_some(parsed)
}

pub fn next_monthly_reset(anchor: &str, now: DateTime<Utc>) -> Option<DateTime<Utc>> {
    let parsed = parse_cycle_anchor(anchor)?;
    let anchor_day = parsed.day();
    let utc_now = now;
    let base_year = utc_now.year();
    let base_month = utc_now.month();
    for offset in 0..=1u32 {
        let (year, month) = add_months(base_year, base_month, offset);
        let day = anchor_day.min(days_in_month(year, month));
        let candidate = Utc.with_ymd_and_hms(year, month, day, 0, 0, 0).single()?;
        if candidate > utc_now {
            return Some(candidate);
        }
    }
    None
}

const fn add_months(year: i32, month: u32, offset: u32) -> (i32, u32) {
    let total = (month - 1) + offset;
    #[allow(
        clippy::cast_possible_wrap,
        reason = "offset is 0 or 1 so total / 12 is 0 or 1"
    )]
    let next_year = year + (total / 12) as i32;
    (next_year, (total % 12) + 1)
}

fn days_in_month(year: i32, month: u32) -> u32 {
    let (next_year, next_month) = add_months(year, month, 1);
    let first_next = NaiveDate::from_ymd_opt(next_year, next_month, 1);
    let first_this = NaiveDate::from_ymd_opt(year, month, 1);
    match (first_this, first_next) {
        (Some(a), Some(b)) => u32::try_from((b - a).num_days()).unwrap_or(28),
        _ => 28,
    }
}
