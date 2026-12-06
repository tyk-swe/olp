use std::future::Future;
use std::pin::Pin;

use aes_gcm::aead::{Aead, KeyInit, Payload};
use aes_gcm::{Aes256Gcm, Nonce};
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use rand::Rng;

use super::reference::{StoreError, WrappedKey};
use super::resolver::KeyUnwrapper;

pub struct LocalUnwrapper {
    cipher: Aes256Gcm,
}

impl LocalUnwrapper {
    pub fn new(kek: &[u8; 32]) -> Self {
        Self {
            cipher: Aes256Gcm::new(kek.into()),
        }
    }

    pub fn wrap(&self, key_id: &str, plaintext_key: &[u8; 32]) -> Result<String, StoreError> {
        let mut nonce_bytes = [0_u8; 12];
        rand::rng().fill_bytes(&mut nonce_bytes);
        let nonce: Nonce<aes_gcm::aes::cipher::consts::U12> = nonce_bytes.into();
        let encrypted = self
            .cipher
            .encrypt(
                &nonce,
                Payload {
                    msg: plaintext_key,
                    aad: key_id.as_bytes(),
                },
            )
            .map_err(|_| StoreError::Unavailable)?;
        let mut combined = Vec::with_capacity(12 + encrypted.len());
        combined.extend_from_slice(&nonce_bytes);
        combined.extend_from_slice(&encrypted);
        Ok(STANDARD.encode(combined))
    }
}

impl KeyUnwrapper for LocalUnwrapper {
    fn unwrap<'a>(
        &'a self,
        key: &'a WrappedKey,
    ) -> Pin<Box<dyn Future<Output = Result<[u8; 32], StoreError>> + Send + 'a>> {
        Box::pin(async move {
            let raw = STANDARD
                .decode(&key.ciphertext)
                .map_err(|_| StoreError::Unavailable)?;
            if raw.len() < 12 + 16 {
                return Err(StoreError::Unavailable);
            }
            let mut nonce_arr = [0_u8; 12];
            nonce_arr.copy_from_slice(&raw[..12]);
            let nonce: Nonce<aes_gcm::aes::cipher::consts::U12> = nonce_arr.into();
            let mut plain = self
                .cipher
                .decrypt(
                    &nonce,
                    Payload {
                        msg: &raw[12..],
                        aad: key.key_id.as_bytes(),
                    },
                )
                .map_err(|_| StoreError::Unavailable)?;
            if plain.len() != 32 {
                plain.fill(0);
                return Err(StoreError::Unavailable);
            }
            let mut out = [0_u8; 32];
            out.copy_from_slice(&plain);
            plain.fill(0);
            Ok(out)
        })
    }
}

pub(crate) fn crc32c(data: &[u8]) -> u32 {
    const POLY: u32 = 0x82f6_3b78;
    let mut crc = !0_u32;
    for &byte in data {
        crc ^= u32::from(byte);
        for _ in 0..8 {
            let mask = 0_u32.wrapping_sub(crc & 1);
            crc = (crc >> 1) ^ (POLY & mask);
        }
    }
    !crc
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeMap;

    use super::*;

    #[test]
    fn crc32c_matches_rfc3720_test_vector() {
        assert_eq!(crc32c(b"123456789"), 0xe306_9283);
    }

    #[tokio::test]
    async fn local_unwrapper_wraps_and_unwraps_256_bit_keys() {
        let unwrapper = LocalUnwrapper::new(&[0x55; 32]);
        let dek = [0x99; 32];
        let wrapped_ct = match unwrapper.wrap("alias/olp", &dek) {
            Ok(ct) => ct,
            Err(err) => panic!("wrap failed: {err}"),
        };
        let key = WrappedKey {
            store: "aws".to_owned(),
            key_id: "alias/olp".to_owned(),
            ciphertext: wrapped_ct,
            region: "us-east-1".to_owned(),
            context: BTreeMap::new(),
        };
        let decrypted = unwrapper.unwrap(&key).await;
        assert_eq!(decrypted, Ok(dek));

        let mut wrong_key_id = key.clone();
        wrong_key_id.key_id = "alias/other".to_owned();
        assert_eq!(
            unwrapper.unwrap(&wrong_key_id).await,
            Err(StoreError::Unavailable)
        );
    }
}
