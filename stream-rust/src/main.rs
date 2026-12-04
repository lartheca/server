//! Lartheca media engine.
//!
//! Serves the internal `EngineService` gRPC contract on one Unix socket and
//! media bytes over HTTP on a second one (proxied by server-go), and runs the
//! server's iroh endpoint: the gateway serves media there and forwards the
//! API to server-go. It owns everything that touches media bytes and
//! makes no authorization decisions of its own: it only checks the streaming
//! tokens server-go issued (ADR-0002).

mod config;
mod gateway;
mod http;
mod identity;
mod iroh_endpoint;
mod media_path;
mod probe;
mod range;
mod service;
mod sessions;
mod ticket;

use std::io::Write;
use std::path::Path;
use std::time::Duration;

use tokio::net::UnixListener;
use tokio::sync::watch;
use tokio_stream::wrappers::UnixListenerStream;
use tonic::transport::Server;
use tracing::{error, info};

pub mod pb {
    tonic::include_proto!("lartheca.engine.v1");
}

/// How long open streams may continue after a shutdown request. Below the
/// container's S6_KILL_GRACETIME, so that the engine still exits by itself.
const HTTP_DRAIN: Duration = Duration::from_secs(5);

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    tracing_subscriber::fmt()
        .with_env_filter(
            tracing_subscriber::EnvFilter::try_from_default_env().unwrap_or_else(|_| "info".into()),
        )
        .init();

    let cfg = match config::Config::from_env() {
        Ok(cfg) => cfg,
        Err(e) => {
            error!("{e}");
            std::process::exit(2);
        }
    };
    let sessions = sessions::Sessions::new();

    let key = identity::load_or_create(&cfg.config_dir.join(identity::KEY_FILE))?;
    let endpoint = iroh_endpoint::bind(&cfg, key).await?;
    info!(
        node_id = %endpoint.id(),
        udp_port = cfg.iroh_port,
        mode = %iroh_endpoint::describe(&cfg),
        "iroh endpoint ready"
    );

    let grpc_listener = bind_unix(&cfg.socket_path).await?;
    let http_listener = bind_unix(&cfg.http_socket_path).await?;
    info!(
        grpc = %cfg.socket_path.display(),
        http = %cfg.http_socket_path.display(),
        "engine listening"
    );

    // One shutdown signal fanned out to every task.
    let (stop_tx, stop_rx) = watch::channel(false);
    let signal_tx = stop_tx.clone();
    tokio::spawn(async move {
        shutdown_signal().await;
        let _ = signal_tx.send(true);
    });

    let reaper = tokio::spawn(reap_idle(sessions.clone(), stop_rx.clone()));

    let http_server = tokio::spawn(http::serve(
        http_listener,
        http::router(sessions.clone(), cfg.media_dir.clone()),
        stop_rx.clone(),
        HTTP_DRAIN,
    ));

    let gateway = tokio::spawn(gateway::serve(
        endpoint.clone(),
        http::router(sessions.clone(), cfg.media_dir.clone()),
        cfg.api_socket_path.clone(),
        stop_rx.clone(),
        HTTP_DRAIN,
    ));

    notify_ready(cfg.ready_fd);

    let svc = service::Engine::new(cfg.clone(), sessions, endpoint.clone());
    let mut stop = stop_rx.clone();
    let grpc = Server::builder()
        .add_service(pb::engine_service_server::EngineServiceServer::new(svc))
        .serve_with_incoming_shutdown(UnixListenerStream::new(grpc_listener), async move {
            let _ = stop.wait_for(|s| *s).await;
        })
        .await;

    // However the gRPC server ended, stop and drain everything else and close
    // the endpoint before reporting the first error.
    let _ = stop_tx.send(true);
    let http_result = http_server.await;
    let gateway_result = gateway.await;
    reaper.abort();
    endpoint.close().await;
    let _ = std::fs::remove_file(&cfg.socket_path);
    let _ = std::fs::remove_file(&cfg.http_socket_path);
    grpc?;
    http_result??;
    gateway_result??;
    info!("engine stopped");
    Ok(())
}

async fn bind_unix(path: &Path) -> std::io::Result<UnixListener> {
    if let Some(parent) = path.parent() {
        tokio::fs::create_dir_all(parent).await?;
    }
    // A previous run may have left a stale socket behind.
    match tokio::fs::remove_file(path).await {
        Ok(()) => {}
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(e),
    }
    UnixListener::bind(path)
}

async fn reap_idle(sessions: sessions::Sessions, mut stop: watch::Receiver<bool>) {
    let mut tick = tokio::time::interval(Duration::from_secs(60));
    loop {
        tokio::select! {
            _ = tick.tick() => {
                let n = sessions.reap(sessions::IDLE_TIMEOUT).await;
                if n > 0 {
                    info!(closed = n, "idle playback sessions closed");
                }
            }
            // `changed()` rather than `wait_for()`: the latter's guard is not Send.
            _ = stop.changed() => return,
        }
    }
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
