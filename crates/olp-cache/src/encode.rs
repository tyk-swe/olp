use olp_domain::oif::{Document, Kind, Value};

pub fn encode_document(doc: &Document) -> Vec<u8> {
    let mut out = Vec::with_capacity(doc.raw().len());
    write_value(&mut out, &doc.root());
    out
}

fn write_value(out: &mut Vec<u8>, value: &Value) {
    match value.kind() {
        Kind::Object => {
            let mut members = value.members();
            members.sort_by(|a, b| a.name.cmp(&b.name));
            out.push(b'{');
            for (idx, member) in members.iter().enumerate() {
                if idx > 0 {
                    out.push(b',');
                }
                append_json_string(out, &member.name);
                out.push(b':');
                write_value(out, &member.value);
            }
            out.push(b'}');
        }
        Kind::Array => {
            out.push(b'[');
            for (idx, item) in value.elements().iter().enumerate() {
                if idx > 0 {
                    out.push(b',');
                }
                write_value(out, item);
            }
            out.push(b']');
        }
        Kind::String => {
            let text = value.as_str().unwrap_or_default();
            append_json_string(out, &text);
        }
        _ => {
            out.extend_from_slice(value.bytes());
        }
    }
}

pub(crate) fn append_json_string(out: &mut Vec<u8>, value: &str) {
    out.push(b'"');
    for ch in value.chars() {
        match ch {
            '"' => out.extend_from_slice(br#"\""#),
            '\\' => out.extend_from_slice(br"\\"),
            '\u{0008}' => out.extend_from_slice(br"\b"),
            '\t' => out.extend_from_slice(br"\t"),
            '\n' => out.extend_from_slice(br"\n"),
            '\u{000c}' => out.extend_from_slice(br"\f"),
            '\r' => out.extend_from_slice(br"\r"),
            '<' => out.extend_from_slice(br"\u003c"),
            '>' => out.extend_from_slice(br"\u003e"),
            '&' => out.extend_from_slice(br"\u0026"),
            '\u{2028}' => out.extend_from_slice(br"\u2028"),
            '\u{2029}' => out.extend_from_slice(br"\u2029"),
            c if (c as u32) < 0x20 => {
                let byte = c as u8;
                let hex_digits = b"0123456789abcdef";
                out.extend_from_slice(br"\u00");
                out.push(hex_digits[usize::from(byte >> 4)]);
                out.push(hex_digits[usize::from(byte & 0x0f)]);
            }
            c => {
                let mut buf = [0_u8; 4];
                out.extend_from_slice(c.encode_utf8(&mut buf).as_bytes());
            }
        }
    }
    out.push(b'"');
}

pub(crate) mod b64 {
    use serde::{Deserialize, Deserializer, Serializer};

    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

    pub fn encode(input: &[u8]) -> String {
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
            out.push(char::from(TABLE[((triple >> 18) & 0x3f) as usize]));
            out.push(char::from(TABLE[((triple >> 12) & 0x3f) as usize]));
            if chunk.len() > 1 {
                out.push(char::from(TABLE[((triple >> 6) & 0x3f) as usize]));
            } else {
                out.push('=');
            }
            if chunk.len() > 2 {
                out.push(char::from(TABLE[(triple & 0x3f) as usize]));
            } else {
                out.push('=');
            }
        }
        out
    }

    pub fn decode(input: &str) -> Result<Vec<u8>, &'static str> {
        let bytes = input.as_bytes();
        if !bytes.len().is_multiple_of(4) {
            return Err("invalid base64 length");
        }
        let mut out = Vec::with_capacity((bytes.len() / 4) * 3);
        let (chunks, _) = bytes.as_chunks::<4>();
        for (idx, chunk) in chunks.iter().enumerate() {
            let is_last = (idx + 1) * 4 == bytes.len();
            let v0 = decode_char(chunk[0])?;
            let v1 = decode_char(chunk[1])?;
            let pad2 = chunk[2] == b'=';
            let pad3 = chunk[3] == b'=';
            if (pad2 || pad3) && !is_last {
                return Err("unexpected base64 padding");
            }
            if pad2 && !pad3 {
                return Err("malformed base64 padding");
            }
            let v2 = if pad2 { 0 } else { decode_char(chunk[2])? };
            let v3 = if pad3 { 0 } else { decode_char(chunk[3])? };
            let triple = (u32::from(v0) << 18)
                | (u32::from(v1) << 12)
                | (u32::from(v2) << 6)
                | u32::from(v3);
            out.push(((triple >> 16) & 0xff) as u8);
            if !pad2 {
                out.push(((triple >> 8) & 0xff) as u8);
            }
            if !pad3 {
                out.push((triple & 0xff) as u8);
            }
        }
        Ok(out)
    }

    const fn decode_char(b: u8) -> Result<u8, &'static str> {
        match b {
            b'A'..=b'Z' => Ok(b - b'A'),
            b'a'..=b'z' => Ok(b - b'a' + 26),
            b'0'..=b'9' => Ok(b - b'0' + 52),
            b'+' => Ok(62),
            b'/' => Ok(63),
            _ => Err("invalid base64 character"),
        }
    }

    pub fn serialize_bytes<S: Serializer>(bytes: &[u8], serializer: S) -> Result<S::Ok, S::Error> {
        serializer.serialize_str(&encode(bytes))
    }

    pub fn deserialize_bytes<'de, D: Deserializer<'de>>(
        deserializer: D,
    ) -> Result<Vec<u8>, D::Error> {
        let encoded = Option::<String>::deserialize(deserializer)?;
        match encoded {
            None => Ok(Vec::new()),
            Some(s) => decode(&s).map_err(serde::de::Error::custom),
        }
    }

    pub fn serialize_frames<S: Serializer>(
        frames: &[Vec<u8>],
        serializer: S,
    ) -> Result<S::Ok, S::Error> {
        use serde::ser::SerializeSeq;
        let mut seq = serializer.serialize_seq(Some(frames.len()))?;
        for frame in frames {
            seq.serialize_element(&encode(frame))?;
        }
        seq.end()
    }

    pub fn deserialize_frames<'de, D: Deserializer<'de>>(
        deserializer: D,
    ) -> Result<Vec<Vec<u8>>, D::Error> {
        let encoded = Option::<Vec<String>>::deserialize(deserializer)?;
        match encoded {
            None => Ok(Vec::new()),
            Some(items) => items
                .into_iter()
                .map(|s| decode(&s).map_err(serde::de::Error::custom))
                .collect(),
        }
    }
}
