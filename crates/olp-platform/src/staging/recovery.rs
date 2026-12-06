use std::fs::{self, File, OpenOptions};
use std::io;
use std::path::{Path, PathBuf};

use super::spool::{Handle, SpoolError};

const SPOOL_OWNER_FILE: &str = ".owner.lock";
const SPOOL_RECOVERY_FILE: &str = ".recovery.lock";
const SPOOL_DIR_PREFIX: &str = "olp-media-";

pub(crate) fn open_spool_directory(base: &Path) -> Result<(PathBuf, File), SpoolError> {
    let recovery = open_lock_file(&base.join(SPOOL_RECOVERY_FILE))?;
    recovery.lock()?;
    for entry in fs::read_dir(base)? {
        let entry = entry?;
        let name = entry.file_name();
        let Some(name_str) = name.to_str() else {
            continue;
        };
        if !name_str.starts_with(SPOOL_DIR_PREFIX) || !entry.file_type()?.is_dir() {
            continue;
        }
        reclaim_spool(&entry.path())?;
    }
    let root = base.join(format!(
        "{SPOOL_DIR_PREFIX}{}-{}",
        std::process::id(),
        Handle::generate().as_str()
    ));
    create_private_dir(&root)?;
    let owner_path = root.join(SPOOL_OWNER_FILE);
    let owner = match create_private_rw_file(&owner_path) {
        Ok(file) => file,
        Err(err) => {
            let _ = fs::remove_dir_all(&root);
            return Err(err.into());
        }
    };
    if let Err(err) = owner.try_lock() {
        drop(owner);
        let _ = fs::remove_dir_all(&root);
        return Err(io::Error::other(err).into());
    }
    drop(recovery);
    Ok((root, owner))
}

fn reclaim_spool(root: &Path) -> io::Result<()> {
    let owner_path = root.join(SPOOL_OWNER_FILE);
    let owner = match OpenOptions::new().read(true).write(true).open(&owner_path) {
        Ok(file) => file,
        Err(err) if err.kind() == io::ErrorKind::NotFound => return fs::remove_dir_all(root),
        Err(err) => return Err(err),
    };
    match owner.try_lock() {
        Ok(()) => {
            drop(owner);
            fs::remove_dir_all(root)
        }
        Err(fs::TryLockError::WouldBlock) => Ok(()),
        Err(fs::TryLockError::Error(err)) => Err(err),
    }
}

pub(crate) fn create_private_dir_all(path: &Path) -> io::Result<()> {
    fs::create_dir_all(path)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(path, fs::Permissions::from_mode(0o700))?;
    }
    Ok(())
}

fn create_private_dir(path: &Path) -> io::Result<()> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        fs::DirBuilder::new().mode(0o700).create(path)
    }
    #[cfg(not(unix))]
    {
        fs::create_dir(path)
    }
}

pub(crate) fn create_private_file(path: &Path) -> io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create_new(true).write(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    opts.open(path)
}

fn create_private_rw_file(path: &Path) -> io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create_new(true).read(true).write(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    opts.open(path)
}

fn open_lock_file(path: &Path) -> io::Result<File> {
    let mut opts = OpenOptions::new();
    opts.create(true).read(true).write(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        opts.mode(0o600);
    }
    opts.open(path)
}
