use olp_domain::oif::Value;

const HEX_DIGITS: &[u8; 16] = b"0123456789abcdef";

pub fn append_json_string(dst: &mut Vec<u8>, s: &str) {
    dst.push(b'"');
    let bytes = s.as_bytes();
    let mut start = 0usize;
    for (i, &c) in bytes.iter().enumerate() {
        if c >= 0x20 && c != b'"' && c != b'\\' {
            continue;
        }
        dst.extend_from_slice(&bytes[start..i]);
        match c {
            b'"' => dst.extend_from_slice(b"\\\""),
            b'\\' => dst.extend_from_slice(b"\\\\"),
            0x08 => dst.extend_from_slice(b"\\b"),
            0x0C => dst.extend_from_slice(b"\\f"),
            b'\n' => dst.extend_from_slice(b"\\n"),
            b'\r' => dst.extend_from_slice(b"\\r"),
            b'\t' => dst.extend_from_slice(b"\\t"),
            _ => dst.extend_from_slice(&[
                b'\\',
                b'u',
                b'0',
                b'0',
                HEX_DIGITS[usize::from(c >> 4)],
                HEX_DIGITS[usize::from(c & 0x0F)],
            ]),
        }
        start = i + 1;
    }
    dst.extend_from_slice(&bytes[start..]);
    dst.push(b'"');
}

pub fn sorted_object(
    raw: &str,
    root: &Value,
    replace_key: Option<&str>,
    replacement: &str,
    set_if_absent: bool,
    drop_key: Option<&str>,
) -> Vec<u8> {
    let mut out = Vec::with_capacity(raw.len() + replacement.len() + 16);
    append_sorted_object(
        &mut out,
        raw,
        root,
        replace_key,
        replacement,
        set_if_absent,
        drop_key,
    );
    out
}

pub fn append_sorted_object(
    out: &mut Vec<u8>,
    raw: &str,
    root: &Value,
    replace_key: Option<&str>,
    replacement: &str,
    set_if_absent: bool,
    drop_key: Option<&str>,
) {
    let mut entries: Vec<_> = (0..root.len())
        .filter_map(|i| root.member_entry(i))
        .collect();
    entries.sort_by(|a, b| a.name.cmp(&b.name));

    out.push(b'{');
    let mut first = true;
    let mut inserted = !set_if_absent || replace_key.is_none();

    for entry in entries {
        if drop_key == Some(entry.name.as_str()) {
            continue;
        }
        if !inserted
            && let Some(rk) = replace_key
            && entry.name.as_str() > rk
        {
            if !first {
                out.push(b',');
            }
            first = false;
            append_json_string(out, rk);
            out.push(b':');
            out.extend_from_slice(replacement.as_bytes());
            inserted = true;
        }
        if !first {
            out.push(b',');
        }
        first = false;
        out.extend_from_slice(raw[entry.key_span.as_range()].as_bytes());
        out.push(b':');
        if replace_key == Some(entry.name.as_str()) {
            out.extend_from_slice(replacement.as_bytes());
            inserted = true;
        } else {
            out.extend_from_slice(raw[entry.value_span.as_range()].as_bytes());
        }
    }

    if !inserted && let Some(rk) = replace_key {
        if !first {
            out.push(b',');
        }
        append_json_string(out, rk);
        out.push(b':');
        out.extend_from_slice(replacement.as_bytes());
    }
    out.push(b'}');
}

#[cfg(test)]
mod tests {
    use super::*;
    use olp_domain::oif::{Limits, parse_json_str};

    #[test]
    fn sorts_replaces_inserts_and_drops_object_keys() {
        let raw = r#"{"z":1,"b":"old","drop":true}"#;
        let doc = parse_json_str(raw, Limits::default()).expect("doc");
        let replaced = sorted_object(raw, &doc.root(), Some("b"), r#""new""#, true, Some("drop"));
        assert_eq!(replaced, br#"{"b":"new","z":1}"#);

        let inserted = sorted_object(raw, &doc.root(), Some("a"), "42", true, Some("drop"));
        assert_eq!(inserted, br#"{"a":42,"b":"old","z":1}"#);
    }
}
