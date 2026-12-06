use std::path::Path;

use chrono::{DateTime, Datelike, FixedOffset, Timelike, Utc};

const ZONEINFO_DIRS: &[&str] = &["/usr/share/zoneinfo", "/usr/lib/zoneinfo", "/etc/zoneinfo"];

#[derive(Debug, Clone)]
pub struct TimeZone {
    transitions: Vec<(i64, usize)>,
    types: Vec<LocalType>,
    footer: Option<PosixTz>,
}

#[derive(Debug, Clone, Copy)]
struct LocalType {
    utoff: i32,
}

#[derive(Debug, Clone)]
struct PosixTz {
    std_offset: i32,
    dst: Option<PosixDst>,
}

#[derive(Debug, Clone)]
struct PosixDst {
    dst_offset: i32,
    start: PosixRule,
    end: PosixRule,
}

#[derive(Debug, Clone, Copy)]
struct PosixRule {
    month: u32,
    week: u32,
    day: u32,
    secs: i32,
}

impl TimeZone {
    pub fn utc() -> Self {
        Self {
            transitions: Vec::new(),
            types: vec![LocalType { utoff: 0 }],
            footer: None,
        }
    }

    pub fn load(name: &str) -> Option<Self> {
        if name.is_empty()
            || name.starts_with('/')
            || name.contains("..")
            || name.contains('\0')
            || name == "Local"
        {
            return None;
        }
        if matches!(name, "UTC" | "Etc/UTC" | "GMT" | "Etc/GMT") {
            return Some(Self::utc());
        }
        for dir in ZONEINFO_DIRS {
            let candidate = Path::new(dir).join(name);
            if let Ok(bytes) = std::fs::read(&candidate)
                && let Some(tz) = parse_tzif(&bytes)
            {
                return Some(tz);
            }
        }
        None
    }

    pub fn offset_seconds(&self, utc: DateTime<Utc>) -> i32 {
        let ts = utc.timestamp();
        if let Some(&(last_ts, _)) = self.transitions.last()
            && ts >= last_ts
            && let Some(ref posix) = self.footer
        {
            return posix.offset_at(utc);
        }
        let idx = self.transitions.partition_point(|&(t, _)| t <= ts);
        if idx == 0 {
            return self.types.first().map_or(0, |t| t.utoff);
        }
        let type_idx = self.transitions[idx - 1].1;
        self.types.get(type_idx).map_or(0, |t| t.utoff)
    }

    pub fn local_iso_weekday_and_minutes(&self, utc: DateTime<Utc>) -> (u32, u16) {
        let offset_secs = self.offset_seconds(utc);
        let offset = FixedOffset::east_opt(offset_secs)
            .unwrap_or_else(|| FixedOffset::east_opt(0).unwrap_or_else(|| unreachable!()));
        let local = utc.with_timezone(&offset);
        let weekday = local.weekday().number_from_monday();
        #[allow(
            clippy::cast_possible_truncation,
            reason = "hour * 60 + minute is at most 1439"
        )]
        let minutes = (local.hour() * 60 + local.minute()) as u16;
        (weekday, minutes)
    }
}

fn parse_tzif(data: &[u8]) -> Option<TimeZone> {
    if data.len() < 44 || &data[0..4] != b"TZif" {
        return None;
    }
    let version = data[4];
    let v1_len = tzif_block_size(data, false)?;
    if (version == b'2' || version == b'3') && data.len() > v1_len + 44 {
        let v2_slice = &data[v1_len..];
        if &v2_slice[0..4] == b"TZif" {
            let v2_len = tzif_block_size(v2_slice, true)?;
            let mut tz = parse_tzif_block(v2_slice, true)?;
            let footer_raw = v2_slice.get(v2_len..)?;
            let footer_str = std::str::from_utf8(footer_raw).ok()?.trim();
            if !footer_str.is_empty() {
                tz.footer = parse_posix_tz(footer_str);
            }
            return Some(tz);
        }
    }
    parse_tzif_block(data, false)
}

fn read_u32_be(data: &[u8], offset: usize) -> Option<usize> {
    let slice = data.get(offset..offset + 4)?;
    Some(u32::from_be_bytes([slice[0], slice[1], slice[2], slice[3]]) as usize)
}

fn tzif_block_size(data: &[u8], wide: bool) -> Option<usize> {
    let isutcnt = read_u32_be(data, 20)?;
    let isstdcnt = read_u32_be(data, 24)?;
    let leapcnt = read_u32_be(data, 28)?;
    let timecnt = read_u32_be(data, 32)?;
    let typecnt = read_u32_be(data, 36)?;
    let charcnt = read_u32_be(data, 40)?;
    let time_size = if wide { 8 } else { 4 };
    let leap_size = if wide { 12 } else { 8 };
    let total = 44_usize
        .checked_add(timecnt.checked_mul(time_size)?)?
        .checked_add(timecnt)?
        .checked_add(typecnt.checked_mul(6)?)?
        .checked_add(charcnt)?
        .checked_add(leapcnt.checked_mul(leap_size)?)?
        .checked_add(isstdcnt)?
        .checked_add(isutcnt)?;
    (total <= data.len()).then_some(total)
}

fn parse_tzif_block(data: &[u8], wide: bool) -> Option<TimeZone> {
    let timecnt = read_u32_be(data, 32)?;
    let typecnt = read_u32_be(data, 36)?;
    if typecnt == 0 {
        return None;
    }
    let time_size = if wide { 8 } else { 4 };
    let mut pos = 44;
    let mut times = Vec::with_capacity(timecnt);
    for _ in 0..timecnt {
        let ts = if wide {
            let b = data.get(pos..pos + 8)?;
            i64::from_be_bytes([b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7]])
        } else {
            let b = data.get(pos..pos + 4)?;
            i64::from(i32::from_be_bytes([b[0], b[1], b[2], b[3]]))
        };
        times.push(ts);
        pos += time_size;
    }
    let mut transitions = Vec::with_capacity(timecnt);
    for ts in times {
        let idx = usize::from(*data.get(pos)?);
        if idx >= typecnt {
            return None;
        }
        transitions.push((ts, idx));
        pos += 1;
    }
    let mut types = Vec::with_capacity(typecnt);
    for _ in 0..typecnt {
        let b = data.get(pos..pos + 6)?;
        let utoff = i32::from_be_bytes([b[0], b[1], b[2], b[3]]);
        types.push(LocalType { utoff });
        pos += 6;
    }
    Some(TimeZone {
        transitions,
        types,
        footer: None,
    })
}

fn parse_posix_tz(spec: &str) -> Option<PosixTz> {
    let rest = skip_tz_name(spec)?;
    let (std_posix_offset, rest) = parse_posix_offset(rest)?;
    let std_offset = -std_posix_offset;
    if rest.is_empty() {
        return Some(PosixTz {
            std_offset,
            dst: None,
        });
    }
    let rest = skip_tz_name(rest)?;
    let (dst_offset, rest) = if rest.starts_with(',') || rest.is_empty() {
        (std_offset + 3600, rest)
    } else {
        let (off, after) = parse_posix_offset(rest)?;
        (-off, after)
    };
    let rest = rest.strip_prefix(',')?;
    let (start_str, end_str) = rest.split_once(',')?;
    let start = parse_posix_m_rule(start_str)?;
    let end = parse_posix_m_rule(end_str)?;
    Some(PosixTz {
        std_offset,
        dst: Some(PosixDst {
            dst_offset,
            start,
            end,
        }),
    })
}

fn skip_tz_name(input: &str) -> Option<&str> {
    if let Some(after) = input.strip_prefix('<') {
        let end = after.find('>')?;
        return Some(&after[end + 1..]);
    }
    let idx = input
        .find(|c: char| !c.is_ascii_alphabetic())
        .unwrap_or(input.len());
    (idx >= 3).then_some(&input[idx..])
}

fn parse_posix_offset(input: &str) -> Option<(i32, &str)> {
    let (sign, rest) = match input.as_bytes().first() {
        Some(b'+') => (1_i32, &input[1..]),
        Some(b'-') => (-1_i32, &input[1..]),
        _ => (1_i32, input),
    };
    let end = rest
        .find(|c: char| !(c.is_ascii_digit() || c == ':'))
        .unwrap_or(rest.len());
    let secs = parse_hms(&rest[..end])?;
    Some((sign * secs, &rest[end..]))
}

fn parse_hms(text: &str) -> Option<i32> {
    let mut parts = text.split(':');
    let hours: i32 = parts.next()?.parse().ok()?;
    let mins: i32 = parts.next().map_or(Ok(0), str::parse).ok()?;
    let secs: i32 = parts.next().map_or(Ok(0), str::parse).ok()?;
    if parts.next().is_some() {
        return None;
    }
    Some(hours * 3600 + mins * 60 + secs)
}

fn parse_posix_m_rule(rule: &str) -> Option<PosixRule> {
    let body = rule.strip_prefix('M')?;
    let (date_part, time_part) = match body.split_once('/') {
        Some((d, t)) => (d, Some(t)),
        None => (body, None),
    };
    let mut parts = date_part.split('.');
    let month: u32 = parts.next()?.parse().ok()?;
    let week: u32 = parts.next()?.parse().ok()?;
    let day: u32 = parts.next()?.parse().ok()?;
    if parts.next().is_some() || !(1..=12).contains(&month) || !(1..=5).contains(&week) || day > 6 {
        return None;
    }
    let secs = match time_part {
        Some(t) => {
            let (sign, rest) = match t.as_bytes().first() {
                Some(b'-') => (-1_i32, &t[1..]),
                Some(b'+') => (1_i32, &t[1..]),
                _ => (1_i32, t),
            };
            sign * parse_hms(rest)?
        }
        None => 2 * 3600,
    };
    Some(PosixRule {
        month,
        week,
        day,
        secs,
    })
}

impl PosixTz {
    fn offset_at(&self, utc: DateTime<Utc>) -> i32 {
        let Some(ref dst) = self.dst else {
            return self.std_offset;
        };
        let year = utc.year();
        let start_ts = rule_timestamp(year, dst.start, self.std_offset);
        let end_ts = rule_timestamp(year, dst.end, dst.dst_offset);
        let ts = utc.timestamp();
        let in_dst = if start_ts < end_ts {
            ts >= start_ts && ts < end_ts
        } else {
            ts >= start_ts || ts < end_ts
        };
        if in_dst {
            dst.dst_offset
        } else {
            self.std_offset
        }
    }
}

fn rule_timestamp(year: i32, rule: PosixRule, local_offset: i32) -> i64 {
    let first =
        chrono::NaiveDate::from_ymd_opt(year, rule.month, 1).unwrap_or(chrono::NaiveDate::MIN);
    let first_dow = first.weekday().num_days_from_sunday();
    let offset_days = (rule.day + 7 - first_dow) % 7;
    let mut day_of_month = 1 + offset_days + (rule.week - 1) * 7;
    let days_in_month = days_in_month(year, rule.month);
    while day_of_month > days_in_month {
        day_of_month -= 7;
    }
    let date = chrono::NaiveDate::from_ymd_opt(year, rule.month, day_of_month).unwrap_or(first);
    let midnight = date
        .and_hms_opt(0, 0, 0)
        .map_or(0, |dt| dt.and_utc().timestamp());
    midnight + i64::from(rule.secs) - i64::from(local_offset)
}

const fn days_in_month(year: i32, month: u32) -> u32 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        2 => {
            if (year % 4 == 0 && year % 100 != 0) || year % 400 == 0 {
                29
            } else {
                28
            }
        }
        _ => 30,
    }
}
