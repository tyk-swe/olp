use std::io::Write;

use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Utc};
use flate2::Compression;
use flate2::write::ZlibEncoder;
use rand::Rng;
use subtle::ConstantTimeEq;

use crate::federated::encode_query_component;

const BASE32_ALPHABET: &[u8; 32] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
const TOTP_PERIOD_SECS: i64 = 30;
const TOTP_DIGITS_MOD: u32 = 1_000_000;

#[derive(Debug, Clone)]
pub struct TotpKey {
    pub secret: String,
    pub otpauth_url: String,
    pub qr_code: String,
}

pub fn generate_totp(issuer: &str, account_name: &str) -> TotpKey {
    let mut raw = [0_u8; 32];
    rand::rng().fill_bytes(&mut raw);
    let secret = base32_encode(&raw);
    let label = format!(
        "{}:{}",
        encode_query_component(issuer),
        encode_query_component(account_name)
    );
    let otpauth_url = format!(
        "otpauth://totp/{label}?secret={secret}&issuer={}&algorithm=SHA1&digits=6&period=30",
        encode_query_component(issuer)
    );
    let qr_code = encode_qr_png_data_url(&otpauth_url);
    TotpKey {
        secret,
        otpauth_url,
        qr_code,
    }
}

pub fn totp_counter(secret: &str, code: &str, now: DateTime<Utc>, last: i64) -> Option<i64> {
    if code.len() != 6 || !code.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let key = base32_decode(secret)?;
    let current = now.timestamp().div_euclid(TOTP_PERIOD_SECS);
    for counter in (current - 1)..=(current + 1) {
        if counter < 0 || counter <= last {
            continue;
        }
        let expected = hotp_sha1(&key, counter.cast_unsigned());
        if bool::from(expected.as_bytes().ct_eq(code.as_bytes())) {
            return Some(counter);
        }
    }
    None
}

pub fn hotp_sha1(key: &[u8], counter: u64) -> String {
    let digest = hmac_sha1(key, &counter.to_be_bytes());
    let offset = usize::from(digest[19] & 0x0f);
    let binary = (u32::from(digest[offset] & 0x7f) << 24)
        | (u32::from(digest[offset + 1]) << 16)
        | (u32::from(digest[offset + 2]) << 8)
        | u32::from(digest[offset + 3]);
    let otp = binary % TOTP_DIGITS_MOD;
    format!("{otp:06}")
}

pub fn base32_encode(data: &[u8]) -> String {
    let mut out = String::with_capacity((data.len() * 8).div_ceil(5));
    let mut buffer: u32 = 0;
    let mut bits: u32 = 0;
    for &byte in data {
        buffer = (buffer << 8) | u32::from(byte);
        bits += 8;
        while bits >= 5 {
            bits -= 5;
            let idx = ((buffer >> bits) & 0x1f) as usize;
            out.push(char::from(BASE32_ALPHABET[idx]));
        }
    }
    if bits > 0 {
        let idx = ((buffer << (5 - bits)) & 0x1f) as usize;
        out.push(char::from(BASE32_ALPHABET[idx]));
    }
    out
}

pub fn base32_decode(input: &str) -> Option<Vec<u8>> {
    let trimmed = input.trim().trim_end_matches('=');
    let mut out = Vec::with_capacity((trimmed.len() * 5) / 8);
    let mut buffer: u32 = 0;
    let mut bits: u32 = 0;
    for byte in trimmed.bytes() {
        let val = match byte.to_ascii_uppercase() {
            b'A'..=b'Z' => u32::from(byte.to_ascii_uppercase() - b'A'),
            b'2'..=b'7' => u32::from(byte - b'2' + 26),
            _ => return None,
        };
        buffer = (buffer << 5) | val;
        bits += 5;
        if bits >= 8 {
            bits -= 8;
            out.push(((buffer >> bits) & 0xff) as u8);
        }
    }
    Some(out)
}

pub fn hmac_sha1(key: &[u8], message: &[u8]) -> [u8; 20] {
    let mut block_key = [0_u8; 64];
    if key.len() > 64 {
        let hashed = sha1(key);
        block_key[..20].copy_from_slice(&hashed);
    } else {
        block_key[..key.len()].copy_from_slice(key);
    }
    let mut ipad = [0x36_u8; 64];
    let mut opad = [0x5c_u8; 64];
    for i in 0..64 {
        ipad[i] ^= block_key[i];
        opad[i] ^= block_key[i];
    }
    let mut inner_input = Vec::with_capacity(64 + message.len());
    inner_input.extend_from_slice(&ipad);
    inner_input.extend_from_slice(message);
    let inner_hash = sha1(&inner_input);

    let mut outer_input = [0_u8; 84];
    outer_input[..64].copy_from_slice(&opad);
    outer_input[64..].copy_from_slice(&inner_hash);
    sha1(&outer_input)
}

pub fn sha1(data: &[u8]) -> [u8; 20] {
    let mut state: [u32; 5] = [
        0x6745_2301,
        0xEFCD_AB89,
        0x98BA_DCFE,
        0x1032_5476,
        0xC3D2_E1F0,
    ];
    let bit_len = (data.len() as u64).wrapping_mul(8);
    let mut padded = Vec::with_capacity(data.len() + 72);
    padded.extend_from_slice(data);
    padded.push(0x80);
    while (padded.len() % 64) != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());

    for chunk in padded.as_chunks::<64>().0 {
        let mut words = [0_u32; 80];
        for idx in 0..16 {
            words[idx] = u32::from_be_bytes([
                chunk[idx * 4],
                chunk[idx * 4 + 1],
                chunk[idx * 4 + 2],
                chunk[idx * 4 + 3],
            ]);
        }
        for idx in 16..80 {
            words[idx] = (words[idx - 3] ^ words[idx - 8] ^ words[idx - 14] ^ words[idx - 16])
                .rotate_left(1);
        }
        let [mut reg_a, mut reg_b, mut reg_c, mut reg_d, mut reg_e] = state;
        for (idx, &word) in words.iter().enumerate() {
            let (mix, round_k) = match idx {
                0..=19 => ((reg_b & reg_c) | ((!reg_b) & reg_d), 0x5A82_7999_u32),
                20..=39 => (reg_b ^ reg_c ^ reg_d, 0x6ED9_EBA1_u32),
                40..=59 => (
                    (reg_b & reg_c) | (reg_b & reg_d) | (reg_c & reg_d),
                    0x8F1B_BCDC_u32,
                ),
                _ => (reg_b ^ reg_c ^ reg_d, 0xCA62_C1D6_u32),
            };
            let temp = reg_a
                .rotate_left(5)
                .wrapping_add(mix)
                .wrapping_add(reg_e)
                .wrapping_add(round_k)
                .wrapping_add(word);
            reg_e = reg_d;
            reg_d = reg_c;
            reg_c = reg_b.rotate_left(30);
            reg_b = reg_a;
            reg_a = temp;
        }
        state[0] = state[0].wrapping_add(reg_a);
        state[1] = state[1].wrapping_add(reg_b);
        state[2] = state[2].wrapping_add(reg_c);
        state[3] = state[3].wrapping_add(reg_d);
        state[4] = state[4].wrapping_add(reg_e);
    }

    let mut out = [0_u8; 20];
    for (idx, word) in state.iter().enumerate() {
        out[idx * 4..(idx + 1) * 4].copy_from_slice(&word.to_be_bytes());
    }
    out
}

fn encode_qr_png_data_url(payload: &str) -> String {
    let matrix = render_placeholder_qr_grid(payload);
    let png = encode_grayscale_png(&matrix);
    format!("data:image/png;base64,{}", STANDARD.encode(&png))
}

fn render_placeholder_qr_grid(payload: &str) -> Vec<Vec<u8>> {
    let size = 33_usize;
    let mut grid = vec![vec![255_u8; size]; size];
    draw_finder(&mut grid, 2, 2);
    draw_finder(&mut grid, 2, size - 9);
    draw_finder(&mut grid, size - 9, 2);
    let digest = sha1(payload.as_bytes());
    for (r, row) in grid.iter_mut().enumerate().take(size - 2).skip(2) {
        for (c, cell) in row.iter_mut().enumerate().take(size - 2).skip(2) {
            if in_finder(r, c, size) {
                continue;
            }
            let idx = (r * size + c) % 160;
            let bit = (digest[idx / 8] >> (idx % 8)) & 1;
            if bit == 1 {
                *cell = 0;
            }
        }
    }
    grid
}

fn draw_finder(grid: &mut [Vec<u8>], top: usize, left: usize) {
    for dr in 0..7 {
        for dc in 0..7 {
            let border = dr == 0 || dr == 6 || dc == 0 || dc == 6;
            let center = (2..=4).contains(&dr) && (2..=4).contains(&dc);
            if border || center {
                grid[top + dr][left + dc] = 0;
            }
        }
    }
}

const fn in_finder(r: usize, c: usize, size: usize) -> bool {
    (r < 10 && (c < 10 || c + 10 >= size)) || (r + 10 >= size && c < 10)
}

fn encode_grayscale_png(grid: &[Vec<u8>]) -> Vec<u8> {
    let scale = 4_usize;
    let dim = grid.len() * scale;
    let dim_u32 = u32::try_from(dim).unwrap_or(0);
    let mut raw_scanlines = Vec::with_capacity(dim * (dim + 1));
    for row in grid {
        let mut line = Vec::with_capacity(dim + 1);
        line.push(0);
        for &px in row {
            line.extend(std::iter::repeat_n(px, scale));
        }
        for _ in 0..scale {
            raw_scanlines.extend_from_slice(&line);
        }
    }
    let mut encoder = ZlibEncoder::new(Vec::new(), Compression::default());
    let _ = encoder.write_all(&raw_scanlines);
    let compressed = encoder.finish().unwrap_or_default();

    let mut png = Vec::new();
    png.extend_from_slice(b"\x89PNG\r\n\x1a\n");
    let mut ihdr = Vec::with_capacity(13);
    ihdr.extend_from_slice(&dim_u32.to_be_bytes());
    ihdr.extend_from_slice(&dim_u32.to_be_bytes());
    ihdr.extend_from_slice(&[8, 0, 0, 0, 0]);
    write_png_chunk(&mut png, *b"IHDR", &ihdr);
    write_png_chunk(&mut png, *b"IDAT", &compressed);
    write_png_chunk(&mut png, *b"IEND", &[]);
    png
}

fn write_png_chunk(out: &mut Vec<u8>, chunk_type: [u8; 4], data: &[u8]) {
    let len = u32::try_from(data.len()).unwrap_or(0);
    out.extend_from_slice(&len.to_be_bytes());
    out.extend_from_slice(&chunk_type);
    out.extend_from_slice(data);
    let mut crc_input = Vec::with_capacity(4 + data.len());
    crc_input.extend_from_slice(&chunk_type);
    crc_input.extend_from_slice(data);
    out.extend_from_slice(&crc32(&crc_input).to_be_bytes());
}

fn crc32(bytes: &[u8]) -> u32 {
    let mut crc = 0xffff_ffff_u32;
    for &byte in bytes {
        crc ^= u32::from(byte);
        for _ in 0..8 {
            let mask = (crc & 1).wrapping_neg();
            crc = (crc >> 1) ^ (0xedb8_8320 & mask);
        }
    }
    !crc
}
