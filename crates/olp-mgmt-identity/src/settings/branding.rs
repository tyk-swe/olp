use std::io::Read as _;
use std::sync::Arc;

use base64::Engine as _;
use base64::alphabet::STANDARD;
use base64::engine::{DecodePaddingMode, GeneralPurpose, GeneralPurposeConfig};
use flate2::Crc;
use flate2::read::ZlibDecoder;
use olp_access::{AccessError, AuditEvent, RawReply, Reply, RequestMeta, check_if_match};
use olp_domain::ids::new_uuid_v7;
use olp_domain::problem::Problem;
use olp_platform::database::set_installation_branding;
use serde::{Deserialize, Serialize};

use crate::settings::accent::{AccentScale, accent_scale_of, normalize_accent};
use crate::state::IdentityState;

pub const MAX_BRANDING_BODY_BYTES: usize = 100 << 10;
const MAX_LOGO_BYTES: usize = 64 << 10;
const MAX_LOGO_DIMENSION: u32 = 512;
const PNG_SIGNATURE: [u8; 8] = [0x89, b'P', b'N', b'G', 0x0d, 0x0a, 0x1a, 0x0a];

const STRICT_BASE64: GeneralPurpose = GeneralPurpose::new(
    &STANDARD,
    GeneralPurposeConfig::new()
        .with_decode_padding_mode(DecodePaddingMode::RequireCanonical)
        .with_decode_allow_trailing_bits(false),
);

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct BrandingIdentity {
    pub name: String,
    pub logo: String,
    pub accent: String,
    pub accent_scale: Option<AccentScale>,
    pub etag: String,
}

#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct UpdateBrandingInput {
    #[serde(default)]
    pub name: String,
    pub logo: Option<String>,
    pub accent: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ValidatedBranding {
    pub name: String,
    pub logo: String,
    pub accent: String,
}

pub fn new_branding_identity(
    name: String,
    logo: String,
    accent: String,
    etag: String,
) -> BrandingIdentity {
    let accent_scale = accent_scale_of(&accent);
    BrandingIdentity {
        name,
        logo,
        accent,
        accent_scale,
        etag,
    }
}

pub fn validate_branding(
    name: &str,
    logo: Option<&str>,
    accent: Option<&str>,
) -> Result<ValidatedBranding, Problem> {
    let trimmed = name.trim();
    let count = trimmed.chars().count();
    if !(1..=100).contains(&count) || trimmed.chars().any(char::is_control) {
        return Err(Problem::invalid(
            "name",
            "Use an installation name of 1\u{2013}100 characters without control characters.",
        ));
    }
    let Some(raw_logo) = logo else {
        return Err(Problem::invalid(
            "logo",
            "Include a logo, or an empty string to use the default brand mark.",
        ));
    };
    let normalized_logo = validate_logo(raw_logo)?;
    let Some(raw_accent) = accent else {
        return Err(Problem::invalid(
            "accent",
            "Include a brand color, or an empty string to use the default accent.",
        ));
    };
    let normalized_accent = normalize_accent(raw_accent)?;
    Ok(ValidatedBranding {
        name: trimmed.to_owned(),
        logo: normalized_logo,
        accent: normalized_accent,
    })
}

pub fn validate_logo(raw: &str) -> Result<String, Problem> {
    if raw.is_empty() {
        return Ok(String::new());
    }
    let max_encoded_len = MAX_LOGO_BYTES.div_ceil(3) * 4;
    let Some((mime, encoded)) = raw.split_once(";base64,") else {
        return Err(Problem::invalid(
            "logo",
            "Use a PNG or JPEG logo of at most 64 KiB.",
        ));
    };
    if !matches!(mime, "data:image/png" | "data:image/jpeg") || encoded.len() > max_encoded_len {
        return Err(Problem::invalid(
            "logo",
            "Use a PNG or JPEG logo of at most 64 KiB.",
        ));
    }
    let data = STRICT_BASE64
        .decode(encoded)
        .map_err(|_| Problem::invalid("logo", "Use a valid base64-encoded PNG or JPEG logo."))?;
    if data.len() > MAX_LOGO_BYTES {
        return Err(Problem::invalid(
            "logo",
            "Use a valid base64-encoded PNG or JPEG logo.",
        ));
    }
    match mime {
        "data:image/png" => verify_png(&data)?,
        "data:image/jpeg" => verify_jpeg(&data)?,
        _ => unreachable!(),
    }
    Ok(format!("{mime};base64,{}", STRICT_BASE64.encode(&data)))
}

fn invalid_logo_header() -> Problem {
    Problem::invalid(
        "logo",
        "Use a valid PNG or JPEG logo up to 512 \u{00d7} 512 pixels.",
    )
}

fn incomplete_logo() -> Problem {
    Problem::invalid("logo", "Use a complete PNG or JPEG image.")
}

struct PngHeader {
    width: u32,
    height: u32,
    bit_depth: u8,
    color_type: u8,
    interlace: u8,
}

fn parse_png_header(chunk: &[u8]) -> Result<PngHeader, Problem> {
    if chunk.len() != 13 {
        return Err(invalid_logo_header());
    }
    let width = u32::from_be_bytes([chunk[0], chunk[1], chunk[2], chunk[3]]);
    let height = u32::from_be_bytes([chunk[4], chunk[5], chunk[6], chunk[7]]);
    let bit_depth = chunk[8];
    let color_type = chunk[9];
    let compression = chunk[10];
    let filter = chunk[11];
    let interlace = chunk[12];
    if width < 1
        || height < 1
        || width > MAX_LOGO_DIMENSION
        || height > MAX_LOGO_DIMENSION
        || compression != 0
        || filter != 0
        || interlace > 1
        || png_channels(color_type, bit_depth).is_none()
    {
        return Err(invalid_logo_header());
    }
    Ok(PngHeader {
        width,
        height,
        bit_depth,
        color_type,
        interlace,
    })
}

const fn png_channels(color_type: u8, bit_depth: u8) -> Option<u32> {
    match (color_type, bit_depth) {
        (0, 1 | 2 | 4 | 8 | 16) | (3, 1 | 2 | 4 | 8) => Some(1),
        (2, 8 | 16) => Some(3),
        (4, 8 | 16) => Some(2),
        (6, 8 | 16) => Some(4),
        _ => None,
    }
}

fn expected_png_bytes(header: &PngHeader) -> Option<usize> {
    let channels = png_channels(header.color_type, header.bit_depth)?;
    let bpp = channels.checked_mul(u32::from(header.bit_depth))?;
    if header.interlace == 0 {
        let row = header.width.checked_mul(bpp)?.div_ceil(8).checked_add(1)?;
        return usize::try_from(header.height.checked_mul(row)?).ok();
    }
    let passes = [
        (0_u32, 8_u32, 0_u32, 8_u32),
        (4, 8, 0, 8),
        (0, 4, 4, 8),
        (2, 4, 0, 4),
        (0, 2, 2, 4),
        (1, 2, 0, 2),
        (0, 1, 1, 2),
    ];
    let mut total = 0_u64;
    for (xs, xstep, ys, ystep) in passes {
        if header.width <= xs || header.height <= ys {
            continue;
        }
        let pw = (header.width - xs).div_ceil(xstep);
        let ph = (header.height - ys).div_ceil(ystep);
        let row = u64::from(pw.checked_mul(bpp)?.div_ceil(8).checked_add(1)?);
        total = total.checked_add(u64::from(ph).checked_mul(row)?)?;
    }
    usize::try_from(total).ok()
}

fn verify_png(data: &[u8]) -> Result<(), Problem> {
    if data.len() < PNG_SIGNATURE.len() + 25 || !data.starts_with(&PNG_SIGNATURE) {
        return Err(invalid_logo_header());
    }
    let mut pos = PNG_SIGNATURE.len();
    let mut header: Option<PngHeader> = None;
    let mut saw_plte = false;
    let mut saw_iend = false;
    let mut idat = Vec::new();
    while pos < data.len() {
        if data.len() - pos < 12 {
            return Err(incomplete_logo());
        }
        let len =
            u32::from_be_bytes([data[pos], data[pos + 1], data[pos + 2], data[pos + 3]]) as usize;
        let kind = &data[pos + 4..pos + 8];
        let payload_start = pos + 8;
        let Some(payload_end) = payload_start.checked_add(len) else {
            return Err(incomplete_logo());
        };
        let Some(crc_end) = payload_end.checked_add(4) else {
            return Err(incomplete_logo());
        };
        if crc_end > data.len() {
            return Err(incomplete_logo());
        }
        let expected_crc = u32::from_be_bytes([
            data[payload_end],
            data[payload_end + 1],
            data[payload_end + 2],
            data[payload_end + 3],
        ]);
        let mut crc = Crc::new();
        crc.update(&data[pos + 4..payload_end]);
        if crc.sum() != expected_crc {
            return Err(if header.is_none() {
                invalid_logo_header()
            } else {
                incomplete_logo()
            });
        }
        let payload = &data[payload_start..payload_end];
        if header.is_none() {
            if kind != b"IHDR" {
                return Err(invalid_logo_header());
            }
            header = Some(parse_png_header(payload)?);
        } else if kind == b"PLTE" {
            if payload.is_empty() || !payload.len().is_multiple_of(3) || payload.len() > 768 {
                return Err(incomplete_logo());
            }
            saw_plte = true;
        } else if kind == b"IDAT" {
            idat.extend_from_slice(payload);
        } else if kind == b"IEND" {
            if len != 0 {
                return Err(incomplete_logo());
            }
            saw_iend = true;
            break;
        }
        pos = crc_end;
    }
    let header = header.ok_or_else(invalid_logo_header)?;
    if !saw_iend || idat.is_empty() || (header.color_type == 3 && !saw_plte) {
        return Err(incomplete_logo());
    }
    verify_png_idat(&header, &idat)
}

fn verify_png_idat(header: &PngHeader, idat: &[u8]) -> Result<(), Problem> {
    let expected = expected_png_bytes(header).ok_or_else(incomplete_logo)?;
    let mut decoder = ZlibDecoder::new(idat).take((expected + 1) as u64);
    let mut raw = Vec::with_capacity(expected.min(65_536));
    decoder
        .read_to_end(&mut raw)
        .map_err(|_| incomplete_logo())?;
    if raw.len() != expected {
        return Err(incomplete_logo());
    }
    Ok(())
}

fn verify_jpeg(data: &[u8]) -> Result<(), Problem> {
    if data.len() < 4 || data[0] != 0xff || data[1] != 0xd8 {
        return Err(invalid_logo_header());
    }
    let mut pos = 2_usize;
    let mut saw_frame = false;
    let mut saw_scan = false;
    while pos < data.len() {
        while pos < data.len() && data[pos] == 0xff {
            pos += 1;
        }
        if pos >= data.len() {
            return Err(incomplete_logo());
        }
        let marker = data[pos];
        pos += 1;
        if marker == 0xd9 {
            return if saw_frame && saw_scan {
                Ok(())
            } else {
                Err(if saw_frame {
                    incomplete_logo()
                } else {
                    invalid_logo_header()
                })
            };
        }
        if marker == 0x01 || (0xd0..=0xd7).contains(&marker) {
            continue;
        }
        if data.len() - pos < 2 {
            return Err(incomplete_logo());
        }
        let seg_len = usize::from(u16::from_be_bytes([data[pos], data[pos + 1]]));
        if seg_len < 2 || pos + seg_len > data.len() {
            return Err(incomplete_logo());
        }
        let seg = &data[pos + 2..pos + seg_len];
        pos += seg_len;
        if matches!(marker, 0xc0..=0xc2) {
            validate_jpeg_sof(seg)?;
            saw_frame = true;
        } else if marker == 0xda {
            if !saw_frame {
                return Err(invalid_logo_header());
            }
            saw_scan = true;
            pos = scan_jpeg_entropy(data, pos)?;
        }
    }
    Err(if saw_frame {
        incomplete_logo()
    } else {
        invalid_logo_header()
    })
}

fn validate_jpeg_sof(seg: &[u8]) -> Result<(), Problem> {
    if seg.len() < 6 {
        return Err(invalid_logo_header());
    }
    let precision = seg[0];
    let height = u32::from(u16::from_be_bytes([seg[1], seg[2]]));
    let width = u32::from(u16::from_be_bytes([seg[3], seg[4]]));
    let components = seg[5];
    if precision != 8
        || !(1..=MAX_LOGO_DIMENSION).contains(&width)
        || !(1..=MAX_LOGO_DIMENSION).contains(&height)
        || !matches!(components, 1 | 3 | 4)
        || seg.len() != 6 + usize::from(components) * 3
    {
        return Err(invalid_logo_header());
    }
    Ok(())
}

fn scan_jpeg_entropy(data: &[u8], start: usize) -> Result<usize, Problem> {
    let mut pos = start;
    while pos < data.len() {
        if data[pos] != 0xff {
            pos += 1;
            continue;
        }
        let mut next = pos + 1;
        while next < data.len() && data[next] == 0xff {
            next += 1;
        }
        if next >= data.len() {
            return Err(incomplete_logo());
        }
        let code = data[next];
        if code == 0x00 || (0xd0..=0xd7).contains(&code) {
            pos = next + 1;
            continue;
        }
        return Ok(pos);
    }
    Err(incomplete_logo())
}

pub async fn get_branding(
    state: Arc<IdentityState>,
) -> Result<Reply<BrandingIdentity>, AccessError> {
    let (name, logo, accent, etag): (String, String, String, String) = sqlx::query_as(
        "SELECT name, logo, accent, branding_etag::text FROM olp.installation WHERE singleton",
    )
    .fetch_one(state.access().pool())
    .await?;
    let identity = new_branding_identity(name, logo, accent, etag.clone());
    Ok(Reply::detail(identity, etag))
}

pub async fn update_branding(
    state: Arc<IdentityState>,
    meta: RequestMeta,
    input: UpdateBrandingInput,
) -> Result<RawReply, AccessError> {
    let validated = validate_branding(&input.name, input.logo.as_deref(), input.accent.as_deref())?;
    let meta_clone = meta.clone();
    let installation = state.access().installation().to_owned();
    state
        .access()
        .transact(
            &meta,
            move |tx, _principal| {
                Box::pin(async move {
                    let current: String = sqlx::query_scalar(
                        "SELECT branding_etag::text FROM olp.installation WHERE singleton FOR UPDATE",
                    )
                    .fetch_one(&mut **tx)
                    .await?;
                    check_if_match(&meta_clone.headers, &current)?;
                    Ok(())
                })
            },
            move |tx, _principal, ()| {
                Box::pin(async move {
                    let etag = new_uuid_v7();
                    set_installation_branding(
                        tx,
                        &validated.name,
                        &validated.logo,
                        &validated.accent,
                        &etag,
                    )
                    .await?;
                    let identity = new_branding_identity(
                        validated.name,
                        validated.logo,
                        validated.accent,
                        etag.clone(),
                    );
                    Ok((
                        Reply::detail(identity, etag),
                        AuditEvent::success("branding.update", "installation", installation),
                    ))
                })
            },
        )
        .await
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::Compression;
    use flate2::write::ZlibEncoder;
    use std::io::Write as _;

    fn build_png(width: u32, height: u32) -> Vec<u8> {
        let mut out = PNG_SIGNATURE.to_vec();
        let mut ihdr = Vec::with_capacity(13);
        ihdr.extend_from_slice(&width.to_be_bytes());
        ihdr.extend_from_slice(&height.to_be_bytes());
        ihdr.extend_from_slice(&[8, 6, 0, 0, 0]);
        push_chunk(&mut out, *b"IHDR", &ihdr);

        let raw_len = (height as usize) * (1 + (width as usize) * 4);
        let mut encoder = ZlibEncoder::new(Vec::new(), Compression::fast());
        encoder.write_all(&vec![0_u8; raw_len]).expect("write idat");
        let compressed = encoder.finish().expect("finish zlib");
        push_chunk(&mut out, *b"IDAT", &compressed);
        push_chunk(&mut out, *b"IEND", &[]);
        out
    }

    fn push_chunk(out: &mut Vec<u8>, kind: [u8; 4], payload: &[u8]) {
        let len = u32::try_from(payload.len()).expect("chunk len");
        out.extend_from_slice(&len.to_be_bytes());
        out.extend_from_slice(&kind);
        out.extend_from_slice(payload);
        let mut crc = Crc::new();
        crc.update(&kind);
        crc.update(payload);
        out.extend_from_slice(&crc.sum().to_be_bytes());
    }

    fn build_minimal_jpeg(width: u16, height: u16) -> Vec<u8> {
        let mut out = vec![0xff, 0xd8];
        // SOF0: len=11 (2 + 6 + 3*1), precision=8, height, width, 1 component
        out.extend_from_slice(&[0xff, 0xc0, 0x00, 0x0b, 0x08]);
        out.extend_from_slice(&height.to_be_bytes());
        out.extend_from_slice(&width.to_be_bytes());
        out.extend_from_slice(&[0x01, 0x01, 0x11, 0x00]);
        // SOS: len=8
        out.extend_from_slice(&[0xff, 0xda, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3f, 0x00]);
        out.extend_from_slice(&[0x00, 0x01, 0xff, 0xd9]);
        out
    }

    #[test]
    fn validates_png_and_jpeg_logos() {
        assert_eq!(validate_logo("").expect("empty"), "");

        let png = build_png(16, 16);
        let png_url = format!("data:image/png;base64,{}", STRICT_BASE64.encode(&png));
        assert_eq!(validate_logo(&png_url).expect("valid png"), png_url);

        let jpeg = build_minimal_jpeg(32, 32);
        let jpeg_url = format!("data:image/jpeg;base64,{}", STRICT_BASE64.encode(&jpeg));
        assert_eq!(validate_logo(&jpeg_url).expect("valid jpeg"), jpeg_url);

        let wrong_mime = format!("data:image/jpeg;base64,{}", STRICT_BASE64.encode(&png));
        assert!(validate_logo(&wrong_mime).is_err());

        let too_wide = build_png(513, 10);
        let too_wide_url = format!("data:image/png;base64,{}", STRICT_BASE64.encode(&too_wide));
        assert!(validate_logo(&too_wide_url).is_err());

        let truncated = &png[..png.len() - 6];
        let trunc_url = format!("data:image/png;base64,{}", STRICT_BASE64.encode(truncated));
        assert!(validate_logo(&trunc_url).is_err());
    }

    #[test]
    fn validates_branding_fields() {
        let valid = validate_branding("  Acme Proxy  ", Some(""), Some(" #2F64EE "))
            .expect("valid branding");
        assert_eq!(valid.name, "Acme Proxy");
        assert_eq!(valid.logo, "");
        assert_eq!(valid.accent, "#2f64ee");

        assert!(validate_branding("   ", Some(""), Some("")).is_err());
        assert!(validate_branding("bad\nname", Some(""), Some("")).is_err());
        assert!(validate_branding("ok", None, Some("")).is_err());
        assert!(validate_branding("ok", Some(""), None).is_err());
    }
}
