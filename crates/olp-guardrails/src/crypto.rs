use std::collections::BTreeMap;
use std::fmt::Write as _;

use chrono::{DateTime, Utc};
use reqwest::Url;
use reqwest::header::{AUTHORIZATION, HOST, HeaderMap, HeaderName, HeaderValue};

const SHA256_K: [u32; 64] = [
    0x428a_2f98,
    0x7137_4491,
    0xb5c0_fbcf,
    0xe9b5_dba5,
    0x3956_c25b,
    0x59f1_11f1,
    0x923f_82a4,
    0xab1c_5ed5,
    0xd807_aa98,
    0x1283_5b01,
    0x2431_85be,
    0x550c_7dc3,
    0x72be_5d74,
    0x80de_b1fe,
    0x9bdc_06a7,
    0xc19b_f174,
    0xe49b_69c1,
    0xefbe_4786,
    0x0fc1_9dc6,
    0x240c_a1cc,
    0x2de9_2c6f,
    0x4a74_84aa,
    0x5cb0_a9dc,
    0x76f9_88da,
    0x983e_5152,
    0xa831_c66d,
    0xb003_27c8,
    0xbf59_7fc7,
    0xc6e0_0bf3,
    0xd5a7_9147,
    0x06ca_6351,
    0x1429_2967,
    0x27b7_0a85,
    0x2e1b_2138,
    0x4d2c_6dfc,
    0x5338_0d13,
    0x650a_7354,
    0x766a_0abb,
    0x81c2_c92e,
    0x9272_2c85,
    0xa2bf_e8a1,
    0xa81a_664b,
    0xc24b_8b70,
    0xc76c_51a3,
    0xd192_e819,
    0xd699_0624,
    0xf40e_3585,
    0x106a_a070,
    0x19a4_c116,
    0x1e37_6c08,
    0x2748_774c,
    0x34b0_bcb5,
    0x391c_0cb3,
    0x4ed8_aa4a,
    0x5b9c_ca4f,
    0x682e_6ff3,
    0x748f_82ee,
    0x78a5_636f,
    0x84c8_7814,
    0x8cc7_0208,
    0x90be_fffa,
    0xa450_6ceb,
    0xbef9_a3f7,
    0xc671_78f2,
];

const SHA256_H0: [u32; 8] = [
    0x6a09_e667,
    0xbb67_ae85,
    0x3c6e_f372,
    0xa54f_f53a,
    0x510e_527f,
    0x9b05_688c,
    0x1f83_d9ab,
    0x5be0_cd19,
];

pub(crate) fn sha256(data: &[u8]) -> [u8; 32] {
    let bit_len = (data.len() as u64).wrapping_mul(8);
    let pad_len = (56usize.wrapping_sub((data.len() + 1) % 64)) % 64;
    let mut buf = Vec::with_capacity(data.len() + 1 + pad_len + 8);
    buf.extend_from_slice(data);
    buf.push(0x80);
    buf.resize(buf.len() + pad_len, 0);
    buf.extend_from_slice(&bit_len.to_be_bytes());

    let mut state = SHA256_H0;
    for chunk in buf.as_chunks::<64>().0 {
        compress_sha256_block(&mut state, chunk);
    }
    let mut out = [0u8; 32];
    for (idx, word) in state.iter().enumerate() {
        out[idx * 4..idx * 4 + 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

fn compress_sha256_block(state: &mut [u32; 8], chunk: &[u8]) {
    let mut schedule = [0u32; 64];
    for (idx, slot) in schedule.iter_mut().take(16).enumerate() {
        let base = idx * 4;
        *slot = u32::from_be_bytes([
            chunk[base],
            chunk[base + 1],
            chunk[base + 2],
            chunk[base + 3],
        ]);
    }
    for idx in 16..64 {
        let s0 = schedule[idx - 15].rotate_right(7)
            ^ schedule[idx - 15].rotate_right(18)
            ^ (schedule[idx - 15] >> 3);
        let s1 = schedule[idx - 2].rotate_right(17)
            ^ schedule[idx - 2].rotate_right(19)
            ^ (schedule[idx - 2] >> 10);
        schedule[idx] = schedule[idx - 16]
            .wrapping_add(s0)
            .wrapping_add(schedule[idx - 7])
            .wrapping_add(s1);
    }
    let [
        mut va,
        mut vb,
        mut vc,
        mut vd,
        mut ve,
        mut vf,
        mut vg,
        mut vh,
    ] = *state;
    for idx in 0..64 {
        let s1 = ve.rotate_right(6) ^ ve.rotate_right(11) ^ ve.rotate_right(25);
        let ch = (ve & vf) ^ ((!ve) & vg);
        let t1 = vh
            .wrapping_add(s1)
            .wrapping_add(ch)
            .wrapping_add(SHA256_K[idx])
            .wrapping_add(schedule[idx]);
        let s0 = va.rotate_right(2) ^ va.rotate_right(13) ^ va.rotate_right(22);
        let maj = (va & vb) ^ (va & vc) ^ (vb & vc);
        let t2 = s0.wrapping_add(maj);
        vh = vg;
        vg = vf;
        vf = ve;
        ve = vd.wrapping_add(t1);
        vd = vc;
        vc = vb;
        vb = va;
        va = t1.wrapping_add(t2);
    }
    let delta = [va, vb, vc, vd, ve, vf, vg, vh];
    for (slot, add) in state.iter_mut().zip(delta) {
        *slot = slot.wrapping_add(add);
    }
}

pub(crate) fn hmac_sha256(key: &[u8], data: &[u8]) -> [u8; 32] {
    let mut block = [0u8; 64];
    if key.len() > 64 {
        let hashed = sha256(key);
        block[..32].copy_from_slice(&hashed);
    } else {
        block[..key.len()].copy_from_slice(key);
    }
    let mut inner = Vec::with_capacity(64 + data.len());
    for byte in block {
        inner.push(byte ^ 0x36);
    }
    inner.extend_from_slice(data);
    let inner_digest = sha256(&inner);

    let mut outer = [0u8; 64 + 32];
    for (dst, byte) in outer.iter_mut().take(64).zip(block) {
        *dst = byte ^ 0x5c;
    }
    outer[64..].copy_from_slice(&inner_digest);
    sha256(&outer)
}

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
    let mut out = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        let _ = write!(out, "{byte:02x}");
    }
    out
}

pub(crate) fn sha256_hex(data: &[u8]) -> String {
    hex_encode(&sha256(data))
}

pub(crate) fn crc32_ieee(data: &[u8]) -> u32 {
    let mut crc = 0xffff_ffffu32;
    for &byte in data {
        crc ^= u32::from(byte);
        for _ in 0..8 {
            let mask = (crc & 1).wrapping_neg();
            crc = (crc >> 1) ^ (0xedb8_8320u32 & mask);
        }
    }
    !crc
}

pub(crate) fn base64url_decode_nopad(input: &str) -> Option<Vec<u8>> {
    if input.len() % 4 == 1 {
        return None;
    }
    let mut out = Vec::with_capacity((input.len() * 3) / 4);
    let bytes = input.as_bytes();
    let mut idx = 0;
    while idx + 4 <= bytes.len() {
        let b0 = b64url_val(bytes[idx])?;
        let b1 = b64url_val(bytes[idx + 1])?;
        let b2 = b64url_val(bytes[idx + 2])?;
        let b3 = b64url_val(bytes[idx + 3])?;
        out.push((b0 << 2) | (b1 >> 4));
        out.push((b1 << 4) | (b2 >> 2));
        out.push((b2 << 6) | b3);
        idx += 4;
    }
    match bytes.len() - idx {
        0 => Some(out),
        2 => {
            let b0 = b64url_val(bytes[idx])?;
            let b1 = b64url_val(bytes[idx + 1])?;
            if b1 & 0x0f != 0 {
                return None;
            }
            out.push((b0 << 2) | (b1 >> 4));
            Some(out)
        }
        3 => {
            let b0 = b64url_val(bytes[idx])?;
            let b1 = b64url_val(bytes[idx + 1])?;
            let b2 = b64url_val(bytes[idx + 2])?;
            if b2 & 0x03 != 0 {
                return None;
            }
            out.push((b0 << 2) | (b1 >> 4));
            out.push((b1 << 4) | (b2 >> 2));
            Some(out)
        }
        _ => None,
    }
}

const fn b64url_val(byte: u8) -> Option<u8> {
    match byte {
        b'A'..=b'Z' => Some(byte - b'A'),
        b'a'..=b'z' => Some(byte - b'a' + 26),
        b'0'..=b'9' => Some(byte - b'0' + 52),
        b'-' => Some(62),
        b'_' => Some(63),
        _ => None,
    }
}

pub fn webhook_signature(key: &[u8], now: DateTime<Utc>, body: &[u8]) -> String {
    let timestamp = now.timestamp().to_string();
    let mut signed = Vec::with_capacity(timestamp.len() + 1 + body.len());
    signed.extend_from_slice(timestamp.as_bytes());
    signed.push(b'.');
    signed.extend_from_slice(body);
    let mac = hmac_sha256(key, &signed);
    format!("t={timestamp},v1={}", hex_encode(&mac))
}

pub(crate) struct SigV4Input<'a> {
    pub(crate) method: &'a str,
    pub(crate) url: &'a Url,
    pub(crate) payload: &'a [u8],
    pub(crate) access_key_id: &'a str,
    pub(crate) secret_access_key: &'a str,
    pub(crate) session_token: Option<&'a str>,
    pub(crate) region: &'a str,
    pub(crate) service: &'a str,
    pub(crate) now: DateTime<Utc>,
}

pub(crate) fn sign_aws_sigv4(headers: &mut HeaderMap, input: &SigV4Input<'_>) -> Result<(), ()> {
    let amz_date = input.now.format("%Y%m%dT%H%M%SZ").to_string();
    let date_stamp = input.now.format("%Y%m%d").to_string();
    let scope = format!(
        "{date_stamp}/{}/{}/aws4_request",
        input.region, input.service
    );
    let payload_hash = sha256_hex(input.payload);

    let host = input.url.host_str().ok_or(())?;
    let host_header = match input.url.port() {
        Some(port) => format!("{host}:{port}"),
        None => host.to_owned(),
    };
    headers.insert(HOST, HeaderValue::from_str(&host_header).map_err(|_| ())?);
    headers.insert(
        HeaderName::from_static("x-amz-date"),
        HeaderValue::from_str(&amz_date).map_err(|_| ())?,
    );
    if let Some(token) = input.session_token.filter(|t| !t.is_empty()) {
        headers.insert(
            HeaderName::from_static("x-amz-security-token"),
            HeaderValue::from_str(token).map_err(|_| ())?,
        );
    }
    headers.remove(AUTHORIZATION);

    let canonical_uri = aws_canonical_uri(input.url.path());
    let canonical_query = aws_canonical_query(input.url.query().unwrap_or(""));
    let (canonical_headers, signed_headers) = aws_canonical_headers(headers)?;

    let canonical_request = format!(
        "{}\n{canonical_uri}\n{canonical_query}\n{canonical_headers}\n{signed_headers}\n{payload_hash}",
        input.method
    );
    let string_to_sign = format!(
        "AWS4-HMAC-SHA256\n{amz_date}\n{scope}\n{}",
        sha256_hex(canonical_request.as_bytes())
    );
    let k_date = hmac_sha256(
        format!("AWS4{}", input.secret_access_key).as_bytes(),
        date_stamp.as_bytes(),
    );
    let k_region = hmac_sha256(&k_date, input.region.as_bytes());
    let k_service = hmac_sha256(&k_region, input.service.as_bytes());
    let k_signing = hmac_sha256(&k_service, b"aws4_request");
    let signature = hex_encode(&hmac_sha256(&k_signing, string_to_sign.as_bytes()));

    let authorization = format!(
        "AWS4-HMAC-SHA256 Credential={}/{scope}, SignedHeaders={signed_headers}, Signature={signature}",
        input.access_key_id
    );
    headers.insert(
        AUTHORIZATION,
        HeaderValue::from_str(&authorization).map_err(|_| ())?,
    );
    Ok(())
}

fn aws_canonical_uri(path: &str) -> String {
    if path.is_empty() {
        return "/".to_owned();
    }
    path.split('/')
        .map(aws_uri_encode)
        .collect::<Vec<_>>()
        .join("/")
}

fn aws_canonical_query(query: &str) -> String {
    if query.is_empty() {
        return String::new();
    }
    let mut pairs: Vec<(String, String)> = query
        .split('&')
        .filter(|part| !part.is_empty())
        .map(|part| match part.split_once('=') {
            Some((k, v)) => (aws_uri_encode(k), aws_uri_encode(v)),
            None => (aws_uri_encode(part), String::new()),
        })
        .collect();
    pairs.sort();
    pairs
        .into_iter()
        .map(|(k, v)| format!("{k}={v}"))
        .collect::<Vec<_>>()
        .join("&")
}

fn aws_canonical_headers(headers: &HeaderMap) -> Result<(String, String), ()> {
    let mut map: BTreeMap<String, Vec<String>> = BTreeMap::new();
    for (name, value) in headers {
        let val = value.to_str().map_err(|_| ())?;
        let trimmed = val.split_whitespace().collect::<Vec<_>>().join(" ");
        map.entry(name.as_str().to_ascii_lowercase())
            .or_default()
            .push(trimmed);
    }
    let mut canonical = String::new();
    let mut names = Vec::with_capacity(map.len());
    for (name, values) in map {
        let _ = writeln!(canonical, "{name}:{}", values.join(","));
        names.push(name);
    }
    Ok((canonical, names.join(";")))
}

pub(crate) fn aws_uri_encode(input: &str) -> String {
    let mut out = String::with_capacity(input.len());
    for &byte in input.as_bytes() {
        if byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.' | b'~') {
            out.push(char::from(byte));
        } else {
            let _ = write!(out, "%{byte:02X}");
        }
    }
    out
}
