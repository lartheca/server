//! Playback sessions.
//!
//! server-go opens a session over gRPC with a streaming token it issued. The
//! engine remembers the token and the already-validated file path; every HTTP
//! request on the session must present the same token. Idle sessions expire.

use std::collections::HashMap;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::{Duration, Instant};

use tokio::sync::RwLock;

/// A session nobody has read from for this long is closed.
pub const IDLE_TIMEOUT: Duration = Duration::from_secs(4 * 60 * 60);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Mode {
    DirectPlay,
    Hls,
}

struct Session {
    token: String,
    path: PathBuf,
    mode: Mode,
    last_access: Instant,
    hls: Option<Arc<crate::transcode::HlsJob>>,
}

/// What the HTTP layer needs to serve a request.
#[derive(Clone)]
pub struct Grant {
    pub path: PathBuf,
    pub mode: Mode,
    pub hls: Option<Arc<crate::transcode::HlsJob>>,
}

#[derive(Clone, Default)]
pub struct Sessions {
    inner: Arc<RwLock<HashMap<String, Session>>>,
}

impl Sessions {
    pub fn new() -> Self {
        Self::default()
    }

    /// Registers a session and returns its id.
    pub async fn open(&self, token: String, path: PathBuf, mode: Mode) -> String {
        let id = uuid::Uuid::new_v4().simple().to_string();
        self.inner.write().await.insert(
            id.clone(),
            Session {
                token,
                path,
                mode,
                last_access: Instant::now(),
                hls: None,
            },
        );
        id
    }

    pub async fn open_hls(&self, token: String, path: PathBuf, job: Arc<crate::transcode::HlsJob>) -> String {
        let id = uuid::Uuid::new_v4().simple().to_string();
        self.inner.write().await.insert(id.clone(), Session {
            token, path, mode: Mode::Hls, last_access: Instant::now(), hls: Some(job),
        });
        id
    }

    /// Returns the session if it exists and `token` matches, and refreshes
    /// its idle timer. A wrong token and an unknown session look the same to
    /// the caller.
    pub async fn authorize(&self, id: &str, token: &str) -> Option<Grant> {
        let mut map = self.inner.write().await;
        let s = map.get_mut(id)?;
        if !constant_time_eq(s.token.as_bytes(), token.as_bytes()) {
            return None;
        }
        s.last_access = Instant::now();
        Some(Grant {
            path: s.path.clone(),
            mode: s.mode,
            hls: s.hls.clone(),
        })
    }

    /// Closes a session. Returns false if it did not exist.
    pub async fn close(&self, id: &str) -> bool {
        self.inner.write().await.remove(id).is_some()
    }

    /// Drops sessions idle for longer than `timeout`. Returns how many.
    pub async fn reap(&self, timeout: Duration) -> usize {
        let mut map = self.inner.write().await;
        let before = map.len();
        map.retain(|_, s| s.last_access.elapsed() < timeout);
        before - map.len()
    }

    #[cfg(test)]
    pub async fn any_path(&self) -> PathBuf {
        let map = self.inner.read().await;
        map.values().next().unwrap().path.clone()
    }

    #[cfg(test)]
    pub async fn len(&self) -> usize {
        self.inner.read().await.len()
    }
}

/// Compares secrets without leaking, through timing, how many leading bytes
/// match.
fn constant_time_eq(a: &[u8], b: &[u8]) -> bool {
    if a.len() != b.len() {
        return false;
    }
    a.iter().zip(b).fold(0u8, |acc, (x, y)| acc | (x ^ y)) == 0
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn open_authorize_close() {
        let s = Sessions::new();
        let id = s
            .open("tok".into(), "/media/a.mkv".into(), Mode::DirectPlay)
            .await;
        assert_eq!(id.len(), 32);

        let g = s.authorize(&id, "tok").await.expect("valid token");
        assert_eq!(g.path, PathBuf::from("/media/a.mkv"));
        assert!(s.authorize(&id, "nope").await.is_none());
        assert!(s.authorize(&id, "").await.is_none());
        assert!(s.authorize("unknown", "tok").await.is_none());

        assert!(s.close(&id).await);
        assert!(!s.close(&id).await);
        assert!(s.authorize(&id, "tok").await.is_none());
    }

    #[tokio::test]
    async fn ids_are_unique() {
        let s = Sessions::new();
        let a = s.open("t".into(), "/a".into(), Mode::DirectPlay).await;
        let b = s.open("t".into(), "/a".into(), Mode::DirectPlay).await;
        assert_ne!(a, b);
    }

    #[tokio::test]
    async fn reap_drops_idle_sessions_only() {
        let s = Sessions::new();
        let old = s.open("t".into(), "/a".into(), Mode::DirectPlay).await;
        tokio::time::sleep(Duration::from_millis(30)).await;
        let fresh = s.open("t".into(), "/b".into(), Mode::DirectPlay).await;

        assert_eq!(s.reap(Duration::from_millis(20)).await, 1);
        assert!(s.authorize(&old, "t").await.is_none());
        assert!(s.authorize(&fresh, "t").await.is_some());
    }

    #[test]
    fn constant_time() {
        assert!(constant_time_eq(b"abc", b"abc"));
        assert!(!constant_time_eq(b"abc", b"abd"));
        assert!(!constant_time_eq(b"abc", b"ab"));
    }
}
