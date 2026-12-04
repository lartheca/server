use std::fmt;
use std::path::PathBuf;

pub const DEFAULT_SOCKET: &str = "/run/lartheca/engine.sock";
pub const DEFAULT_HTTP_SOCKET: &str = "/run/lartheca/stream.sock";
pub const DEFAULT_API_SOCKET: &str = "/run/lartheca/api.sock";
pub const DEFAULT_CONFIG_DIR: &str = "/config";
pub const DEFAULT_MEDIA_DIR: &str = "/media";
pub const DEFAULT_FFPROBE: &str = "ffprobe";
pub const DEFAULT_IROH_PORT: u16 = 7700;

const RELAYS_VAR: &str = "LARTHECA_IROH_RELAYS";
const IROH_PORT_VAR: &str = "LARTHECA_IROH_PORT";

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
    /// Unix socket of server-go's API, where iroh requests other than
    /// `/stream/…` are forwarded.
    #[cfg_attr(
        not(test),
        expect(dead_code, reason = "used by the iroh endpoint, next change")
    )]
    pub api_socket_path: PathBuf,
    /// Persistent configuration folder; holds the iroh secret key.
    #[cfg_attr(
        not(test),
        expect(dead_code, reason = "used by the iroh endpoint, next change")
    )]
    pub config_dir: PathBuf,
    /// UDP port of the iroh endpoint.
    #[cfg_attr(
        not(test),
        expect(dead_code, reason = "used by the iroh endpoint, next change")
    )]
    pub iroh_port: u16,
    /// Relay servers used by the iroh endpoint.
    #[cfg_attr(
        not(test),
        expect(dead_code, reason = "used by the iroh endpoint, next change")
    )]
    pub relays: RelaySetting,
}

/// `LARTHECA_IROH_RELAYS`: which relay servers (and address discovery) iroh uses.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum RelaySetting {
    /// Empty or `n0`: n0's public relays and n0 DNS discovery.
    N0,
    /// `off`: no relays and no n0 discovery; direct connections only.
    Off,
    /// A comma-separated list of `https://` relay URLs; no n0 discovery.
    Custom(Vec<iroh::RelayUrl>),
}

impl RelaySetting {
    pub fn parse(s: &str) -> Result<Self, ConfigError> {
        let s = s.trim();
        if s.is_empty() || s.eq_ignore_ascii_case("n0") {
            return Ok(Self::N0);
        }
        if s.eq_ignore_ascii_case("off") {
            return Ok(Self::Off);
        }
        let invalid = |n: usize| {
            ConfigError::new(
                RELAYS_VAR,
                format!(
                    "relay {n} is not an https:// URL with a host \
                     (expected empty, \"n0\", \"off\" or a comma-separated list of https:// URLs)"
                ),
            )
        };
        let mut urls = Vec::new();
        for (i, item) in s.split(',').enumerate() {
            let item = item.trim();
            // Checked before iroh parses the URL: its parser logs the full URL,
            // so credentials must never reach it.
            let Some(rest) = item.strip_prefix("https://") else {
                return Err(invalid(i + 1));
            };
            let authority = rest.split(['/', '?', '#']).next().unwrap_or_default();
            if authority.contains('@') {
                return Err(ConfigError::new(
                    RELAYS_VAR,
                    format!("relay {} must not contain credentials", i + 1),
                ));
            }
            let url: iroh::RelayUrl = item.parse().map_err(|_| invalid(i + 1))?;
            if url.scheme() != "https" || url.host_str().is_none_or(str::is_empty) {
                return Err(invalid(i + 1));
            }
            urls.push(url);
        }
        Ok(Self::Custom(urls))
    }
}

/// An invalid setting. Names the variable but never repeats its value, which
/// may hold credentials (a relay URL with userinfo, for instance).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigError {
    var: &'static str,
    reason: String,
}

impl ConfigError {
    fn new(var: &'static str, reason: impl Into<String>) -> Self {
        Self {
            var,
            reason: reason.into(),
        }
    }
}

impl fmt::Display for ConfigError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "invalid {}: {}", self.var, self.reason)
    }
}

impl std::error::Error for ConfigError {}

impl Config {
    pub fn from_env() -> Result<Self, ConfigError> {
        Self::from_lookup(|k| std::env::var(k).ok())
    }

    pub fn from_lookup(get: impl Fn(&str) -> Option<String>) -> Result<Self, ConfigError> {
        let path = |k: &str, default: &str| {
            get(k)
                .map(PathBuf::from)
                .unwrap_or_else(|| PathBuf::from(default))
        };
        let iroh_port = match get(IROH_PORT_VAR) {
            None => DEFAULT_IROH_PORT,
            Some(v) => match v.trim().parse::<u16>() {
                Ok(p) if p != 0 => p,
                _ => {
                    return Err(ConfigError::new(
                        IROH_PORT_VAR,
                        "expected a UDP port number from 1 to 65535",
                    ));
                }
            },
        };
        let relays = match get(RELAYS_VAR) {
            None => RelaySetting::N0,
            Some(v) => RelaySetting::parse(&v)?,
        };
        Ok(Self {
            socket_path: path("LARTHECA_ENGINE_SOCKET", DEFAULT_SOCKET),
            http_socket_path: path("LARTHECA_ENGINE_HTTP_SOCKET", DEFAULT_HTTP_SOCKET),
            transcoding_enabled: get("LARTHECA_TRANSCODING")
                .map(|v| {
                    !matches!(
                        v.to_ascii_lowercase().as_str(),
                        "0" | "false" | "off" | "no"
                    )
                })
                .unwrap_or(true),
            ready_fd: get("LARTHECA_READY_FD").and_then(|v| v.parse().ok()),
            media_dir: path("LARTHECA_MEDIA_DIR", DEFAULT_MEDIA_DIR),
            ffprobe: path("LARTHECA_FFPROBE", DEFAULT_FFPROBE),
            api_socket_path: path("LARTHECA_API_SOCKET", DEFAULT_API_SOCKET),
            config_dir: path("LARTHECA_CONFIG_DIR", DEFAULT_CONFIG_DIR),
            iroh_port,
            relays,
        })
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
        Config::from_lookup(|k| m.get(k).cloned()).expect("valid config")
    }

    fn cfg_err(pairs: &[(&str, &str)]) -> ConfigError {
        let m: HashMap<String, String> = pairs
            .iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect();
        Config::from_lookup(|k| m.get(k).cloned()).expect_err("invalid config")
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
        assert_eq!(c.api_socket_path, PathBuf::from("/run/lartheca/api.sock"));
        assert_eq!(c.config_dir, PathBuf::from("/config"));
        assert_eq!(c.iroh_port, 7700);
        assert_eq!(c.relays, RelaySetting::N0);
    }

    #[test]
    fn settings_are_read() {
        let c = cfg(&[
            ("LARTHECA_API_SOCKET", "/tmp/api.sock"),
            ("LARTHECA_CONFIG_DIR", "/data/config"),
            ("LARTHECA_IROH_PORT", "7801"),
            ("LARTHECA_IROH_RELAYS", "off"),
        ]);
        assert_eq!(c.api_socket_path, PathBuf::from("/tmp/api.sock"));
        assert_eq!(c.config_dir, PathBuf::from("/data/config"));
        assert_eq!(c.iroh_port, 7801);
        assert_eq!(c.relays, RelaySetting::Off);
    }

    #[test]
    fn relays_setting() {
        assert_eq!(RelaySetting::parse("").unwrap(), RelaySetting::N0);
        assert_eq!(RelaySetting::parse("n0").unwrap(), RelaySetting::N0);
        assert_eq!(RelaySetting::parse("off").unwrap(), RelaySetting::Off);
        assert_eq!(RelaySetting::parse("OFF").unwrap(), RelaySetting::Off);

        let RelaySetting::Custom(one) = RelaySetting::parse("https://relay.example.org").unwrap()
        else {
            panic!("expected Custom");
        };
        assert_eq!(one.len(), 1);
        assert_eq!(one[0].host_str(), Some("relay.example.org"));

        let RelaySetting::Custom(two) =
            RelaySetting::parse("https://a.example, https://b.example").unwrap()
        else {
            panic!("expected Custom");
        };
        assert_eq!(two.len(), 2);
        assert_eq!(two[1].host_str(), Some("b.example"));

        for bad in ["http://relay.example", "relay.example", "https://"] {
            let err = RelaySetting::parse(bad).expect_err(bad);
            assert!(
                err.to_string().contains("LARTHECA_IROH_RELAYS"),
                "{bad}: {err}"
            );
        }
        let err = cfg_err(&[("LARTHECA_IROH_RELAYS", "relay.example")]);
        assert!(err.to_string().contains("LARTHECA_IROH_RELAYS"), "{err}");
    }

    #[test]
    fn iroh_port_rejects_garbage() {
        for bad in ["0", "70000", "x"] {
            let err = cfg_err(&[("LARTHECA_IROH_PORT", bad)]);
            assert!(
                err.to_string().contains("LARTHECA_IROH_PORT"),
                "{bad}: {err}"
            );
        }
    }

    #[test]
    fn error_does_not_echo_the_value() {
        let secret = "https://user:hunter2@relay.example";
        let err = cfg_err(&[("LARTHECA_IROH_RELAYS", secret)]);
        let msg = err.to_string();
        assert!(msg.contains("LARTHECA_IROH_RELAYS"), "{msg}");
        assert!(!msg.contains("hunter2") && !msg.contains("user:"), "{msg}");
    }

    #[test]
    fn relays_reject_credentials() {
        for bad in [
            "https://user:pw@relay.example",
            "https://user@relay.example",
            "https://user:pw@relay.example/x",
            "https://ok.example, https://user:pw@relay.example",
        ] {
            let err = RelaySetting::parse(bad).expect_err(bad);
            let msg = err.to_string();
            assert!(msg.contains("LARTHECA_IROH_RELAYS"), "{bad}: {msg}");
            assert!(!msg.contains("pw") && !msg.contains("user"), "{bad}: {msg}");
        }
        // An '@' after the authority is part of the path, not credentials.
        assert!(matches!(
            RelaySetting::parse("https://relay.example/a@b"),
            Ok(RelaySetting::Custom(_))
        ));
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
