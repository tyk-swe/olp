use std::collections::BTreeMap;
use std::net::IpAddr;
use std::str::FromStr;
use std::sync::LazyLock;

use regex::Regex;

use crate::crypto::{base64url_decode_nopad, crc32_ieee};

pub(crate) fn word_char(c: char) -> bool {
    c.is_alphabetic() || c.is_numeric() || c == '_'
}

pub(crate) struct EntityTemplate {
    pub(crate) re: Regex,
    pub(crate) check: Option<fn(&str) -> bool>,
    pub(crate) prefilter: Option<fn(&str) -> bool>,
    pub(crate) width_override: Option<usize>,
}

fn tpl(
    pattern: &str,
    check: Option<fn(&str) -> bool>,
    prefilter: Option<fn(&str) -> bool>,
    width_override: Option<usize>,
) -> EntityTemplate {
    let re = match Regex::new(pattern) {
        Ok(re) => re,
        Err(err) => panic!("invalid builtin entity regex {pattern}: {err}"),
    };
    EntityTemplate {
        re,
        check,
        prefilter,
        width_override,
    }
}

pub(crate) static PII_PATTERNS: LazyLock<BTreeMap<&'static str, EntityTemplate>> = LazyLock::new(
    || {
        BTreeMap::from([
            (
                "pii.email",
                tpl(
                    r"[\p{L}\p{N}.!#$%&'*+/=?^_`{|}~-]+@[\p{L}\p{N}](?:[\p{L}\p{N}-]*[\p{L}\p{N}])?(?:\.[\p{L}\p{N}](?:[\p{L}\p{N}-]*[\p{L}\p{N}])?)+",
                    Some(valid_email),
                    None,
                    Some(3040),
                ),
            ),
            (
                "pii.phone",
                tpl(
                    r"\+?[0-9(][0-9() .-]{5,28}[0-9]",
                    Some(valid_phone),
                    None,
                    None,
                ),
            ),
            (
                "pii.payment_card",
                tpl(r"[0-9](?:[ -]?[0-9]){12,18}", Some(valid_luhn), None, None),
            ),
            (
                "pii.iban",
                tpl(
                    r"[A-Z]{2}[0-9]{2}(?: ?[A-Z0-9]){11,30}",
                    Some(valid_iban),
                    None,
                    None,
                ),
            ),
            (
                "pii.us_ssn",
                tpl(
                    r"[0-9]{3}[- ]?[0-9]{2}[- ]?[0-9]{4}",
                    Some(valid_ssn),
                    None,
                    None,
                ),
            ),
            (
                "pii.ip_address",
                tpl(
                    r"(?:[0-9]{1,3}\.){3}[0-9]{1,3}|[0-9A-Fa-f]{0,4}:[0-9A-Fa-f:]{1,40}",
                    Some(valid_ip),
                    None,
                    None,
                ),
            ),
        ])
    },
);

pub(crate) static SECRET_PATTERNS: LazyLock<BTreeMap<&'static str, EntityTemplate>> = LazyLock::new(
    || {
        BTreeMap::from([
            (
                "secret.private_key",
                tpl(
                    r"-----BEGIN (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----[\s\S]+?-----END (?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY-----",
                    None,
                    Some(|s| s.contains("PRIVATE KEY-----")),
                    None,
                ),
            ),
            (
                "secret.jwt",
                tpl(
                    r"eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+",
                    Some(valid_jwt),
                    Some(|s| s.contains("eyJ")),
                    None,
                ),
            ),
            (
                "secret.aws_access_key",
                tpl(
                    r"(?:AKIA|ASIA|AIDA|AROA)[A-Z0-9]{16}",
                    None,
                    Some(|s| {
                        s.contains("AKIA")
                            || s.contains("ASIA")
                            || s.contains("AIDA")
                            || s.contains("AROA")
                    }),
                    None,
                ),
            ),
            (
                "secret.google_cloud",
                tpl(
                    r"AIza[0-9A-Za-z_-]{35}",
                    None,
                    Some(|s| s.contains("AIza")),
                    None,
                ),
            ),
            (
                "secret.azure",
                tpl(
                    r"(?i)(?:AccountKey=[A-Za-z0-9+/]{86}==|SharedAccessSignature[ =][^\r\n]+|[?&]sig=[A-Za-z0-9%+/=_-]{20,256})",
                    None,
                    Some(|s| {
                        has_non_ascii(s)
                            || contains_ascii_fold(s, "accountkey=")
                            || contains_ascii_fold(s, "sharedaccesssignature")
                            || contains_ascii_fold(s, "sig=")
                    }),
                    None,
                ),
            ),
            (
                "secret.github",
                tpl(
                    r"(?:ghs_[0-9]+_eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+|gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{82})",
                    Some(valid_github),
                    Some(|s| s.contains('_') && (s.contains("gh") || s.contains("github_pat_"))),
                    None,
                ),
            ),
            (
                "secret.gitlab",
                tpl(
                    r"glpat-[A-Za-z0-9_-]{20,300}(?:\.[0-9a-z]{2}\.[0-9a-z]{9})?",
                    Some(valid_gitlab),
                    Some(|s| s.contains("glpat-")),
                    None,
                ),
            ),
            (
                "secret.slack",
                tpl(
                    r"(?:xox[baprs]-[A-Za-z0-9-]{10,200}|xapp-[A-Za-z0-9-]{10,200})",
                    None,
                    Some(|s| s.contains("xox") || s.contains("xapp-")),
                    None,
                ),
            ),
            (
                "secret.stripe",
                tpl(
                    r"(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,128}",
                    None,
                    Some(|s| s.contains("_live_") || s.contains("_test_")),
                    None,
                ),
            ),
            (
                "secret.openai",
                tpl(
                    r"sk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{20,200}",
                    Some(|v| !v.starts_with("sk-ant-")),
                    Some(|s| s.contains("sk-")),
                    None,
                ),
            ),
            (
                "secret.anthropic",
                tpl(
                    r"sk-ant-(?:api[0-9]{2}-)?[A-Za-z0-9_-]{20,200}",
                    None,
                    Some(|s| s.contains("sk-ant-")),
                    None,
                ),
            ),
        ])
    },
);

fn has_non_ascii(s: &str) -> bool {
    !s.is_ascii()
}

fn contains_ascii_fold(haystack: &str, lower_needle: &str) -> bool {
    let needle = lower_needle.as_bytes();
    let bytes = haystack.as_bytes();
    if needle.is_empty() || bytes.len() < needle.len() {
        return false;
    }
    let first_lower = needle[0];
    let first_upper = first_lower.to_ascii_uppercase();
    let limit = bytes.len() - needle.len();
    for i in 0..=limit {
        if bytes[i] != first_lower && bytes[i] != first_upper {
            continue;
        }
        if bytes[i + 1..i + needle.len()]
            .iter()
            .zip(&needle[1..])
            .all(|(&b, &n)| b.to_ascii_lowercase() == n)
        {
            return true;
        }
    }
    false
}

fn digits(value: &str) -> Vec<u8> {
    value.bytes().filter(u8::is_ascii_digit).collect::<Vec<_>>()
}

fn valid_email(value: &str) -> bool {
    let Some((local, domain)) = value.split_once('@') else {
        return false;
    };
    let local_len = local.chars().count();
    if !(1..=64).contains(&local_len) {
        return false;
    }
    let labels: Vec<&str> = domain.split('.').collect();
    (2..=11).contains(&labels.len())
        && labels
            .iter()
            .all(|lbl| (1..=63).contains(&lbl.chars().count()))
}

fn valid_ip(value: &str) -> bool {
    IpAddr::from_str(value).is_ok()
}

fn valid_phone(value: &str) -> bool {
    let d = digits(value);
    if value.starts_with('+') {
        return (8..=15).contains(&d.len()) && d[0] != b'0';
    }
    d.len() == 10 || (d.len() == 11 && d[0] == b'1')
}

fn valid_luhn(value: &str) -> bool {
    let d = digits(value);
    if !(13..=19).contains(&d.len()) || d.iter().all(|&b| b == b'0') {
        return false;
    }
    let mut sum = 0u32;
    for (idx, &digit) in d.iter().rev().enumerate() {
        let mut n = u32::from(digit - b'0');
        if idx % 2 == 1 {
            n *= 2;
            if n > 9 {
                n -= 9;
            }
        }
        sum += n;
    }
    sum.is_multiple_of(10)
}

fn iban_length(country: &str) -> Option<usize> {
    match country {
        "NO" => Some(15),
        "BE" => Some(16),
        "DK" | "FO" | "FI" | "GL" | "NL" | "FK" | "SD" => Some(18),
        "MK" | "SI" => Some(19),
        "AT" | "BA" | "EE" | "KZ" | "XK" | "LT" | "LU" | "MN" => Some(20),
        "HR" | "LV" | "LI" | "CH" => Some(21),
        "BH" | "BG" | "CR" | "GE" | "DE" | "IE" | "ME" | "RS" | "GB" | "VA" => Some(22),
        "GI" | "IL" | "TL" | "AE" | "IQ" | "OM" | "SO" => Some(23),
        "AD" | "CZ" | "MD" | "PK" | "RO" | "SA" | "SK" | "ES" | "SE" | "TN" | "VG" => Some(24),
        "PT" | "ST" | "LY" => Some(25),
        "IS" | "TR" => Some(26),
        "FR" | "GR" | "IT" | "MR" | "MC" | "SM" | "BI" | "DJ" => Some(27),
        "AL" | "AZ" | "CY" | "DO" | "GT" | "HU" | "LB" | "PL" | "BY" | "SV" | "HN" | "NI" => {
            Some(28)
        }
        "BR" | "PS" | "QA" | "UA" | "EG" => Some(29),
        "JO" | "KW" | "MU" | "YE" => Some(30),
        "MT" | "SC" => Some(31),
        "LC" => Some(32),
        "RU" => Some(33),
        _ => None,
    }
}

fn valid_iban(value: &str) -> bool {
    let compact: String = value.chars().filter(|&c| c != ' ').collect();
    if compact.len() < 15 || !compact.is_ascii() {
        return false;
    }
    if iban_length(&compact[..2]) != Some(compact.len()) {
        return false;
    }
    let rearranged = format!("{}{}", &compact[4..], &compact[..4]);
    let mut rem = 0u32;
    for byte in rearranged.bytes() {
        match byte {
            b'0'..=b'9' => rem = (rem * 10 + u32::from(byte - b'0')) % 97,
            b'A'..=b'Z' => rem = (rem * 100 + u32::from(byte - b'A') + 10) % 97,
            _ => return false,
        }
    }
    rem == 1
}

fn valid_ssn(value: &str) -> bool {
    let d = digits(value);
    d.len() == 9
        && &d[0..3] != b"000"
        && &d[0..3] != b"666"
        && d[0] != b'9'
        && &d[3..5] != b"00"
        && &d[5..9] != b"0000"
}

fn valid_jwt(value: &str) -> bool {
    let mut parts = value.split('.');
    let (Some(header_b64), Some(body_b64), Some(_sig), None) =
        (parts.next(), parts.next(), parts.next(), parts.next())
    else {
        return false;
    };
    let Some(header_bytes) = base64url_decode_nopad(header_b64) else {
        return false;
    };
    let Ok(header) = serde_json::from_slice::<serde_json::Value>(&header_bytes) else {
        return false;
    };
    if header
        .as_object()
        .and_then(|obj| obj.get("alg"))
        .is_none_or(serde_json::Value::is_null)
    {
        return false;
    }
    let Some(body_bytes) = base64url_decode_nopad(body_b64) else {
        return false;
    };
    serde_json::from_slice::<serde_json::Value>(&body_bytes).is_ok()
}

fn valid_github(value: &str) -> bool {
    if value.starts_with("github_pat_") {
        return true;
    }
    if let Some(rest) = value.strip_prefix("ghs_")
        && let Some((_, token)) = rest.split_once('_')
    {
        return valid_jwt(token);
    }
    if value.len() != 40 || !value.is_ascii() {
        return false;
    }
    let want = u64::from(crc32_ieee(&value.as_bytes()[4..34]));
    let suffix = &value[34..];
    for alphabet in [
        "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz",
        "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ",
    ] {
        let mut n = 0u64;
        let mut valid = true;
        for ch in suffix.chars() {
            let Some(pos) = alphabet.find(ch) else {
                valid = false;
                break;
            };
            n = n.saturating_mul(62).saturating_add(pos as u64);
        }
        if valid && n == want {
            return true;
        }
    }
    false
}

fn valid_gitlab(value: &str) -> bool {
    let parts: Vec<&str> = value.split('.').collect();
    if parts.len() == 1 {
        return (26..=70).contains(&value.len());
    }
    if parts.len() != 3 || parts[1].len() != 2 || parts[2].len() != 9 {
        return false;
    }
    let Ok(length) = u16::from_str_radix(&parts[2][..2], 36) else {
        return false;
    };
    if usize::from(length) != parts[0].len().saturating_sub("glpat-".len()) {
        return false;
    }
    let Ok(checksum) = u32::from_str_radix(&parts[2][2..], 36) else {
        return false;
    };
    checksum == crc32_ieee(&value.as_bytes()[..value.len() - 7])
}
