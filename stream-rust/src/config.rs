use std::path::PathBuf;

pub const DEFAULT_SOCKET: &str = "/run/lartheca/engine.sock";
pub const DEFAULT_HTTP_SOCKET: &str = "/run/lartheca/stream.sock";
pub const DEFAULT_MEDIA_DIR: &str = "/media";
pub const DEFAULT_FFPROBE: &str = "ffprobe";

#[derive(Clone, Debug)]
pub struct Config {
    /// Unix socket shared with server-go.
    pub socket_path: PathBuf,
    /// Unix socket for media bytes, reverse-proxied by server-go under /stream/.
    pub http_socket_path: PathBuf,
    /// Administrator switch: when false, clients must decode locally.
    pub transcoding_enabled: bool,
    /// File descriptor s6 gives us to signal readiness.
    pub ready_fd: Option<i32>,
    /// Root of the media libraries. The engine never opens a file outside it.
    pub media_dir: PathBuf,
    /// FFprobe executable.
    pub ffprobe: PathBuf,
}

impl Config {
    pub fn from_env() -> Self {
        Self::from_lookup(|k| std::env::var(k).ok())
    }

    pub fn from_lookup(get: impl Fn(&str) -> Option<String>) -> Self {
        Self {
            socket_path: get("LARTHECA_ENGINE_SOCKET")
                .map(PathBuf::from)
                .unwrap_or_else(|| PathBuf::from(DEFAULT_SOCKET)),
            http_socket_path: get("LARTHECA_ENGINE_HTTP_SOCKET")
                .map(PathBuf::from)
                .unwrap_or_else(|| PathBuf::from(DEFAULT_HTTP_SOCKET)),
            transcoding_enabled: get("LARTHECA_TRANSCODING")
                .map(|v| {
                    !matches!(
                        v.to_ascii_lowercase().as_str(),
                        "0" | "false" | "off" | "no"
                    )
                })
                .unwrap_or(true),
            ready_fd: get("LARTHECA_READY_FD").and_then(|v| v.parse().ok()),
            media_dir: get("LARTHECA_MEDIA_DIR")
                .map(PathBuf::from)
                .unwrap_or_else(|| PathBuf::from(DEFAULT_MEDIA_DIR)),
            ffprobe: get("LARTHECA_FFPROBE")
                .map(PathBuf::from)
                .unwrap_or_else(|| PathBuf::from(DEFAULT_FFPROBE)),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    fn cfg(pairs: &[(&str, &str)]) -> Config {
        let m: HashMap<String, String> = pairs
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect();
        Config::from_lookup(|k| m.get(k).cloned())
    }

    #[test]
    fn defaults() {
        let c = cfg(&[]);
        assert_eq!(c.socket_path, PathBuf::from(DEFAULT_SOCKET));
        assert_eq!(c.http_socket_path, PathBuf::from(DEFAULT_HTTP_SOCKET));
        assert!(c.transcoding_enabled);
        assert_eq!(c.ready_fd, None);
        assert_eq!(c.media_dir, PathBuf::from(DEFAULT_MEDIA_DIR));
        assert_eq!(c.ffprobe, PathBuf::from(DEFAULT_FFPROBE));
    }

    #[test]
    fn transcoding_can_be_disabled() {
        for v in ["0", "false", "OFF", "no"] {
            assert!(
                !cfg(&[("LARTHECA_TRANSCODING", v)]).transcoding_enabled,
                "{v}"
            );
        }
    }

    #[test]
    fn ready_fd_is_parsed() {
        assert_eq!(cfg(&[("LARTHECA_READY_FD", "3")]).ready_fd, Some(3));
    }
}
