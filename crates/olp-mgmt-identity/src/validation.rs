use olp_domain::ids;
use olp_domain::problem::Problem;
use url::Url;

pub fn normalize_email(value: &str) -> Result<String, Problem> {
    let normalized = value.trim().to_ascii_lowercase();
    if !is_valid_addr_spec(&normalized) {
        return Err(Problem::invalid("email", "Enter a valid email address."));
    }
    Ok(normalized)
}

fn is_valid_addr_spec(addr: &str) -> bool {
    if addr.is_empty() || addr.len() > 254 {
        return false;
    }
    if addr.bytes().any(|b| b <= 0x20 || b >= 0x7f) {
        return false;
    }
    let Some((local, domain)) = addr.split_once('@') else {
        return false;
    };
    if local.is_empty() || local.len() > 64 || domain.is_empty() || domain.contains('@') {
        return false;
    }
    if local.starts_with('.') || local.ends_with('.') || local.contains("..") {
        return false;
    }
    if !local.bytes().all(is_atext_or_dot) {
        return false;
    }
    if domain.starts_with('.') || domain.ends_with('.') || domain.contains("..") {
        return false;
    }
    for label in domain.split('.') {
        if label.is_empty() || label.len() > 63 {
            return false;
        }
        if label.starts_with('-') || label.ends_with('-') {
            return false;
        }
        if !label
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'-')
        {
            return false;
        }
    }
    true
}

const fn is_atext_or_dot(b: u8) -> bool {
    b.is_ascii_alphanumeric()
        || matches!(
            b,
            b'!' | b'#'
                | b'$'
                | b'%'
                | b'&'
                | b'\''
                | b'*'
                | b'+'
                | b'-'
                | b'/'
                | b'='
                | b'?'
                | b'^'
                | b'_'
                | b'`'
                | b'{'
                | b'|'
                | b'}'
                | b'~'
                | b'.'
        )
}

pub fn validate_password(value: &str) -> Result<(), Problem> {
    let count = value.chars().count();
    if !(12..=1024).contains(&count) {
        return Err(Problem::invalid(
            "password",
            "Use 12\u{2013}1024 characters.",
        ));
    }
    Ok(())
}

pub fn safe_return(value: &str) -> bool {
    if value.is_empty() {
        return true;
    }
    if !value.starts_with('/') {
        return false;
    }
    let Some(decoded) = percent_decode_path(value) else {
        return false;
    };
    if decoded.starts_with("//") || decoded.contains('\\') || decoded.chars().any(char::is_control)
    {
        return false;
    }
    let Ok(base) = Url::parse("https://console.invalid/") else {
        return false;
    };
    let Ok(destination) = base.join(value) else {
        return false;
    };
    destination.scheme() == base.scheme()
        && destination.host_str() == base.host_str()
        && destination.username().is_empty()
        && destination.password().is_none()
}

fn percent_decode_path(input: &str) -> Option<String> {
    let bytes = input.as_bytes();
    let mut out = Vec::with_capacity(bytes.len());
    let mut i = 0;
    while i < bytes.len() {
        if bytes[i] == b'%' {
            if i + 2 >= bytes.len() {
                return None;
            }
            let hi = hex_nibble(bytes[i + 1])?;
            let lo = hex_nibble(bytes[i + 2])?;
            out.push((hi << 4) | lo);
            i += 3;
        } else {
            out.push(bytes[i]);
            i += 1;
        }
    }
    String::from_utf8(out).ok()
}

const fn hex_nibble(b: u8) -> Option<u8> {
    match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        b'A'..=b'F' => Some(b - b'A' + 10),
        _ => None,
    }
}

pub fn validate_purpose(purpose: &str, resource: &str) -> Result<(), Problem> {
    match purpose {
        "password_enrollment"
        | "oidc_link"
        | "saml_link"
        | "mcp_executable_permit"
        | "mfa_manage" => {
            if resource.is_empty() {
                return Ok(());
            }
        }
        "oidc_unlink" | "saml_unlink" | "agent_delegation" => {
            if ids::valid(resource) {
                return Ok(());
            }
            return Err(Problem::fail(
                400,
                "invalid_identifier",
                "Use a valid UUID.",
            ));
        }
        _ => {}
    }
    Err(Problem::invalid(
        "purpose",
        "Use a supported security purpose and its required resource ID.",
    ))
}
