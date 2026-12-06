use std::fs::OpenOptions;
use std::io::Read;
use std::path::Path;

use super::crypto::SecretError;

pub const ALLOWED_SECRET_MODES: [u32; 4] = [0o400, 0o440, 0o600, 0o640];
pub const MAX_SECRET_FILE_BYTES: usize = 65_536;

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
const O_NONBLOCK_FLAG: i32 = 0o4000;
#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
const O_NOFOLLOW_FLAG: i32 = 0o400_000;

#[cfg(all(target_os = "linux", target_arch = "aarch64"))]
const O_NONBLOCK_FLAG: i32 = 0o4000;
#[cfg(all(target_os = "linux", target_arch = "aarch64"))]
const O_NOFOLLOW_FLAG: i32 = 0o100_000;

#[cfg(target_os = "macos")]
const O_NONBLOCK_FLAG: i32 = 0x0004;
#[cfg(target_os = "macos")]
const O_NOFOLLOW_FLAG: i32 = 0x0100;

pub fn read_file(path: impl AsRef<Path>) -> Result<Vec<u8>, SecretError> {
    let data = read_raw_file(path)?;
    let trimmed = trim_ascii_and_unicode_whitespace(&data);
    if trimmed.is_empty() {
        return Err(SecretError::InvalidFileLength);
    }
    Ok(trimmed.to_vec())
}

pub fn read_raw_file(path: impl AsRef<Path>) -> Result<Vec<u8>, SecretError> {
    read_raw_file_with_flags(path.as_ref(), false)
}

pub fn read_bootstrap_token(path: impl AsRef<Path>) -> Option<String> {
    let data = read_raw_file_with_flags(path.as_ref(), true).ok()?;
    let text = std::str::from_utf8(&data).ok()?;
    let trimmed = text.trim();
    if !(32..=256).contains(&trimmed.len()) {
        return None;
    }
    Some(trimmed.to_owned())
}

pub fn validate_secret_mode(mode: u32) -> bool {
    ALLOWED_SECRET_MODES.contains(&(mode & 0o777))
}

fn read_raw_file_with_flags(path: &Path, no_follow: bool) -> Result<Vec<u8>, SecretError> {
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        let flags = if no_follow {
            O_NONBLOCK_FLAG | O_NOFOLLOW_FLAG
        } else {
            O_NONBLOCK_FLAG
        };
        options.custom_flags(flags);
    }
    let file = options.open(path).map_err(|err| {
        if err.kind() == std::io::ErrorKind::NotFound {
            SecretError::FileNotFound
        } else {
            SecretError::FileUnreadable
        }
    })?;
    let meta = file.metadata().map_err(|_| SecretError::InvalidFileMode)?;
    if !meta.file_type().is_file() {
        return Err(SecretError::InvalidFileMode);
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        if !validate_secret_mode(meta.permissions().mode()) {
            return Err(SecretError::InvalidFileMode);
        }
    }
    let mut data = Vec::new();
    let limit = (MAX_SECRET_FILE_BYTES + 1) as u64;
    file.take(limit)
        .read_to_end(&mut data)
        .map_err(|_| SecretError::InvalidFileLength)?;
    if data.is_empty() || data.len() > MAX_SECRET_FILE_BYTES {
        return Err(SecretError::InvalidFileLength);
    }
    Ok(data)
}

fn trim_ascii_and_unicode_whitespace(bytes: &[u8]) -> &[u8] {
    if let Ok(text) = std::str::from_utf8(bytes) {
        return text.trim().as_bytes();
    }
    let start = bytes
        .iter()
        .position(|b| !b.is_ascii_whitespace())
        .unwrap_or(bytes.len());
    let end = bytes
        .iter()
        .rposition(|b| !b.is_ascii_whitespace())
        .map_or(start, |idx| idx + 1);
    &bytes[start..end]
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::os::unix::fs::PermissionsExt;
    use std::path::PathBuf;

    use super::*;

    fn temp_dir(name: &str) -> PathBuf {
        let dir =
            std::env::temp_dir().join(format!("olp-secrets-test-{name}-{}", uuid::Uuid::new_v4()));
        assert!(fs::create_dir_all(&dir).is_ok());
        dir
    }

    fn write_with_mode(dir: &Path, name: &str, content: &[u8], mode: u32) -> PathBuf {
        let path = dir.join(name);
        assert!(fs::write(&path, content).is_ok());
        assert!(fs::set_permissions(&path, fs::Permissions::from_mode(mode)).is_ok());
        path
    }

    #[test]
    fn read_file_enforces_allowed_modes_and_length() {
        let dir = temp_dir("modes");
        for mode in ALLOWED_SECRET_MODES {
            let p = write_with_mode(&dir, &format!("ok_{mode:o}"), b"  secret-value \n", mode);
            let read = read_file(&p);
            assert_eq!(read.ok().as_deref(), Some(b"secret-value".as_slice()));
        }

        for bad_mode in [0o644, 0o604, 0o660, 0o700, 0o666] {
            let p = write_with_mode(&dir, &format!("bad_{bad_mode:o}"), b"secret", bad_mode);
            assert_eq!(read_file(&p).err(), Some(SecretError::InvalidFileMode));
        }

        assert_eq!(
            read_file(dir.join("absent")).err(),
            Some(SecretError::FileNotFound)
        );
        assert_eq!(read_file(&dir).err(), Some(SecretError::InvalidFileMode));

        let empty = write_with_mode(&dir, "empty", b"  \n", 0o600);
        assert_eq!(
            read_file(&empty).err(),
            Some(SecretError::InvalidFileLength)
        );

        let big = write_with_mode(&dir, "big", &vec![b'x'; MAX_SECRET_FILE_BYTES + 1], 0o600);
        assert_eq!(read_file(&big).err(), Some(SecretError::InvalidFileLength));

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn read_bootstrap_token_rejects_symlinks_and_out_of_range_lengths() {
        let dir = temp_dir("bootstrap");
        let valid_token = "a".repeat(64);
        let target = write_with_mode(&dir, "token", format!("{valid_token}\n").as_bytes(), 0o600);
        assert_eq!(read_bootstrap_token(&target), Some(valid_token));

        let short = write_with_mode(&dir, "short", b"too-short", 0o600);
        assert_eq!(read_bootstrap_token(&short), None);

        let link = dir.join("token-link");
        assert!(std::os::unix::fs::symlink(&target, &link).is_ok());
        assert_eq!(read_bootstrap_token(&link), None);

        let _ = fs::remove_dir_all(&dir);
    }
}
