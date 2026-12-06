use serde_json::Value;

const B64_STD: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const B64_URL: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

pub fn hex_lower(bytes: &[u8]) -> String {
    const TABLE: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(char::from(TABLE[usize::from(b >> 4)]));
        out.push(char::from(TABLE[usize::from(b & 0x0f)]));
    }
    out
}

pub fn hex_decode(input: &str) -> Option<Vec<u8>> {
    let bytes = input.as_bytes();
    if !bytes.len().is_multiple_of(2) {
        return None;
    }
    let mut out = Vec::with_capacity(bytes.len() / 2);
    for pair in bytes.as_chunks::<2>().0 {
        let hi = hex_nibble(pair[0])?;
        let lo = hex_nibble(pair[1])?;
        out.push((hi << 4) | lo);
    }
    Some(out)
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

pub fn base64_encode(input: &[u8]) -> String {
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = u32::from(chunk[0]);
        let b1 = if chunk.len() > 1 {
            u32::from(chunk[1])
        } else {
            0
        };
        let b2 = if chunk.len() > 2 {
            u32::from(chunk[2])
        } else {
            0
        };
        let triple = (b0 << 16) | (b1 << 8) | b2;
        out.push(char::from(B64_STD[((triple >> 18) & 0x3f) as usize]));
        out.push(char::from(B64_STD[((triple >> 12) & 0x3f) as usize]));
        out.push(if chunk.len() > 1 {
            char::from(B64_STD[((triple >> 6) & 0x3f) as usize])
        } else {
            '='
        });
        out.push(if chunk.len() > 2 {
            char::from(B64_STD[(triple & 0x3f) as usize])
        } else {
            '='
        });
    }
    out
}

pub fn base64_decode(input: &str) -> Option<Vec<u8>> {
    let clean: Vec<u8> = input.bytes().filter(|b| !b.is_ascii_whitespace()).collect();
    if !clean.len().is_multiple_of(4) {
        return None;
    }
    let mut out = Vec::with_capacity((clean.len() / 4) * 3);
    for (idx, chunk) in clean.as_chunks::<4>().0.iter().enumerate() {
        let is_last = (idx + 1) * 4 == clean.len();
        let v0 = b64_std_val(chunk[0])?;
        let v1 = b64_std_val(chunk[1])?;
        out.push((v0 << 2) | (v1 >> 4));
        if chunk[2] == b'=' {
            if !is_last || chunk[3] != b'=' || (v1 & 0x0f) != 0 {
                return None;
            }
            break;
        }
        let v2 = b64_std_val(chunk[2])?;
        out.push((v1 << 4) | (v2 >> 2));
        if chunk[3] == b'=' {
            if !is_last || (v2 & 0x03) != 0 {
                return None;
            }
            break;
        }
        let v3 = b64_std_val(chunk[3])?;
        out.push((v2 << 6) | v3);
    }
    Some(out)
}

pub fn base64url_encode(input: &[u8]) -> String {
    let mut out = String::with_capacity(input.len().div_ceil(3) * 4);
    for chunk in input.chunks(3) {
        let b0 = u32::from(chunk[0]);
        let b1 = if chunk.len() > 1 {
            u32::from(chunk[1])
        } else {
            0
        };
        let b2 = if chunk.len() > 2 {
            u32::from(chunk[2])
        } else {
            0
        };
        let triple = (b0 << 16) | (b1 << 8) | b2;
        out.push(char::from(B64_URL[((triple >> 18) & 0x3f) as usize]));
        out.push(char::from(B64_URL[((triple >> 12) & 0x3f) as usize]));
        if chunk.len() > 1 {
            out.push(char::from(B64_URL[((triple >> 6) & 0x3f) as usize]));
        }
        if chunk.len() > 2 {
            out.push(char::from(B64_URL[(triple & 0x3f) as usize]));
        }
    }
    out
}

pub fn base64url_decode(input: &str) -> Option<Vec<u8>> {
    let bytes = input.as_bytes();
    if bytes.len() % 4 == 1 {
        return None;
    }
    let mut out = Vec::with_capacity((bytes.len() / 4) * 3 + 2);
    for chunk in bytes.chunks(4) {
        let v0 = b64_url_val(chunk[0])?;
        let v1 = b64_url_val(chunk[1])?;
        out.push((v0 << 2) | (v1 >> 4));
        if chunk.len() == 2 {
            if (v1 & 0x0f) != 0 {
                return None;
            }
            break;
        }
        let v2 = b64_url_val(chunk[2])?;
        out.push((v1 << 4) | (v2 >> 2));
        if chunk.len() == 3 {
            if (v2 & 0x03) != 0 {
                return None;
            }
            break;
        }
        let v3 = b64_url_val(chunk[3])?;
        out.push((v2 << 6) | v3);
    }
    Some(out)
}

const fn b64_std_val(b: u8) -> Option<u8> {
    match b {
        b'A'..=b'Z' => Some(b - b'A'),
        b'a'..=b'z' => Some(b - b'a' + 26),
        b'0'..=b'9' => Some(b - b'0' + 52),
        b'+' => Some(62),
        b'/' => Some(63),
        _ => None,
    }
}

const fn b64_url_val(b: u8) -> Option<u8> {
    match b {
        b'A'..=b'Z' => Some(b - b'A'),
        b'a'..=b'z' => Some(b - b'a' + 26),
        b'0'..=b'9' => Some(b - b'0' + 52),
        b'-' => Some(62),
        b'_' => Some(63),
        _ => None,
    }
}

pub fn url_path_escape(segment: &str) -> String {
    const HEX: &[u8; 16] = b"0123456789ABCDEF";
    let mut out = String::with_capacity(segment.len());
    for byte in segment.bytes() {
        let unreserved = byte.is_ascii_alphanumeric()
            || matches!(
                byte,
                b'-' | b'.'
                    | b'_'
                    | b'~'
                    | b'!'
                    | b'$'
                    | b'&'
                    | b'\''
                    | b'('
                    | b')'
                    | b'*'
                    | b'+'
                    | b','
                    | b';'
                    | b'='
                    | b':'
                    | b'@'
            );
        if unreserved {
            out.push(char::from(byte));
        } else {
            out.push('%');
            out.push(char::from(HEX[usize::from(byte >> 4)]));
            out.push(char::from(HEX[usize::from(byte & 0x0f)]));
        }
    }
    out
}

pub fn normalize_json(raw: &[u8]) -> Result<Vec<u8>, serde_json::Error> {
    let val: Value = serde_json::from_slice(raw)?;
    serde_json::to_vec(&val)
}

pub fn same_json(left: &[u8], right: &[u8]) -> bool {
    let Ok(a) = serde_json::from_slice::<Value>(left) else {
        return false;
    };
    let Ok(b) = serde_json::from_slice::<Value>(right) else {
        return false;
    };
    a == b
}
