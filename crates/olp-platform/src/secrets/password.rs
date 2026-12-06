use argon2::{Algorithm, Argon2, Params, Version};
use base64::Engine;
use base64::engine::general_purpose::STANDARD_NO_PAD;
use rand::Rng;
use subtle::ConstantTimeEq;

use super::crypto::SecretError;

pub const ARGON2_MEMORY_KIB: u32 = 65_536;
pub const ARGON2_TIME_COST: u32 = 3;
pub const ARGON2_PARALLELISM: u32 = 2;
const ARGON2_SALT_LEN: usize = 16;
const ARGON2_HASH_LEN: usize = 32;
const MAX_PASSWORD_BYTES: usize = 4096;
const PHC_PREFIX: &str = "$argon2id$v=19$m=65536,t=3,p=2";

fn argon2_instance() -> Result<Argon2<'static>, SecretError> {
    let params = Params::new(
        ARGON2_MEMORY_KIB,
        ARGON2_TIME_COST,
        ARGON2_PARALLELISM,
        Some(ARGON2_HASH_LEN),
    )
    .map_err(|_| SecretError::PasswordHashFailed)?;
    Ok(Argon2::new(Algorithm::Argon2id, Version::V0x13, params))
}

pub fn hash_password(password: &str) -> Result<String, SecretError> {
    let mut salt = [0_u8; ARGON2_SALT_LEN];
    rand::rng().fill_bytes(&mut salt);
    hash_password_with_salt(password, &salt)
}

pub fn hash_password_with_salt(
    password: &str,
    salt: &[u8; ARGON2_SALT_LEN],
) -> Result<String, SecretError> {
    let hasher = argon2_instance()?;
    let mut digest = [0_u8; ARGON2_HASH_LEN];
    hasher
        .hash_password_into(password.as_bytes(), salt, &mut digest)
        .map_err(|_| SecretError::PasswordHashFailed)?;
    let encoded_salt = STANDARD_NO_PAD.encode(salt);
    let encoded_digest = STANDARD_NO_PAD.encode(digest);
    Ok(format!("{PHC_PREFIX}${encoded_salt}${encoded_digest}"))
}

pub fn verify_password(password: &str, encoded: &str) -> bool {
    if password.len() > MAX_PASSWORD_BYTES {
        return false;
    }
    let parts: Vec<&str> = encoded.split('$').collect();
    if parts.len() != 6 {
        return false;
    }
    if parts[0..4].join("$") != PHC_PREFIX {
        return false;
    }
    let Ok(salt) = STANDARD_NO_PAD.decode(parts[4]) else {
        return false;
    };
    if salt.len() != ARGON2_SALT_LEN {
        return false;
    }
    let Ok(expected) = STANDARD_NO_PAD.decode(parts[5]) else {
        return false;
    };
    if expected.len() != ARGON2_HASH_LEN {
        return false;
    }
    let Ok(hasher) = argon2_instance() else {
        return false;
    };
    let mut actual = [0_u8; ARGON2_HASH_LEN];
    if hasher
        .hash_password_into(password.as_bytes(), &salt, &mut actual)
        .is_err()
    {
        return false;
    }
    bool::from(actual.ct_eq(expected.as_slice()))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn argon2id_matches_go_wire_phc_vector() {
        let salt = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16];
        let go_phc = "$argon2id$v=19$m=65536,t=3,p=2$AQIDBAUGBwgJCgsMDQ4PEA$A7TRZZND2QzQChksv6a+hezR6wbuUrVbBl35hd9tJyQ";
        let produced = hash_password_with_salt("correct horse", &salt);
        assert_eq!(produced.ok().as_deref(), Some(go_phc));
        assert!(verify_password("correct horse", go_phc));
        assert!(!verify_password("wrong horse", go_phc));
    }

    #[test]
    fn password_roundtrip_and_malformed_record_rejection() {
        let first = match hash_password("correct horse") {
            Ok(h) => h,
            Err(err) => panic!("hash_password failed: {err}"),
        };
        let second = match hash_password("correct horse") {
            Ok(h) => h,
            Err(err) => panic!("hash_password failed: {err}"),
        };
        assert_ne!(first, second);
        assert!(verify_password("correct horse", &first));
        assert!(verify_password("correct horse", &second));
        assert!(!verify_password("wrong horse", &first));

        let parts: Vec<&str> = first.split('$').collect();
        let replace = |idx: usize, val: &str| {
            let mut copy = parts.clone();
            copy[idx] = val;
            copy.join("$")
        };
        for bad in [
            String::new(),
            first[..first.len() - 4].to_owned(),
            replace(1, "argon2i"),
            replace(3, "m=8,t=1,p=1"),
            replace(4, "!!!"),
            replace(5, "!!!"),
            replace(5, &parts[5][..8]),
        ] {
            assert!(!verify_password("correct horse", &bad));
        }
        assert!(!verify_password(&"x".repeat(4097), &first));
    }
}
