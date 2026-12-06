use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chrono::{DateTime, Datelike, Duration, NaiveDate, Timelike, Utc};
use p256::ecdsa::signature::Signer as _;
use p256::ecdsa::{DerSignature as P256DerSignature, SigningKey as P256SigningKey, VerifyingKey};
use p256::pkcs8::{DecodePublicKey as _, EncodePublicKey as _};
use rand::Rng;
use rsa::pkcs8::{DecodePrivateKey as _, EncodePrivateKey as _};
use rsa::traits::PublicKeyParts;
use sha2::Sha256;

use super::types::{SamlError, SamlSigningKey};

const OID_RSA_ENCRYPTION: &[u8] = &[0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x01];
const OID_SHA256_WITH_RSA: &[u8] = &[0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x0b];
const OID_EC_PUBLIC_KEY: &[u8] = &[0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01];
const OID_PRIME256V1: &[u8] = &[0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07];
const OID_ECDSA_WITH_SHA256: &[u8] = &[0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02];
const OID_COMMON_NAME: &[u8] = &[0x55, 0x04, 0x03];
const OID_KEY_USAGE: &[u8] = &[0x55, 0x1d, 0x0f];
const OID_BASIC_CONSTRAINTS: &[u8] = &[0x55, 0x1d, 0x13];

#[derive(Debug, Clone)]
pub enum SigningPublicKey {
    Rsa(rsa::PublicKey),
    P256(VerifyingKey),
}

#[derive(Debug, Clone)]
pub struct X509Cert {
    pub raw_der: Vec<u8>,
    pub not_before: DateTime<Utc>,
    pub not_after: DateTime<Utc>,
    pub public_key: SigningPublicKey,
}

impl X509Cert {
    pub fn is_valid_at(&self, now: DateTime<Utc>) -> bool {
        now >= self.not_before && now <= self.not_after
    }
}

pub fn parse_x509_der(der: &[u8]) -> Result<X509Cert, SamlError> {
    let mut root = DerReader::new(der);
    let cert_body = root.read_tlv(0x30)?;
    root.ensure_empty()?;

    let mut cert_seq = DerReader::new(cert_body);
    let tbs_body = cert_seq.read_tlv(0x30)?;
    let _sig_alg = cert_seq.read_tlv(0x30)?;
    let _sig_val = cert_seq.read_tlv(0x03)?;
    cert_seq.ensure_empty()?;

    let mut tbs = DerReader::new(tbs_body);
    if tbs.peek_tag() == Some(0xa0) {
        let _version = tbs.read_tlv(0xa0)?;
    }
    let _serial = tbs.read_tlv(0x02)?;
    let _tbs_sig_alg = tbs.read_tlv(0x30)?;
    let _issuer = tbs.read_tlv(0x30)?;
    let validity_body = tbs.read_tlv(0x30)?;
    let (not_before, not_after) = parse_validity(validity_body)?;
    let _subject = tbs.read_tlv(0x30)?;
    let spki_der = tbs.read_full_tlv(0x30)?;
    let public_key = parse_spki(spki_der)?;

    Ok(X509Cert {
        raw_der: der.to_vec(),
        not_before,
        not_after,
        public_key,
    })
}

pub fn encode_pem_certificate(der: &[u8]) -> String {
    let encoded = STANDARD.encode(der);
    let mut out = String::with_capacity(encoded.len() + 64);
    out.push_str("-----BEGIN CERTIFICATE-----\n");
    for chunk in encoded.as_bytes().chunks(64) {
        if let Ok(line) = std::str::from_utf8(chunk) {
            out.push_str(line);
            out.push('\n');
        }
    }
    out.push_str("-----END CERTIFICATE-----\n");
    out
}

pub fn generate_sp_signing_key() -> Result<SamlSigningKey, SamlError> {
    let private_key = rsa::PrivateKey::new(&mut rand::rng(), 2048)
        .map_err(|_| SamlError::document("failed to generate SP signing key"))?;
    let now = Utc::now();
    let certificate = build_self_signed_rsa_cert(
        &private_key,
        "OpenLLMProxy SAML signing",
        now - Duration::minutes(1),
        now + Duration::days(3650),
    )?;
    let pkcs8_doc = private_key
        .to_pkcs8_der()
        .map_err(|_| SamlError::document("failed to encode SP signing key"))?;
    Ok(SamlSigningKey {
        private: pkcs8_doc.as_bytes().to_vec(),
        certificate,
    })
}

pub fn parse_sp_rsa_private_key(pkcs8_der: &[u8]) -> Result<rsa::PrivateKey, SamlError> {
    rsa::PrivateKey::from_pkcs8_der(pkcs8_der)
        .map_err(|_| SamlError::document("invalid SAML signing key"))
}

pub fn build_self_signed_rsa_cert(
    private_key: &rsa::PrivateKey,
    common_name: &str,
    not_before: DateTime<Utc>,
    not_after: DateTime<Utc>,
) -> Result<Vec<u8>, SamlError> {
    let spki_doc = private_key
        .to_public_key()
        .to_public_key_der()
        .map_err(|_| SamlError::document("failed to encode RSA public key"))?;
    let sig_alg = der_alg_id(OID_SHA256_WITH_RSA, true);
    let tbs = build_tbs_cert(
        &sig_alg,
        common_name,
        not_before,
        not_after,
        spki_doc.as_bytes(),
    );
    let signature = private_key
        .pkcs1v15_sign::<Sha256>(&tbs)
        .map_err(|_| SamlError::document("failed to sign SP certificate"))?;
    Ok(wrap_signed_cert(&tbs, &sig_alg, &signature))
}

pub fn build_self_signed_p256_cert(
    signing_key: &P256SigningKey,
    common_name: &str,
    not_before: DateTime<Utc>,
    not_after: DateTime<Utc>,
) -> Result<Vec<u8>, SamlError> {
    let spki_doc = signing_key
        .verifying_key()
        .to_public_key_der()
        .map_err(|_| SamlError::document("failed to encode P-256 public key"))?;
    let sig_alg = der_alg_id(OID_ECDSA_WITH_SHA256, false);
    let tbs = build_tbs_cert(
        &sig_alg,
        common_name,
        not_before,
        not_after,
        spki_doc.as_bytes(),
    );
    let sig: P256DerSignature = signing_key.sign(&tbs);
    Ok(wrap_signed_cert(&tbs, &sig_alg, sig.as_bytes()))
}

fn build_tbs_cert(
    sig_alg: &[u8],
    common_name: &str,
    not_before: DateTime<Utc>,
    not_after: DateTime<Utc>,
    spki_der: &[u8],
) -> Vec<u8> {
    let mut serial = [0_u8; 16];
    rand::rng().fill_bytes(&mut serial);
    serial[0] &= 0x7f;
    if serial.iter().all(|&b| b == 0) {
        serial[15] = 1;
    }
    let version = der_tlv(0xa0, &der_integer(&[2]));
    let serial_tlv = der_integer(&serial);
    let name = der_cn_name(common_name);
    let mut validity_inner = der_time(not_before);
    validity_inner.extend_from_slice(&der_time(not_after));
    let validity = der_tlv(0x30, &validity_inner);
    let extensions = der_sp_extensions();

    let mut body = Vec::new();
    body.extend_from_slice(&version);
    body.extend_from_slice(&serial_tlv);
    body.extend_from_slice(sig_alg);
    body.extend_from_slice(&name);
    body.extend_from_slice(&validity);
    body.extend_from_slice(&name);
    body.extend_from_slice(spki_der);
    body.extend_from_slice(&extensions);
    der_tlv(0x30, &body)
}

fn wrap_signed_cert(tbs: &[u8], sig_alg: &[u8], signature: &[u8]) -> Vec<u8> {
    let mut bit_string_body = Vec::with_capacity(signature.len() + 1);
    bit_string_body.push(0);
    bit_string_body.extend_from_slice(signature);
    let mut cert_body = Vec::with_capacity(tbs.len() + sig_alg.len() + bit_string_body.len() + 8);
    cert_body.extend_from_slice(tbs);
    cert_body.extend_from_slice(sig_alg);
    cert_body.extend_from_slice(&der_tlv(0x03, &bit_string_body));
    der_tlv(0x30, &cert_body)
}

fn parse_spki(spki_der: &[u8]) -> Result<SigningPublicKey, SamlError> {
    let mut outer = DerReader::new(spki_der);
    let spki_body = outer.read_tlv(0x30)?;
    outer.ensure_empty()?;

    let mut spki = DerReader::new(spki_body);
    let alg_body = spki.read_tlv(0x30)?;
    let _bit_string = spki.read_tlv(0x03)?;
    spki.ensure_empty()?;

    let mut alg = DerReader::new(alg_body);
    let oid = alg.read_tlv(0x06)?;
    if oid == OID_RSA_ENCRYPTION {
        let key = rsa::PublicKey::from_public_key_der(spki_der)
            .map_err(|_| SamlError::document("invalid RSA signing key"))?;
        let bits = key.n().bit_width_vartime();
        if !(2048..=8192).contains(&bits) {
            return Err(SamlError::document("RSA signing key size out of range"));
        }
        return Ok(SigningPublicKey::Rsa(key));
    }
    if oid == OID_EC_PUBLIC_KEY {
        let curve_oid = alg.read_tlv(0x06)?;
        alg.ensure_empty()?;
        if curve_oid != OID_PRIME256V1 {
            return Err(SamlError::document("unsupported ECDSA curve"));
        }
        let key = VerifyingKey::from_public_key_der(spki_der)
            .map_err(|_| SamlError::document("invalid P-256 signing key"))?;
        return Ok(SigningPublicKey::P256(key));
    }
    Err(SamlError::document("unsupported certificate public key"))
}

fn parse_validity(body: &[u8]) -> Result<(DateTime<Utc>, DateTime<Utc>), SamlError> {
    let mut reader = DerReader::new(body);
    let not_before = parse_der_time(&mut reader)?;
    let not_after = parse_der_time(&mut reader)?;
    reader.ensure_empty()?;
    Ok((not_before, not_after))
}

fn parse_der_time(reader: &mut DerReader<'_>) -> Result<DateTime<Utc>, SamlError> {
    match reader.peek_tag() {
        Some(0x17) => {
            let raw = reader.read_tlv(0x17)?;
            parse_utc_time(raw)
        }
        Some(0x18) => {
            let raw = reader.read_tlv(0x18)?;
            parse_generalized_time(raw)
        }
        _ => Err(SamlError::document("invalid X.509 validity timestamp")),
    }
}

fn parse_utc_time(raw: &[u8]) -> Result<DateTime<Utc>, SamlError> {
    let s = std::str::from_utf8(raw).map_err(|_| SamlError::document("invalid UTCTime"))?;
    if s.len() != 13 || !s.ends_with('Z') {
        return Err(SamlError::document("invalid UTCTime format"));
    }
    let yy: i32 = parse_digits(&s[0..2])?;
    let year = if yy >= 50 { 1900 + yy } else { 2000 + yy };
    parse_time_tail(year, &s[2..12])
}

fn parse_generalized_time(raw: &[u8]) -> Result<DateTime<Utc>, SamlError> {
    let s = std::str::from_utf8(raw).map_err(|_| SamlError::document("invalid GeneralizedTime"))?;
    if s.len() != 15 || !s.ends_with('Z') {
        return Err(SamlError::document("invalid GeneralizedTime format"));
    }
    parse_time_tail(parse_digits(&s[0..4])?, &s[4..14])
}

fn parse_time_tail(year: i32, tail: &str) -> Result<DateTime<Utc>, SamlError> {
    let date =
        NaiveDate::from_ymd_opt(year, parse_digits(&tail[0..2])?, parse_digits(&tail[2..4])?)
            .ok_or_else(|| SamlError::document("invalid X.509 calendar date"))?;
    let dt = date
        .and_hms_opt(
            parse_digits(&tail[4..6])?,
            parse_digits(&tail[6..8])?,
            parse_digits(&tail[8..10])?,
        )
        .ok_or_else(|| SamlError::document("invalid X.509 time of day"))?;
    Ok(dt.and_utc())
}

fn parse_digits<T: std::str::FromStr>(slice: &str) -> Result<T, SamlError> {
    if !slice.bytes().all(|b| b.is_ascii_digit()) {
        return Err(SamlError::document("non-digit in X.509 timestamp"));
    }
    slice
        .parse()
        .map_err(|_| SamlError::document("invalid number in X.509 timestamp"))
}

fn der_alg_id(oid: &[u8], with_null: bool) -> Vec<u8> {
    let mut inner = der_tlv(0x06, oid);
    if with_null {
        inner.extend_from_slice(&[0x05, 0x00]);
    }
    der_tlv(0x30, &inner)
}

fn der_cn_name(common_name: &str) -> Vec<u8> {
    let mut atv = der_tlv(0x06, OID_COMMON_NAME);
    atv.extend_from_slice(&der_tlv(0x0c, common_name.as_bytes()));
    let rdn = der_tlv(0x31, &der_tlv(0x30, &atv));
    der_tlv(0x30, &rdn)
}

fn der_time(dt: DateTime<Utc>) -> Vec<u8> {
    let year = dt.year();
    if (1950..=2049).contains(&year) {
        let formatted = format!(
            "{:02}{:02}{:02}{:02}{:02}{:02}Z",
            year % 100,
            dt.month(),
            dt.day(),
            dt.hour(),
            dt.minute(),
            dt.second()
        );
        der_tlv(0x17, formatted.as_bytes())
    } else {
        let formatted = format!(
            "{:04}{:02}{:02}{:02}{:02}{:02}Z",
            year,
            dt.month(),
            dt.day(),
            dt.hour(),
            dt.minute(),
            dt.second()
        );
        der_tlv(0x18, formatted.as_bytes())
    }
}

fn der_sp_extensions() -> Vec<u8> {
    let ku_val = der_tlv(0x03, &[0x07, 0x80]);
    let mut ku_ext = der_tlv(0x06, OID_KEY_USAGE);
    ku_ext.extend_from_slice(&[0x01, 0x01, 0xff]);
    ku_ext.extend_from_slice(&der_tlv(0x04, &ku_val));
    let ku_seq = der_tlv(0x30, &ku_ext);

    let bc_val = der_tlv(0x30, &[]);
    let mut bc_ext = der_tlv(0x06, OID_BASIC_CONSTRAINTS);
    bc_ext.extend_from_slice(&[0x01, 0x01, 0xff]);
    bc_ext.extend_from_slice(&der_tlv(0x04, &bc_val));
    let bc_seq = der_tlv(0x30, &bc_ext);

    let mut exts = Vec::with_capacity(ku_seq.len() + bc_seq.len());
    exts.extend_from_slice(&ku_seq);
    exts.extend_from_slice(&bc_seq);
    der_tlv(0xa3, &der_tlv(0x30, &exts))
}

fn der_integer(unsigned_be: &[u8]) -> Vec<u8> {
    let trimmed = unsigned_be
        .iter()
        .position(|&b| b != 0)
        .map_or(&[0_u8][..], |idx| &unsigned_be[idx..]);
    if trimmed[0] & 0x80 != 0 {
        let mut padded = Vec::with_capacity(trimmed.len() + 1);
        padded.push(0);
        padded.extend_from_slice(trimmed);
        der_tlv(0x02, &padded)
    } else {
        der_tlv(0x02, trimmed)
    }
}

fn der_tlv(tag: u8, value: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(value.len() + 6);
    out.push(tag);
    let len = value.len();
    if len < 0x80 {
        out.push(u8::try_from(len).unwrap_or(0));
    } else {
        let len_bytes = len.to_be_bytes();
        let start = len_bytes
            .iter()
            .position(|&b| b != 0)
            .unwrap_or(len_bytes.len() - 1);
        let octets = &len_bytes[start..];
        out.push(0x80 | u8::try_from(octets.len()).unwrap_or(0));
        out.extend_from_slice(octets);
    }
    out.extend_from_slice(value);
    out
}

struct DerReader<'a> {
    input: &'a [u8],
    pos: usize,
}

impl<'a> DerReader<'a> {
    const fn new(input: &'a [u8]) -> Self {
        Self { input, pos: 0 }
    }

    fn peek_tag(&self) -> Option<u8> {
        self.input.get(self.pos).copied()
    }

    fn ensure_empty(&self) -> Result<(), SamlError> {
        if self.pos != self.input.len() {
            return Err(SamlError::document("trailing bytes in DER structure"));
        }
        Ok(())
    }

    fn read_tlv(&mut self, expected_tag: u8) -> Result<&'a [u8], SamlError> {
        let (_, value) = self.read_tlv_slices(expected_tag)?;
        Ok(value)
    }

    fn read_full_tlv(&mut self, expected_tag: u8) -> Result<&'a [u8], SamlError> {
        let (full, _) = self.read_tlv_slices(expected_tag)?;
        Ok(full)
    }

    fn read_tlv_slices(&mut self, expected_tag: u8) -> Result<(&'a [u8], &'a [u8]), SamlError> {
        let start = self.pos;
        let tag = *self
            .input
            .get(self.pos)
            .ok_or_else(|| SamlError::document("truncated DER tag"))?;
        if tag != expected_tag {
            return Err(SamlError::document("unexpected DER tag"));
        }
        self.pos += 1;
        let len = self.read_length()?;
        let end = self
            .pos
            .checked_add(len)
            .ok_or_else(|| SamlError::document("DER length overflow"))?;
        if end > self.input.len() {
            return Err(SamlError::document("truncated DER value"));
        }
        let value = &self.input[self.pos..end];
        self.pos = end;
        Ok((&self.input[start..end], value))
    }

    fn read_length(&mut self) -> Result<usize, SamlError> {
        let first = *self
            .input
            .get(self.pos)
            .ok_or_else(|| SamlError::document("truncated DER length"))?;
        self.pos += 1;
        if first < 0x80 {
            return Ok(usize::from(first));
        }
        let num_bytes = usize::from(first & 0x7f);
        if num_bytes == 0 || num_bytes > 4 {
            return Err(SamlError::document("invalid DER length encoding"));
        }
        let end = self
            .pos
            .checked_add(num_bytes)
            .ok_or_else(|| SamlError::document("DER length overflow"))?;
        if end > self.input.len() {
            return Err(SamlError::document("truncated DER long length"));
        }
        let slice = &self.input[self.pos..end];
        if slice[0] == 0 {
            return Err(SamlError::document("non-canonical DER length"));
        }
        self.pos = end;
        let mut len: usize = 0;
        for &byte in slice {
            len = (len << 8) | usize::from(byte);
        }
        if len < 0x80 {
            return Err(SamlError::document("non-canonical DER short length"));
        }
        Ok(len)
    }
}
