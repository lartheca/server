//! The engine's iroh endpoint: the server's only network entry point.
//!
//! Clients reach the engine over iroh with ALPN [`ALPN`]; the relay servers
//! and address lookup it uses follow `LARTHECA_IROH_RELAYS`.

use std::net::{Ipv4Addr, SocketAddrV4};
use std::sync::Arc;

use anyhow::Context;
use iroh::endpoint::presets;
use iroh::{Endpoint, RelayMap, RelayMode, SecretKey};

use crate::config::{Config, RelaySetting};

/// Application protocol spoken over iroh: one HTTP/1.1 exchange per
/// bidirectional stream.
pub const ALPN: &[u8] = b"lartheca/1";

/// Binds the iroh endpoint on UDP `0.0.0.0:<iroh_port>` with the persistent
/// `key` and the configured relays.
pub async fn bind(cfg: &Config, key: SecretKey) -> anyhow::Result<Endpoint> {
    let builder = match &cfg.relays {
        // n0 relays and n0 DNS address lookup.
        RelaySetting::N0 => Endpoint::builder(presets::N0),
        // No relays, no address lookup: direct connections only.
        RelaySetting::Off => Endpoint::builder(presets::Minimal).relay_mode(RelayMode::Disabled),
        // The configured relays only, no address lookup.
        RelaySetting::Custom(urls) => Endpoint::builder(presets::Minimal)
            .relay_mode(RelayMode::Custom(RelayMap::from_iter(urls.iter().cloned()))),
    };
    let addr = SocketAddrV4::new(Ipv4Addr::UNSPECIFIED, cfg.iroh_port);
    builder
        .crypto_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .secret_key(key)
        .alpns(vec![ALPN.to_vec()])
        .bind_addr(addr)
        .context("iroh bind address")?
        .bind()
        .await
        .with_context(|| format!("bind iroh endpoint on UDP {addr}"))
}

/// One-line summary of the relay and address-lookup mode, for the startup
/// log. Relay URLs never carry credentials (the configuration refuses them).
pub fn describe(cfg: &Config) -> String {
    match &cfg.relays {
        RelaySetting::N0 => "relays=n0 discovery=n0".to_string(),
        RelaySetting::Off => "relays=off discovery=off".to_string(),
        RelaySetting::Custom(urls) => {
            let list: Vec<String> = urls
                .iter()
                .map(|u| u.to_string().trim_end_matches('/').to_string())
                .collect();
            format!("relays={} discovery=off", list.join(","))
        }
    }
}

/// An endpoint that never leaves loopback: no relays, no address lookup, no
/// port mapping, bound to `127.0.0.1:0`, accepting `alpns`.
#[cfg(test)]
pub async fn test_endpoint(alpns: &[&[u8]]) -> Endpoint {
    use iroh::endpoint::PortmapperConfig;

    Endpoint::builder(presets::Minimal)
        .relay_mode(RelayMode::Disabled)
        .portmapper_config(PortmapperConfig::Disabled)
        .clear_ip_transports()
        .alpns(alpns.iter().map(|a| a.to_vec()).collect())
        .bind_addr("127.0.0.1:0")
        .unwrap()
        .bind()
        .await
        .unwrap()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::{Config, RelaySetting};

    fn cfg(relays: RelaySetting) -> Config {
        let mut cfg = Config::from_lookup(|_| None).unwrap();
        cfg.relays = relays;
        cfg
    }

    #[test]
    fn hybrid_key_exchange_is_preferred() {
        let provider = rustls::crypto::aws_lc_rs::default_provider();
        assert_eq!(
            provider.kx_groups.first().map(|group| group.name()),
            Some(rustls::NamedGroup::X25519MLKEM768)
        );
    }

    #[test]
    fn describe_relay_settings() {
        assert_eq!(describe(&cfg(RelaySetting::N0)), "relays=n0 discovery=n0");
        assert_eq!(
            describe(&cfg(RelaySetting::Off)),
            "relays=off discovery=off"
        );
        let custom = RelaySetting::parse("https://a.example").unwrap();
        assert_eq!(
            describe(&cfg(custom)),
            "relays=https://a.example discovery=off"
        );
        let two = RelaySetting::parse("https://a.example,https://b.example/").unwrap();
        assert_eq!(
            describe(&cfg(two)),
            "relays=https://a.example,https://b.example discovery=off"
        );
    }
}
