//! Confinement of every file the engine opens to the media root.
//!
//! server-go sends absolute paths, but the engine does not trust them:
//! `..` components and symlinks are resolved first, and the result must still
//! be a regular file under the media root (CLAUDE.md, "stream-rust").

use std::fmt;
use std::io;
use std::path::{Path, PathBuf};

#[derive(Debug)]
pub enum PathError {
    /// The request did not give an absolute path.
    NotAbsolute,
    /// The resolved path is outside the media root.
    OutsideRoot,
    /// Nothing exists at this path.
    NotFound,
    /// The path exists but is not a regular file.
    NotAFile,
    /// The media root itself is missing or unreadable.
    Root(io::Error),
    Io(io::Error),
}

impl fmt::Display for PathError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::NotAbsolute => f.write_str("path must be absolute"),
            Self::OutsideRoot => f.write_str("path is outside the media directory"),
            Self::NotFound => f.write_str("file not found"),
            Self::NotAFile => f.write_str("not a regular file"),
            Self::Root(e) => write!(f, "media directory unavailable: {e}"),
            Self::Io(e) => write!(f, "cannot resolve path: {e}"),
        }
    }
}

impl std::error::Error for PathError {}

/// Resolves `requested` and checks that it is a regular file inside `root`.
/// Returns the canonical path, which is the only one the caller may open.
pub async fn resolve(root: &Path, requested: &str) -> Result<PathBuf, PathError> {
    let requested = Path::new(requested);
    if !requested.is_absolute() {
        return Err(PathError::NotAbsolute);
    }

    let configured_root = root;
    let root = tokio::fs::canonicalize(root)
        .await
        .map_err(PathError::Root)?;

    let resolved = match tokio::fs::canonicalize(requested).await {
        Ok(p) => p,
        Err(e) if e.kind() == io::ErrorKind::NotFound => {
            // Do not reveal whether a path outside the root exists.
            // The root may itself be a symlink: accept either spelling.
            let inside = [configured_root, root.as_path()]
                .iter()
                .any(|r| lexically_inside(r, requested));
            return Err(if inside {
                PathError::NotFound
            } else {
                PathError::OutsideRoot
            });
        }
        Err(e) => return Err(PathError::Io(e)),
    };

    if !resolved.starts_with(&root) {
        return Err(PathError::OutsideRoot);
    }

    let meta = tokio::fs::metadata(&resolved)
        .await
        .map_err(PathError::Io)?;
    if !meta.is_file() {
        return Err(PathError::NotAFile);
    }
    Ok(resolved)
}

/// Normalizes `.` and `..` without touching the filesystem.
fn lexically_inside(root: &Path, p: &Path) -> bool {
    use std::path::Component;
    let mut out = PathBuf::new();
    for c in p.components() {
        match c {
            Component::ParentDir => {
                out.pop();
            }
            Component::CurDir => {}
            other => out.push(other),
        }
    }
    out.starts_with(root)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn setup() -> (tempfile::TempDir, PathBuf, PathBuf) {
        let base = tempfile::tempdir().unwrap();
        let root = base.path().join("media");
        std::fs::create_dir_all(root.join("Movies")).unwrap();
        std::fs::write(root.join("Movies/film.mkv"), b"x").unwrap();
        let outside = base.path().join("secret.txt");
        std::fs::write(&outside, b"x").unwrap();
        (base, root, outside)
    }

    fn s(p: &Path) -> String {
        p.to_str().unwrap().to_string()
    }

    #[tokio::test]
    async fn accepts_file_inside_root() {
        let (_b, root, _) = setup();
        let got = resolve(&root, &s(&root.join("Movies/film.mkv")))
            .await
            .unwrap();
        assert!(got.ends_with("Movies/film.mkv"));
    }

    #[tokio::test]
    async fn rejects_relative_path() {
        let (_b, root, _) = setup();
        assert!(matches!(
            resolve(&root, "Movies/film.mkv").await,
            Err(PathError::NotAbsolute)
        ));
    }

    #[tokio::test]
    async fn rejects_parent_dir_escape() {
        let (_b, root, _) = setup();
        let p = format!("{}/Movies/../../secret.txt", s(&root));
        assert!(matches!(
            resolve(&root, &p).await,
            Err(PathError::OutsideRoot)
        ));
    }

    #[tokio::test]
    async fn rejects_symlink_escape() {
        let (_b, root, outside) = setup();
        let link = root.join("Movies/link.mkv");
        std::os::unix::fs::symlink(&outside, &link).unwrap();
        assert!(matches!(
            resolve(&root, &s(&link)).await,
            Err(PathError::OutsideRoot)
        ));
    }

    #[tokio::test]
    async fn missing_inside_is_not_found_but_missing_outside_is_outside() {
        let (_b, root, _) = setup();
        assert!(matches!(
            resolve(&root, &s(&root.join("Movies/none.mkv"))).await,
            Err(PathError::NotFound)
        ));
        assert!(matches!(
            resolve(&root, "/definitely/not/here.mkv").await,
            Err(PathError::OutsideRoot)
        ));
    }

    #[tokio::test]
    async fn missing_file_under_a_symlinked_root_is_not_found() {
        let (b, root, _) = setup();
        let link = b.path().join("media-link");
        std::os::unix::fs::symlink(&root, &link).unwrap();
        let real = root.canonicalize().unwrap();
        for p in [link.join("Movies/none.mkv"), real.join("Movies/none.mkv")] {
            let got = resolve(&link, &s(&p)).await;
            assert!(matches!(got, Err(PathError::NotFound)), "{p:?}: {got:?}");
        }
    }

    #[tokio::test]
    async fn rejects_directory() {
        let (_b, root, _) = setup();
        assert!(matches!(
            resolve(&root, &s(&root.join("Movies"))).await,
            Err(PathError::NotAFile)
        ));
    }
}
