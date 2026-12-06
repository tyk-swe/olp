use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use ed25519_dalek::SigningKey;

use super::crypto::{AuthKey, SecretError, append_go_json_string};
use super::purpose::DigestPurpose;

const MAX_MCP_KEY_PEM_BYTES: usize = 8192;
const ED25519_PKCS8_PREFIX: [u8; 16] = [
    0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20,
];

pub fn delegation_pair(
    auth: &AuthKey,
    project: &str,
    key: &str,
    agent: &str,
    member: Option<&str>,
) -> String {
    let mut encoded = Vec::new();
    encoded.push(b'[');
    append_go_json_string(&mut encoded, project);
    encoded.push(b',');
    if let Some(member_id) = member {
        append_go_json_string(&mut encoded, "member");
        encoded.push(b',');
        append_go_json_string(&mut encoded, member_id);
    } else {
        append_go_json_string(&mut encoded, key);
    }
    encoded.push(b',');
    append_go_json_string(&mut encoded, agent);
    encoded.push(b']');
    let text = String::from_utf8_lossy(&encoded);
    hex::encode(auth.digest(DigestPurpose::DelegationPair, &text))
}

pub fn digest_end_user(auth: &AuthKey, project_id: Option<&str>, identifier: &str) -> String {
    let mut encoded = Vec::new();
    encoded.push(b'[');
    if let Some(pid) = project_id {
        append_go_json_string(&mut encoded, pid);
    } else {
        encoded.extend_from_slice(b"null");
    }
    encoded.push(b',');
    append_go_json_string(&mut encoded, identifier);
    encoded.push(b']');
    let text = String::from_utf8_lossy(&encoded);
    hex::encode(auth.digest(DigestPurpose::EndUser, &text))
}

pub fn parse_bearer(raw: &[u8]) -> Result<Option<Vec<u8>>, SecretError> {
    let trimmed = std::str::from_utf8(raw)
        .map_err(|_| SecretError::InvalidBearer)?
        .trim();
    if trimmed.is_empty() || trimmed == "null" {
        return Ok(None);
    }
    let value: String = serde_json::from_str(trimmed).map_err(|_| SecretError::InvalidBearer)?;
    if value.is_empty() || value.len() > 4096 || value.contains(['\r', '\n', '\0']) {
        return Err(SecretError::InvalidBearer);
    }
    Ok(Some(value.into_bytes()))
}

pub fn parse_mcp_private_key(material: &[u8]) -> Result<SigningKey, SecretError> {
    if material.len() > MAX_MCP_KEY_PEM_BYTES {
        return Err(SecretError::SigningKeyTooLarge);
    }
    let text = std::str::from_utf8(material).map_err(|_| SecretError::InvalidSigningKeyPem)?;
    let (pem_type, mut der, trailing) =
        decode_single_pem_block(text).ok_or(SecretError::InvalidSigningKeyPem)?;
    if pem_type != "PRIVATE KEY" || !trailing.is_empty() {
        der.fill(0);
        return Err(SecretError::InvalidSigningKeyPem);
    }
    let seed = parse_pkcs8_ed25519_seed(&der);
    der.fill(0);
    let mut seed = seed?;
    let key = SigningKey::from_bytes(&seed);
    seed.fill(0);
    Ok(key)
}

fn decode_single_pem_block(text: &str) -> Option<(&str, Vec<u8>, &str)> {
    let start_header = text.find("-----BEGIN ")?;
    let after_begin = &text[start_header + 11..];
    let header_end = after_begin.find("-----")?;
    let label = &after_begin[..header_end];
    if label.is_empty() || label.contains('\n') || label.contains('\r') {
        return None;
    }
    let body_start = start_header + 11 + header_end + 5;
    let footer = format!("-----END {label}-----");
    let rest = &text[body_start..];
    let footer_pos = rest.find(&footer)?;
    let body_raw = &rest[..footer_pos];
    let after_footer = &rest[footer_pos + footer.len()..];
    let trailing = after_footer.trim_start_matches(['\r', '\n']);
    let compact: String = body_raw
        .chars()
        .filter(|c| !c.is_ascii_whitespace())
        .collect();
    let decoded = STANDARD.decode(compact).ok()?;
    Some((label, decoded, trailing))
}

fn parse_pkcs8_ed25519_seed(der: &[u8]) -> Result<[u8; 32], SecretError> {
    if der.len() == ED25519_PKCS8_PREFIX.len() + 32 && der.starts_with(&ED25519_PKCS8_PREFIX) {
        let mut seed = [0_u8; 32];
        seed.copy_from_slice(&der[ED25519_PKCS8_PREFIX.len()..]);
        return Ok(seed);
    }
    let (seq_body, rest) = read_der_tlv(der, 0x30).ok_or(SecretError::InvalidPkcs8Key)?;
    if !rest.is_empty() {
        return Err(SecretError::InvalidPkcs8Key);
    }
    let (version, after_version) =
        read_der_tlv(seq_body, 0x02).ok_or(SecretError::InvalidPkcs8Key)?;
    if version != [0x00] && version != [0x01] {
        return Err(SecretError::InvalidPkcs8Key);
    }
    let (alg_id, after_alg) =
        read_der_tlv(after_version, 0x30).ok_or(SecretError::InvalidPkcs8Key)?;
    let (oid, alg_rest) = read_der_tlv(alg_id, 0x06).ok_or(SecretError::InvalidPkcs8Key)?;
    if oid != [0x2b, 0x65, 0x70] || !alg_rest.is_empty() {
        return Err(SecretError::WrongSigningKeyAlgorithm);
    }
    let (priv_octet, _) = read_der_tlv(after_alg, 0x04).ok_or(SecretError::InvalidPkcs8Key)?;
    let (inner_seed, inner_rest) =
        read_der_tlv(priv_octet, 0x04).ok_or(SecretError::InvalidPkcs8Key)?;
    if inner_seed.len() != 32 || !inner_rest.is_empty() {
        return Err(SecretError::InvalidPkcs8Key);
    }
    let mut seed = [0_u8; 32];
    seed.copy_from_slice(inner_seed);
    Ok(seed)
}

fn read_der_tlv(input: &[u8], expected_tag: u8) -> Option<(&[u8], &[u8])> {
    let (&tag, rest) = input.split_first()?;
    if tag != expected_tag {
        return None;
    }
    let (&first_len, rest) = rest.split_first()?;
    let (len, after_len) = if first_len & 0x80 == 0 {
        (usize::from(first_len), rest)
    } else {
        let num_bytes = usize::from(first_len & 0x7f);
        if num_bytes == 0 || num_bytes > 2 || rest.len() < num_bytes {
            return None;
        }
        let mut len = 0_usize;
        for &b in &rest[..num_bytes] {
            len = (len << 8) | usize::from(b);
        }
        (len, &rest[num_bytes..])
    };
    if after_len.len() < len {
        return None;
    }
    Some((&after_len[..len], &after_len[len..]))
}

#[cfg(test)]
mod tests {
    use ed25519_dalek::{Signer, Verifier};

    use super::*;

    #[test]
    fn mcp_key_delegation_end_user_and_bearer_helpers() {
        let pem = "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIATRxT12//shcJXY4JPkKsAR4wSoq0eVrYaLDnWzevRA\n-----END PRIVATE KEY-----\n";
        let signing_key = match parse_mcp_private_key(pem.as_bytes()) {
            Ok(k) => k,
            Err(err) => panic!("pem parse failed: {err}"),
        };
        let sig = signing_key.sign(b"hello-olp-doc");
        assert!(
            signing_key
                .verifying_key()
                .verify(b"hello-olp-doc", &sig)
                .is_ok()
        );

        let doubled = format!("{pem}{pem}");
        assert!(parse_mcp_private_key(doubled.as_bytes()).is_err());
        assert!(parse_mcp_private_key(b"").is_err());

        let auth = AuthKey::new(&[0x42; 32], "install-a");
        let pair_key = delegation_pair(&auth, "proj-1", "key-1", "agent-1", None);
        let pair_member = delegation_pair(&auth, "proj-1", "key-1", "agent-1", Some("user-1"));
        assert_eq!(pair_key.len(), 64);
        assert_eq!(pair_member.len(), 64);
        assert_ne!(pair_key, pair_member);

        let eu_unassigned = digest_end_user(&auth, None, "alice");
        let eu_scoped = digest_end_user(&auth, Some("proj-1"), "alice");
        assert_eq!(eu_unassigned.len(), 64);
        assert_ne!(eu_unassigned, eu_scoped);

        assert_eq!(parse_bearer(b""), Ok(None));
        assert_eq!(parse_bearer(b"  null "), Ok(None));
        assert_eq!(parse_bearer(br#""sk-123""#), Ok(Some(b"sk-123".to_vec())));
        assert_eq!(
            parse_bearer(br#""bad\nline""#),
            Err(SecretError::InvalidBearer)
        );
        assert_eq!(parse_bearer(br#""""#), Err(SecretError::InvalidBearer));
    }
}
