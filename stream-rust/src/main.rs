//! Lartheca media engine.
//!
//! Serves the internal `EngineService` gRPC contract over a Unix socket.
//! It owns everything that touches media bytes and makes no authorization
//! decisions (ADR-0002).

mod config;
mod media_path;
mod probe;
mod service;

use std::io::Write;

use tokio::net::UnixListener;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::transport::Server;
use tracing::info;

pub mod pb {
    tonic::include_proto!("lartheca.engine.v1");
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .init();

    let cfg = config::Config::from_env();

    if let Some(parent) = cfg.socket_path.parent() {
        tokio::fs::create_dir_all(parent).await?;
    }
    // A previous run may have left a stale socket behind.
    match tokio::fs::remove_file(&cfg.socket_path).await {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(e.into()),
    }

    let listener = UnixListener::bind(&cfg.socket_path)?;
    info!(socket = %cfg.socket_path.display(), "engine listening");
    notify_ready(cfg.ready_fd);

    let svc = service::Engine::new(cfg.clone());
    Server::builder()
        .add_service(pb::engine_service_server::EngineServiceServer::new(svc))
        .serve_with_incoming_shutdown(UnixListenerStream::new(listener), shutdown_signal())
        .await?;

    let _ = std::fs::remove_file(&cfg.socket_path);
    info!("engine stopped");
    Ok(())
}

/// Tells s6-overlay the service is ready (s6 `notification-fd` protocol).
fn notify_ready(fd: Option<i32>) {
    #[cfg(unix)]
    if let Some(fd) = fd {
        use std::os::fd::FromRawFd;
        // SAFETY: s6 opens this descriptor for us and expects exactly one
        // newline, after which it is closed (file dropped).
        let mut f = unsafe { std::fs::File::from_raw_fd(fd) };
        let _ = f.write_all(b"\n");
    }
}

async fn shutdown_signal() {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        let mut term = signal(SignalKind::terminate()).expect("SIGTERM handler");
        tokio::select! {
            _ = tokio::signal::ctrl_c() => {}
            _ = term.recv() => {}
        }
    }
    #[cfg(not(unix))]
    let _ = tokio::signal::ctrl_c().await;
    info!("shutdown requested");
}
