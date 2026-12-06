use std::fs;
use std::io::Read;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::time::Duration;

use olp_domain::ids;
use olp_routing::McpStdioBinding;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use thiserror::Error;
use tokio::process::{Child, ChildStdin, ChildStdout, Command};

use crate::auth::BoxFuture;

#[derive(Debug, Error)]
pub enum StdioError {
    #[error("executable not found in configured directory")]
    Unknown,
    #[error("executable digest does not match expected build")]
    Changed,
    #[error("stdio io error: {0}")]
    Io(#[from] std::io::Error),
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutableFile {
    pub name: String,
    pub digest: String,
    pub size_bytes: u64,
}

#[derive(Debug, Clone)]
pub struct ExecutableDirectory {
    dir: PathBuf,
}

impl ExecutableDirectory {
    pub fn new(dir: impl Into<PathBuf>) -> Self {
        Self { dir: dir.into() }
    }

    pub fn dir(&self) -> &Path {
        &self.dir
    }

    pub fn list(&self) -> Result<Vec<ExecutableFile>, StdioError> {
        let mut files = Vec::new();
        for entry in fs::read_dir(&self.dir)? {
            let entry = entry?;
            let Some(name) = entry.file_name().to_str().map(str::to_owned) else {
                continue;
            };
            match self.describe(&name) {
                Ok(file) => files.push(file),
                Err(StdioError::Unknown) => {}
                Err(err) => return Err(err),
            }
        }
        files.sort_by(|a, b| a.name.cmp(&b.name));
        Ok(files)
    }

    pub fn describe(&self, name: &str) -> Result<ExecutableFile, StdioError> {
        let (path, meta) = self.lookup(name)?;
        let digest = file_digest(&path)?;
        Ok(ExecutableFile {
            name: name.to_owned(),
            digest,
            size_bytes: meta.len(),
        })
    }

    fn lookup(&self, name: &str) -> Result<(PathBuf, fs::Metadata), StdioError> {
        if !ids::valid_executable(name) {
            return Err(StdioError::Unknown);
        }
        let path = self.dir.join(name);
        let meta = match fs::metadata(&path) {
            Ok(meta) => meta,
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
                return Err(StdioError::Unknown);
            }
            Err(err) => return Err(StdioError::Io(err)),
        };
        if !meta.is_file() || (meta.permissions().mode() & 0o111) == 0 {
            return Err(StdioError::Unknown);
        }
        Ok((path, meta))
    }

    pub fn start(
        &self,
        name: &str,
        expected_digest: &str,
        timeout: Duration,
    ) -> Result<StdioProcess, StdioError> {
        let (path, _) = match self.lookup(name) {
            Ok(found) => found,
            Err(StdioError::Unknown) => return Err(StdioError::Changed),
            Err(err) => return Err(err),
        };
        let actual_digest = file_digest(&path)?;
        if actual_digest != expected_digest {
            return Err(StdioError::Changed);
        }
        let mut cmd = Command::new(&path);
        cmd.current_dir(&self.dir)
            .env_clear()
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .kill_on_drop(true);
        let mut child = cmd.spawn()?;
        let stdin = child.stdin.take().ok_or(StdioError::Unknown)?;
        let stdout = child.stdout.take().ok_or(StdioError::Unknown)?;
        Ok(StdioProcess {
            stdin: Some(stdin),
            stdout: Some(stdout),
            child,
            timeout,
        })
    }
}

pub struct StdioProcess {
    pub stdin: Option<ChildStdin>,
    pub stdout: Option<ChildStdout>,
    child: Child,
    timeout: Duration,
}

impl StdioProcess {
    pub const fn timeout(&self) -> Duration {
        self.timeout
    }

    pub async fn close(&mut self) {
        self.stdin.take();
        self.stdout.take();
        let _ = self.child.kill().await;
        let _ = self.child.wait().await;
    }
}

pub trait ExecutableStarter: Send + Sync {
    fn start<'a>(
        &'a self,
        binding: &'a McpStdioBinding,
        timeout: Duration,
    ) -> BoxFuture<'a, Result<StdioProcess, StdioError>>;
}

impl ExecutableStarter for ExecutableDirectory {
    fn start<'a>(
        &'a self,
        binding: &'a McpStdioBinding,
        timeout: Duration,
    ) -> BoxFuture<'a, Result<StdioProcess, StdioError>> {
        Box::pin(async move {
            ExecutableDirectory::start(self, &binding.executable, &binding.digest, timeout)
        })
    }
}

fn file_digest(path: &Path) -> Result<String, StdioError> {
    let mut file = fs::File::open(path)?;
    let mut hasher = Sha256::new();
    let mut buf = [0_u8; 8192];
    loop {
        let n = file.read(&mut buf)?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hex::encode(hasher.finalize()))
}
