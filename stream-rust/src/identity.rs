//! The engine's persistent iroh identity.
//!
//! The secret key is generated at first start and kept as its 32 raw bytes in
//! `<LARTHECA_CONFIG_DIR>/iroh.key`, mode `0600`, so the server keeps the same
//! NodeID across restarts and image updates. The key is never logged.

use std::fmt;
use std::fs::{self, OpenOptions};
use std::io::{self, Write};
use std::os::unix::fs::{OpenOptionsExt, PermissionsExt};
use std::path::{Path, PathBuf};

use iroh::SecretKey;

/// Name of the key file inside the configuration folder.
pub const KEY_FILE: &str = "iroh.key";

const KEY_LEN: usize = 32;
const KEY_MODE: u32 = 0o600;

#[derive(Debug)]
pub enum IdentityError {
    Io { path: PathBuf, source: io::Error },
    WrongSize { path: PathBuf, len: u64 },
}

impl fmt::Display for IdentityError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Io { path, source } => write!(f, "iroh key {}: {source}", path.display()),
            Self::WrongSize { path, len } => write!(
                f,
                "iroh key {}: expected {KEY_LEN} bytes, found {len}; \
                 the file is not an iroh secret key",
                path.display()
            ),
        }
    }
}

impl std::error::Error for IdentityError {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Self::Io { source, .. } => Some(source),
            Self::WrongSize { .. } => None,
        }
    }
}

/// Loads the secret key at `path`, or generates and stores one if the file
/// does not exist. An existing key file is never overwritten; its permissions
/// are tightened to `0600` if needed.
pub fn load_or_create(path: &Path) -> Result<SecretKey, IdentityError> {
    let io_err = |source| IdentityError::Io {
        path: path.to_path_buf(),
        source,
    };
    match fs::read(path) {
        Ok(bytes) => {
            let bytes: [u8; KEY_LEN] =
                bytes
                    .as_slice()
                    .try_into()
                    .map_err(|_| IdentityError::WrongSize {
                        path: path.to_path_buf(),
                        len: bytes.len() as u64,
                    })?;
            let perms = fs::metadata(path).map_err(io_err)?.permissions();
            let mode = perms.mode() & 0o777;
            if mode != KEY_MODE {
                tracing::warn!(
                    path = %path.display(),
                    mode = %format!("{mode:03o}"),
                    "iroh key file had unexpected permissions; setting mode 600"
                );
                fs::set_permissions(path, fs::Permissions::from_mode(KEY_MODE)).map_err(io_err)?;
            }
            Ok(SecretKey::from_bytes(&bytes))
        }
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            let key = SecretKey::generate();
            write_new(path, &key.to_bytes()).map_err(io_err)?;
            Ok(key)
        }
        Err(e) => Err(io_err(e)),
    }
}

/// Writes `bytes` to a `0600` temporary file next to `path`, then renames it
/// into place, so a crash never leaves half a key behind.
fn write_new(path: &Path, bytes: &[u8]) -> io::Result<()> {
    let dir = path
        .parent()
        .filter(|p| !p.as_os_str().is_empty())
        .unwrap_or(Path::new("."));
    fs::create_dir_all(dir)?;
    let tmp = dir.join(format!(".{KEY_FILE}.{}.tmp", uuid::Uuid::new_v4()));
    let result = (|| {
        let mut f = OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(KEY_MODE)
            .open(&tmp)?;
        f.write_all(bytes)?;
        f.sync_all()?;
        fs::rename(&tmp, path)?;
        // Make the rename itself durable.
        fs::File::open(dir)?.sync_all()
    })();
    if result.is_err() {
        let _ = fs::remove_file(&tmp);
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    fn mode(path: &Path) -> u32 {
        std::fs::metadata(path).unwrap().permissions().mode() & 0o777
    }

    #[test]
    fn secret_key_is_created_once() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(KEY_FILE);
        let first = load_or_create(&path).unwrap();
        assert_eq!(std::fs::read(&path).unwrap().len(), 32);
        assert_eq!(mode(&path), 0o600);
        let second = load_or_create(&path).unwrap();
        assert_eq!(first.public(), second.public());
        // Only the key file is left behind, no temporary file.
        assert_eq!(std::fs::read_dir(dir.path()).unwrap().count(), 1);
    }

    #[test]
    fn secret_key_rejects_wrong_size() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(KEY_FILE);
        std::fs::write(&path, b"1234567").unwrap();
        assert!(load_or_create(&path).is_err());
        assert_eq!(std::fs::read(&path).unwrap(), b"1234567");
    }

    #[test]
    fn secret_key_tightens_permissions() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(KEY_FILE);
        let key = load_or_create(&path).unwrap();
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o644)).unwrap();
        let again = load_or_create(&path).unwrap();
        assert_eq!(key.public(), again.public());
        assert_eq!(mode(&path), 0o600);
    }

    #[test]
    fn secret_key_creates_parent_dir() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("a").join("b").join(KEY_FILE);
        load_or_create(&path).unwrap();
        assert!(path.is_file());
    }
}
