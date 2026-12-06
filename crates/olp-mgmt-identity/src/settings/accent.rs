use olp_domain::problem::Problem;
use serde::{Deserialize, Serialize};

type Rgb = [u8; 3];

const WHITE: Rgb = [0xff, 0xff, 0xff];
const BLACK: Rgb = [0x00, 0x00, 0x00];
const CONSOLE_DARK: Rgb = [0x10, 0x10, 0x10];
const CONSOLE_DARK_HOVER: Rgb = [0x24, 0x24, 0x24];
const CONSOLE_LIGHT_HOVER: Rgb = [0xed, 0xed, 0xed];

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct AccentScale {
    #[serde(rename = "300")]
    pub s300: String,
    #[serde(rename = "400")]
    pub s400: String,
    #[serde(rename = "500")]
    pub s500: String,
    #[serde(rename = "600")]
    pub s600: String,
    #[serde(rename = "700")]
    pub s700: String,
}

pub fn validate_accent(raw: &str) -> Result<String, Problem> {
    normalize_accent(raw)
}

pub fn normalize_accent(raw: &str) -> Result<String, Problem> {
    let accent = raw.trim().to_ascii_lowercase();
    if accent.is_empty() {
        return Ok(String::new());
    }
    let _ = derive_accent(&accent)?;
    Ok(accent)
}

pub fn accent_scale_of(accent: &str) -> Option<AccentScale> {
    derive_accent(accent).ok()
}

pub fn derive_accent(accent: &str) -> Result<AccentScale, Problem> {
    let Some(base) = parse_rgb(accent) else {
        return Err(Problem::invalid(
            "accent",
            "Use a brand color in #rrggbb form.",
        ));
    };
    if contrast(WHITE, base) < 4.5 {
        return Err(Problem::invalid(
            "accent",
            "Choose a darker brand color. White button text needs 4.5:1 contrast.",
        ));
    }
    Ok(AccentScale {
        s300: format_rgb(first_passing(base, WHITE, 0, CONSOLE_DARK, 7.0)),
        s400: format_rgb(first_passing(base, WHITE, 0, CONSOLE_DARK_HOVER, 4.5)),
        s500: format_rgb(base),
        s600: format_rgb(mix(base, BLACK, 15)),
        s700: format_rgb(first_passing(base, BLACK, 30, CONSOLE_LIGHT_HOVER, 4.5)),
    })
}

fn parse_rgb(value: &str) -> Option<Rgb> {
    let hex_part = value.strip_prefix('#')?;
    if hex_part.len() != 6 {
        return None;
    }
    let decoded = hex::decode(hex_part).ok()?;
    let bytes: [u8; 3] = decoded.try_into().ok()?;
    Some(bytes)
}

fn format_rgb(color: Rgb) -> String {
    format!("#{:02x}{:02x}{:02x}", color[0], color[1], color[2])
}

fn first_passing(base: Rgb, toward: Rgb, from_percent: u8, surface: Rgb, minimum: f64) -> Rgb {
    for percent in from_percent..100 {
        let candidate = mix(base, toward, percent);
        if contrast(candidate, surface) >= minimum {
            return candidate;
        }
    }
    toward
}

fn mix(base: Rgb, toward: Rgb, percent: u8) -> Rgb {
    let mix_channel = |a: u8, b: u8| -> u8 {
        let blended =
            (f64::from(a) * f64::from(100 - percent) + f64::from(b) * f64::from(percent)) / 100.0;
        let rounded = blended.round().clamp(0.0, 255.0);
        #[allow(clippy::cast_possible_truncation, clippy::cast_sign_loss)]
        // Rounded value is clamped to 0.0..=255.0 before narrowing to u8.
        let byte = rounded as u8;
        byte
    };
    [
        mix_channel(base[0], toward[0]),
        mix_channel(base[1], toward[1]),
        mix_channel(base[2], toward[2]),
    ]
}

fn luminance(color: Rgb) -> f64 {
    let linear = |v: u8| -> f64 {
        let s = f64::from(v) / 255.0;
        if s <= 0.04045 {
            s / 12.92
        } else {
            ((s + 0.055) / 1.055).powf(2.4)
        }
    };
    0.2126 * linear(color[0]) + 0.7152 * linear(color[1]) + 0.0722 * linear(color[2])
}

fn contrast(a: Rgb, b: Rgb) -> f64 {
    let la = luminance(a);
    let lb = luminance(b);
    (la.max(lb) + 0.05) / (la.min(lb) + 0.05)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn contrast_matches_wcag_reference_values() {
        let cases = [
            (WHITE, BLACK, 21.0),
            ([0x77, 0x77, 0x77], WHITE, 4.48),
            (WHITE, WHITE, 1.0),
        ];
        for (a, b, want) in cases {
            let got = contrast(a, b);
            assert!(
                (got - want).abs() <= 0.01,
                "contrast({}, {}) = {got:.3}, want {want:.2}",
                format_rgb(a),
                format_rgb(b)
            );
        }
    }

    #[test]
    fn derived_accent_shades_stay_readable_on_console_surfaces() {
        let digits = b"0123456789abcdef";
        let mut accepted = 0_usize;
        for &r in digits {
            for &g in digits {
                for &b in digits {
                    let input = format!(
                        "#{}{}{}{}{}{}",
                        r as char, r as char, g as char, g as char, b as char, b as char
                    );
                    let base = parse_rgb(&input).expect("valid rgb");
                    let derived = derive_accent(&input);
                    if contrast(WHITE, base) < 4.5 {
                        assert!(derived.is_err(), "{input} should be rejected");
                        continue;
                    }
                    let scale = derived.expect("accessible accent");
                    accepted += 1;
                    let s300 = parse_rgb(&scale.s300).expect("s300");
                    let s400 = parse_rgb(&scale.s400).expect("s400");
                    let s500 = parse_rgb(&scale.s500).expect("s500");
                    let s600 = parse_rgb(&scale.s600).expect("s600");
                    let s700 = parse_rgb(&scale.s700).expect("s700");
                    assert!(contrast(s300, CONSOLE_DARK) >= 7.0);
                    assert!(contrast(s400, CONSOLE_DARK_HOVER) >= 4.5);
                    assert!(contrast(WHITE, s500) >= 4.5);
                    assert!(contrast(WHITE, s600) >= 4.5);
                    assert!(contrast(s500, CONSOLE_LIGHT_HOVER) >= 3.0);
                    assert!(contrast(s700, CONSOLE_LIGHT_HOVER) >= 4.5);
                    assert_eq!(scale.s500, input);
                    if base != BLACK {
                        assert!(luminance(s600) < luminance(base));
                        assert!(luminance(s700) < luminance(s600));
                    }
                }
            }
        }
        assert!(accepted > 0);
    }

    #[test]
    fn normalize_accent_validates_format_and_contrast() {
        assert_eq!(normalize_accent("").expect("empty"), "");
        assert_eq!(normalize_accent(" #2F64EE ").expect("valid"), "#2f64ee");
        assert!(normalize_accent("#ffff00").is_err());
        assert!(normalize_accent("#fff").is_err());
        assert!(normalize_accent("2f64ee").is_err());
        assert!(normalize_accent("#2f64eg").is_err());
    }
}
