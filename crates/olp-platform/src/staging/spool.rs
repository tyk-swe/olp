use std::collections::HashMap;
use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};

use rand::RngExt;
use sha2::{Digest, Sha256};
use thiserror::Error;

use super::recovery::{create_private_dir_all, create_private_file, open_spool_directory};

const READ_CHUNK_BYTES: usize = 64 * 1024;
const HANDLE_HEX_LEN: usize = 32;

pub const DEFAULT_CAPACITY_BYTES: u64 = 1024 * 1024 * 1024;
pub const MIN_CAPACITY_BYTES: u64 = 256 * 1024 * 1024;
pub const MAX_SPOOL_FILES: usize = 4096;

#[derive(Debug, Error)]
pub enum SpoolError {
    #[error("media spool capacity must be at least {minimum} bytes")]
    InvalidCapacity { minimum: u64 },
    #[error("media spool unavailable")]
    Unavailable,
    #[error("media source unreadable: {0}")]
    SourceRead(io::Error),
    #[error("media handle not found")]
    NotFound,
    #[error("invalid media handle")]
    InvalidHandle,
    #[error("invalid media filename")]
    InvalidFilename,
    #[error("media uploads require a length bound")]
    ZeroLimit,
    #[error("media body exceeds the configured limit of {maximum} bytes")]
    TooLarge { maximum: u64 },
    #[error("media spool io error: {0}")]
    Io(#[from] io::Error),
}

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub struct Handle(String);

impl Handle {
    pub(crate) fn generate() -> Self {
        let mut bytes = [0u8; HANDLE_HEX_LEN / 2];
        rand::rng().fill(&mut bytes);
        Self(hex::encode(bytes))
    }

    pub fn parse(value: &str) -> Result<Self, SpoolError> {
        if value.len() != HANDLE_HEX_LEN
            || !value
                .bytes()
                .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        {
            return Err(SpoolError::InvalidHandle);
        }
        Ok(Self(value.to_owned()))
    }

    pub fn as_str(&self) -> &str {
        &self.0
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Artifact {
    pub handle: Handle,
    pub digest: String,
    pub content_type: String,
    pub content_length: u64,
}

#[derive(Debug, Clone)]
pub struct UploadSpec {
    pub filename: String,
    pub content_type: String,
    pub maximum_length: u64,
}

#[derive(Debug)]
pub struct OpenedArtifact {
    pub artifact: Artifact,
    pub filename: String,
    pub file: File,
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct SpoolEntry {
    path: PathBuf,
    filename: String,
    digest: String,
    content_type: String,
    content_length: u64,
}

pub struct Spool {
    root: PathBuf,
    _owner_lock: File,
    capacity_bytes: u64,
    max_files: usize,
    used_bytes: AtomicU64,
    file_count: AtomicUsize,
    closed: AtomicBool,
    entries: Mutex<HashMap<String, SpoolEntry>>,
}

impl Spool {
    pub fn new(base_dir: impl AsRef<Path>, capacity_bytes: u64) -> Result<Arc<Self>, SpoolError> {
        if capacity_bytes < MIN_CAPACITY_BYTES {
            return Err(SpoolError::InvalidCapacity {
                minimum: MIN_CAPACITY_BYTES,
            });
        }
        Self::open_bounded(base_dir, capacity_bytes, MAX_SPOOL_FILES)
    }

    pub fn open_bounded(
        base_dir: impl AsRef<Path>,
        capacity_bytes: u64,
        max_files: usize,
    ) -> Result<Arc<Self>, SpoolError> {
        if capacity_bytes == 0 {
            return Err(SpoolError::InvalidCapacity { minimum: 1 });
        }
        if max_files == 0 {
            return Err(SpoolError::Unavailable);
        }
        let base = base_dir.as_ref();
        create_private_dir_all(base)?;
        let (root, owner_lock) = open_spool_directory(base)?;
        Ok(Arc::new(Self {
            root,
            _owner_lock: owner_lock,
            capacity_bytes,
            max_files,
            used_bytes: AtomicU64::new(0),
            file_count: AtomicUsize::new(0),
            closed: AtomicBool::new(false),
            entries: Mutex::new(HashMap::new()),
        }))
    }

    pub fn root(&self) -> &Path {
        &self.root
    }

    pub const fn capacity_bytes(&self) -> u64 {
        self.capacity_bytes
    }

    pub fn used_bytes(&self) -> u64 {
        self.used_bytes.load(Ordering::Acquire)
    }

    pub fn file_count(&self) -> usize {
        self.file_count.load(Ordering::Acquire)
    }

    pub fn put<R: Read>(
        self: &Arc<Self>,
        spec: UploadSpec,
        mut body: R,
    ) -> Result<StagedEntry, SpoolError> {
        if self.closed.load(Ordering::Acquire) {
            return Err(SpoolError::Unavailable);
        }
        if spec.maximum_length == 0 {
            return Err(SpoolError::ZeroLimit);
        }
        let filename = safe_filename(&spec.filename)?;
        if !self.try_reserve_file_slot() {
            return Err(SpoolError::Unavailable);
        }

        let handle = Handle::generate();
        let target = self.root.join(handle.as_str());
        let mut pending = PendingWrite {
            spool: Arc::clone(self),
            path: target.clone(),
            reserved_bytes: 0,
            committed: false,
        };

        let mut file = create_private_file(&target).map_err(|_| SpoolError::Unavailable)?;
        let mut hasher = Sha256::new();
        let mut buffer = vec![0u8; READ_CHUNK_BYTES];
        let mut written: u64 = 0;

        loop {
            let read_len = body.read(&mut buffer).map_err(SpoolError::SourceRead)?;
            if read_len == 0 {
                break;
            }
            let chunk = &buffer[..read_len];
            let chunk_len = read_len as u64;
            let next = written.checked_add(chunk_len).ok_or(SpoolError::TooLarge {
                maximum: spec.maximum_length,
            })?;
            if next > spec.maximum_length {
                return Err(SpoolError::TooLarge {
                    maximum: spec.maximum_length,
                });
            }
            if !pending.reserve_bytes(chunk_len) {
                return Err(SpoolError::Unavailable);
            }
            file.write_all(chunk).map_err(|_| SpoolError::Unavailable)?;
            hasher.update(chunk);
            written = next;
        }
        file.flush().map_err(|_| SpoolError::Unavailable)?;
        drop(file);

        let digest = hex::encode(hasher.finalize());
        let entry = SpoolEntry {
            path: target,
            filename,
            digest: digest.clone(),
            content_type: spec.content_type.clone(),
            content_length: written,
        };
        {
            let mut entries = self
                .entries
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            entries.insert(handle.as_str().to_owned(), entry);
        }
        pending.committed = true;

        Ok(StagedEntry {
            spool: Arc::clone(self),
            artifact: Artifact {
                handle,
                digest,
                content_type: spec.content_type,
                content_length: written,
            },
            armed: true,
        })
    }

    pub fn open(&self, handle: &Handle) -> Result<OpenedArtifact, SpoolError> {
        let entry = {
            let entries = self
                .entries
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            entries
                .get(handle.as_str())
                .cloned()
                .ok_or(SpoolError::NotFound)?
        };
        match File::open(&entry.path) {
            Ok(file) => Ok(OpenedArtifact {
                artifact: Artifact {
                    handle: handle.clone(),
                    digest: entry.digest,
                    content_type: entry.content_type,
                    content_length: entry.content_length,
                },
                filename: entry.filename,
                file,
            }),
            Err(err) if err.kind() == io::ErrorKind::NotFound => {
                let removed = {
                    let mut entries = self
                        .entries
                        .lock()
                        .unwrap_or_else(std::sync::PoisonError::into_inner);
                    if entries.get(handle.as_str()) == Some(&entry) {
                        entries.remove(handle.as_str()).is_some()
                    } else {
                        false
                    }
                };
                if removed {
                    self.release_file(entry.content_length);
                }
                Err(SpoolError::NotFound)
            }
            Err(_) => Err(SpoolError::Unavailable),
        }
    }

    pub fn remove(&self, handle: &Handle) -> Result<(), SpoolError> {
        let entry = {
            let mut entries = self
                .entries
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            entries
                .remove(handle.as_str())
                .ok_or(SpoolError::NotFound)?
        };
        match fs::remove_file(&entry.path) {
            Ok(()) => {
                self.release_file(entry.content_length);
                Ok(())
            }
            Err(err) if err.kind() == io::ErrorKind::NotFound => {
                self.release_file(entry.content_length);
                Err(SpoolError::NotFound)
            }
            Err(_) => {
                self.release_file(entry.content_length);
                Err(SpoolError::Unavailable)
            }
        }
    }

    pub fn close(&self) -> io::Result<()> {
        if self.closed.swap(true, Ordering::AcqRel) {
            return Ok(());
        }
        let mut entries = self
            .entries
            .lock()
            .unwrap_or_else(std::sync::PoisonError::into_inner);
        entries.clear();
        drop(entries);
        self.used_bytes.store(0, Ordering::Release);
        self.file_count.store(0, Ordering::Release);
        match fs::remove_dir_all(&self.root) {
            Ok(()) => Ok(()),
            Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
            Err(err) => Err(err),
        }
    }

    fn try_reserve_bytes(&self, bytes: u64) -> bool {
        let mut used = self.used_bytes.load(Ordering::Acquire);
        loop {
            let Some(next) = used.checked_add(bytes) else {
                return false;
            };
            if next > self.capacity_bytes {
                return false;
            }
            match self.used_bytes.compare_exchange_weak(
                used,
                next,
                Ordering::AcqRel,
                Ordering::Acquire,
            ) {
                Ok(_) => return true,
                Err(observed) => used = observed,
            }
        }
    }

    fn try_reserve_file_slot(&self) -> bool {
        let mut count = self.file_count.load(Ordering::Acquire);
        loop {
            if count >= self.max_files {
                return false;
            }
            match self.file_count.compare_exchange_weak(
                count,
                count + 1,
                Ordering::AcqRel,
                Ordering::Acquire,
            ) {
                Ok(_) => return true,
                Err(observed) => count = observed,
            }
        }
    }

    fn release_file(&self, bytes: u64) {
        if bytes > 0 {
            self.used_bytes.fetch_sub(bytes, Ordering::AcqRel);
        }
        self.file_count.fetch_sub(1, Ordering::AcqRel);
    }
}

impl Drop for Spool {
    fn drop(&mut self) {
        let _ = self.close();
    }
}

struct PendingWrite {
    spool: Arc<Spool>,
    path: PathBuf,
    reserved_bytes: u64,
    committed: bool,
}

impl PendingWrite {
    fn reserve_bytes(&mut self, bytes: u64) -> bool {
        if !self.spool.try_reserve_bytes(bytes) {
            return false;
        }
        self.reserved_bytes += bytes;
        true
    }
}

impl Drop for PendingWrite {
    fn drop(&mut self) {
        if self.committed {
            return;
        }
        let _ = fs::remove_file(&self.path);
        self.spool.release_file(self.reserved_bytes);
    }
}

pub struct StagedEntry {
    spool: Arc<Spool>,
    artifact: Artifact,
    armed: bool,
}

impl StagedEntry {
    pub const fn artifact(&self) -> &Artifact {
        &self.artifact
    }

    pub const fn handle(&self) -> &Handle {
        &self.artifact.handle
    }

    pub fn disarm(mut self) -> Artifact {
        self.armed = false;
        self.artifact.clone()
    }
}

impl Drop for StagedEntry {
    fn drop(&mut self) {
        if self.armed {
            let _ = self.spool.remove(&self.artifact.handle);
        }
    }
}

pub fn safe_filename(value: &str) -> Result<String, SpoolError> {
    let normalized = value.replace('\\', "/");
    let trimmed = normalized.trim_end_matches('/');
    let base = trimmed.rsplit('/').next().unwrap_or("");
    if base.is_empty() || base == "." || base == ".." || base.len() > 255 {
        return Err(SpoolError::InvalidFilename);
    }
    if base.chars().any(|c| (c as u32) < 0x20 || c as u32 == 0x7f) {
        return Err(SpoolError::InvalidFilename);
    }
    Ok(base.to_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_base(label: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!(
            "olp-staging-test-{label}-{}-{}",
            std::process::id(),
            Handle::generate().as_str()
        ));
        let _ = fs::create_dir_all(&dir);
        dir
    }

    #[test]
    fn enforces_global_and_per_entry_caps_and_cleans_up_on_drop() {
        let base = temp_base("caps");
        let Ok(spool) = Spool::open_bounded(&base, 16, 4) else {
            panic!("bounded spool should open");
        };

        let too_large = spool.put(
            UploadSpec {
                filename: "big.bin".to_owned(),
                content_type: "application/octet-stream".to_owned(),
                maximum_length: 4,
            },
            &b"12345"[..],
        );
        assert!(matches!(
            too_large,
            Err(SpoolError::TooLarge { maximum: 4 })
        ));
        assert_eq!(spool.used_bytes(), 0);
        assert_eq!(spool.file_count(), 0);

        let Ok(entry1) = spool.put(
            UploadSpec {
                filename: "../../nested/doc.txt".to_owned(),
                content_type: "text/plain".to_owned(),
                maximum_length: 12,
            },
            &b"0123456789"[..],
        ) else {
            panic!("first upload should succeed");
        };
        assert_eq!(spool.used_bytes(), 10);
        assert_eq!(spool.file_count(), 1);
        let file_path = spool.root().join(entry1.handle().as_str());
        assert!(file_path.exists());

        let Ok(mut opened) = spool.open(entry1.handle()) else {
            panic!("staged artifact should open");
        };
        assert_eq!(opened.filename, "doc.txt");
        let mut content = Vec::new();
        assert!(opened.file.read_to_end(&mut content).is_ok());
        assert_eq!(content, b"0123456789");
        drop(opened);

        let exceeds_global = spool.put(
            UploadSpec {
                filename: "second.bin".to_owned(),
                content_type: "application/octet-stream".to_owned(),
                maximum_length: 10,
            },
            &b"abcdefg"[..],
        );
        assert!(matches!(exceeds_global, Err(SpoolError::Unavailable)));
        assert_eq!(spool.used_bytes(), 10);
        assert_eq!(spool.file_count(), 1);

        drop(entry1);
        assert!(!file_path.exists());
        assert_eq!(spool.used_bytes(), 0);
        assert_eq!(spool.file_count(), 0);

        let root_path = spool.root().to_path_buf();
        drop(spool);
        assert!(!root_path.exists());
        let _ = fs::remove_dir_all(&base);
    }

    #[test]
    fn reclaims_orphaned_spool_directories_while_preserving_live_ones() {
        let base = temp_base("reclaim");
        let orphan = base.join("olp-media-999999-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa");
        assert!(fs::create_dir_all(&orphan).is_ok());
        assert!(fs::write(orphan.join("stale"), b"data").is_ok());

        let Ok(live_spool) = Spool::open_bounded(&base, 1024, 8) else {
            panic!("first live spool should open");
        };
        assert!(!orphan.exists());
        assert!(live_spool.root().exists());

        let Ok(second_spool) = Spool::open_bounded(&base, 1024, 8) else {
            panic!("second live spool should open");
        };
        assert!(live_spool.root().exists());
        assert!(second_spool.root().exists());

        drop(second_spool);
        drop(live_spool);
        let _ = fs::remove_dir_all(&base);
    }

    #[test]
    fn validates_filenames_and_minimum_production_capacity() {
        let base = temp_base("validate");
        assert!(matches!(
            Spool::new(&base, MIN_CAPACITY_BYTES - 1),
            Err(SpoolError::InvalidCapacity { .. })
        ));
        assert_eq!(safe_filename("a\\b\\c.png").ok().as_deref(), Some("c.png"));
        assert!(safe_filename("").is_err());
        assert!(safe_filename("..").is_err());
        assert!(safe_filename("bad\0name").is_err());
        assert!(safe_filename("bad\nname").is_err());
        assert!(Handle::parse("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz").is_err());
        let _ = fs::remove_dir_all(&base);
    }
}
