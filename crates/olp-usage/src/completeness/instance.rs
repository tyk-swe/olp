use uuid::Uuid;

use crate::util::sha256::hex_lower;

pub fn sanitize_host(host: &str) -> String {
    let mut out = String::new();
    for ch in host.chars() {
        if out.len() == 48 {
            break;
        }
        match ch {
            'a'..='z' | '0'..='9' | '-' | '_' => out.push(ch),
            'A'..='Z' => out.push(ch.to_ascii_lowercase()),
            _ => out.push('-'),
        }
    }
    out
}

pub fn gateway_instance(hostname: &str) -> String {
    let pid = std::process::id();
    let epoch = Uuid::now_v7();
    process_name(&gateway_instance_label(hostname), pid, epoch)
}

fn gateway_instance_label(host: &str) -> String {
    let mut out = String::new();
    for ch in host.chars() {
        if ch == '\u{FFFD}' || ch.is_control() {
            continue;
        }
        if out.len() + ch.len_utf8() > 200 {
            break;
        }
        out.push(ch);
    }
    let trimmed = out.trim();
    if trimmed.is_empty() {
        "olp".to_owned()
    } else {
        trimmed.to_owned()
    }
}

pub fn process_name(host: &str, pid: u32, epoch: Uuid) -> String {
    let label = sanitize_host(host);
    let prefix = if label.is_empty() { "olp" } else { &label };
    format!("{prefix}-{pid}-{}", hex_lower(epoch.as_bytes()))
}
