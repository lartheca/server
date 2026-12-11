//! The iroh gateway: the server's only network entry point.
//!
//! Every iroh connection on ALPN [`crate::iroh_endpoint::ALPN`] carries
//! HTTP/1.1, one exchange per bidirectional stream: the client opens a
//! stream, writes one request and reads one response; it stops the stream to
//! abandon the response (a player seeking). `/stream/…` is served here by the media router; every other path
//! is forwarded to server-go's API on its Unix socket, with the peer's iroh
//! NodeID in [`DEVICE_HEADER`]. The engine authenticates that NodeID (iroh
//! does, during the handshake) and makes no authorization decision: server-go
//! does (ADR-0002).

use std::convert::Infallible;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use axum::body::Body;
use axum::http::header::{CONTENT_TYPE, HOST, HeaderValue};
use axum::http::{Request, Response, StatusCode, Uri};
use hyper::body::Incoming;
use hyper::service::{Service as _, service_fn};
use hyper_util::rt::{TokioIo, TokioTimer};
use hyper_util::service::TowerToHyperService;
use iroh::endpoint::{RecvStream, SendStream};
use iroh::{Endpoint, EndpointId};
use tokio::net::UnixStream;
use tokio::sync::watch;
use tokio::task::JoinSet;
use tracing::{debug, info, warn};

/// Header carrying the authenticated iroh NodeID of the peer to server-go.
/// Set only by the gateway: any copy a client sends is removed.
pub const DEVICE_HEADER: &str = "x-lartheca-device";

/// Host header sent with every request forwarded to the API socket.
const API_HOST: &str = "lartheca";

/// Body of the answer when server-go's API cannot be reached.
const API_UNAVAILABLE: &str = r#"{"type":"about:blank","title":"API unavailable","status":502}"#;

/// What every stream of every connection shares.
struct Gateway {
    media: TowerToHyperService<axum::Router>,
    api_socket: PathBuf,
}

/// Accepts iroh connections on `endpoint` until `stop` turns true, then stops
/// accepting connections and streams and gives open streams `grace` to
/// finish; streams still open after it are dropped.
pub async fn serve(
    endpoint: Endpoint,
    media: axum::Router,
    api_socket: PathBuf,
    stop: watch::Receiver<bool>,
    grace: Duration,
) -> anyhow::Result<()> {
    let gateway = Arc::new(Gateway {
        media: TowerToHyperService::new(media),
        api_socket,
    });
    let mut connections = JoinSet::new();
    let mut stopping = stop.clone();
    loop {
        tokio::select! {
            () = stopped(&mut stopping) => break,
            incoming = endpoint.accept() => {
                // `None`: the endpoint was closed.
                let Some(incoming) = incoming else { break };
                connections.spawn(connection(incoming, gateway.clone(), stop.clone()));
            }
            Some(_) = connections.join_next(), if !connections.is_empty() => {}
        }
    }

    let drain = async { while connections.join_next().await.is_some() {} };
    if tokio::time::timeout(grace, drain).await.is_err() {
        info!("closing iroh streams still open");
    }
    // Dropping the set aborts what is left.
    Ok(())
}

async fn stopped(stop: &mut watch::Receiver<bool>) {
    // A closed channel means nobody can ask for a stop any more.
    if stop.wait_for(|s| *s).await.is_err() {
        std::future::pending::<()>().await;
    }
}

/// Serves the streams of one connection until the peer closes it or `stop`
/// turns true; then waits for its open streams.
async fn connection(
    incoming: iroh::endpoint::Incoming,
    gateway: Arc<Gateway>,
    mut stop: watch::Receiver<bool>,
) {
    let conn = match incoming.await {
        Ok(conn) => conn,
        Err(e) => {
            debug!(error = %e, "iroh handshake failed");
            return;
        }
    };
    let peer = conn.remote_id();
    // The authenticated NodeID, as iroh displays it: lowercase hex.
    let Ok(device) = HeaderValue::from_str(&peer.to_string()) else {
        warn!(%peer, "NodeID is not a valid header value");
        return;
    };
    debug!(%peer, "iroh connection");
    let mut streams = JoinSet::new();
    loop {
        tokio::select! {
            () = stopped(&mut stop) => break,
            accepted = conn.accept_bi() => match accepted {
                Ok((send, recv)) => {
                    streams.spawn(stream(peer, device.clone(), send, recv, gateway.clone()));
                }
                Err(e) => {
                    debug!(%peer, error = %e, "iroh connection ended");
                    break;
                }
            },
            Some(_) = streams.join_next(), if !streams.is_empty() => {}
        }
    }
    while streams.join_next().await.is_some() {}
    conn.close(0u32.into(), b"");
}

/// Serves the single HTTP/1.1 exchange of one bidirectional stream.
async fn stream(
    peer: EndpointId,
    device: HeaderValue,
    send: SendStream,
    recv: RecvStream,
    gateway: Arc<Gateway>,
) {
    let service = service_fn(move |req| {
        let gateway = gateway.clone();
        let device = device.clone();
        async move { Ok::<_, Infallible>(gateway.handle(req, device).await) }
    });
    let io = TokioIo::new(tokio::io::join(recv, send));
    let result = hyper::server::conn::http1::Builder::new()
        // One exchange per stream: the response ends the stream.
        .keep_alive(false)
        // The client finishes its side after the request; keep answering.
        .half_close(true)
        .timer(TokioTimer::new())
        .serve_connection(io, service)
        .await;
    if let Err(e) = result {
        // Usually the client stopping the stream (a seek).
        debug!(%peer, error = %e, "iroh stream ended early");
    }
}

impl Gateway {
    async fn handle(&self, mut req: Request<Incoming>, device: HeaderValue) -> Response<Body> {
        // Removes every value, whatever the case the client wrote it in.
        req.headers_mut().remove(DEVICE_HEADER);
        if req.uri().path().starts_with("/stream/") {
            if !self.authorize_media(&req, device).await {
                return Response::builder()
                    .status(StatusCode::NOT_FOUND)
                    .body(Body::empty())
                    .unwrap();
            }
            return match self.media.call(req).await {
                Ok(resp) => resp,
                Err(never) => match never {},
            };
        }
        if req.uri().path().starts_with("/internal/") {
            return Response::builder().status(StatusCode::NOT_FOUND).body(Body::empty()).unwrap();
        }
        req.headers_mut().insert(DEVICE_HEADER, device);
        match self.forward(req).await {
            Ok(resp) => resp.map(Body::new),
            Err(e) => {
                warn!(socket = %self.api_socket.display(), error = %e, "API unavailable");
                api_unavailable()
            }
        }
    }

    // Ask Go before every media request. No API response body is exposed.
    async fn authorize_media(&self, req: &Request<Incoming>, device: HeaderValue) -> bool {
        let path = req.uri().path();
        let Some((id, asset)) = path.strip_prefix("/stream/").and_then(|p| p.split_once('/')) else {
            return false;
        };
        if asset != "file" && asset != "index.m3u8" && asset != "init.mp4" && asset != "subtitles.vtt" && !crate::transcode::valid_segment(asset) {
            return false;
        }
        if id.len() != 32 || !id.bytes().all(|b| b.is_ascii_hexdigit()) {
            return false;
        }
        let mut uri = format!("/internal/playback/{id}/authorize");
        if let Some(q) = req.uri().query() {
            uri.push('?');
            uri.push_str(q);
        }
        let mut builder = Request::builder()
            .method("GET")
            .uri(uri)
            .header(HOST, API_HOST)
            .header(DEVICE_HEADER, device);
        for value in req.headers().get_all(axum::http::header::AUTHORIZATION).iter() {
            builder = builder.header(axum::http::header::AUTHORIZATION, value);
        }
        let Ok(check) = builder.body(Body::empty()) else { return false; };
        let result = tokio::time::timeout(Duration::from_secs(5), async {
            let socket = UnixStream::connect(&self.api_socket).await?;
            let (mut sender, conn) = hyper::client::conn::http1::handshake(TokioIo::new(socket)).await?;
            tokio::spawn(async move { let _ = conn.await; });
            let response = sender.send_request(check).await?;
            Ok::<bool, anyhow::Error>(response.status() == StatusCode::NO_CONTENT)
        }).await;
        matches!(result, Ok(Ok(true)))
    }

    /// Sends `req` to server-go on a fresh connection to its socket. Bodies
    /// stream both ways.
    async fn forward(&self, mut req: Request<Incoming>) -> anyhow::Result<Response<Incoming>> {
        // Origin form only: the API socket serves no other host.
        let path = req
            .uri()
            .path_and_query()
            .map_or("/", |p| p.as_str())
            .parse::<Uri>()?;
        *req.uri_mut() = path;
        // hyper's client adds no Host, and Go rejects HTTP/1.1 without one.
        // A fixed value: whatever the client sent means nothing here.
        req.headers_mut()
            .insert(HOST, HeaderValue::from_static(API_HOST));
        let socket = UnixStream::connect(&self.api_socket).await?;
        let (mut sender, conn) =
            hyper::client::conn::http1::handshake(TokioIo::new(socket)).await?;
        tokio::spawn(async move {
            if let Err(e) = conn.await {
                debug!(error = %e, "API connection ended early");
            }
        });
        Ok(sender.send_request(req).await?)
    }
}

fn api_unavailable() -> Response<Body> {
    let mut resp = Response::new(Body::from(API_UNAVAILABLE));
    *resp.status_mut() = StatusCode::BAD_GATEWAY;
    resp.headers_mut().insert(
        CONTENT_TYPE,
        HeaderValue::from_static("application/problem+json"),
    );
    resp
}
#[cfg(test)]
mod tests {
    use super::*;

    use std::path::{Path, PathBuf};
    use std::sync::{Arc, Mutex};
    use std::time::Duration;

    use anyhow::{Context, bail};
    use axum::Router;
    use axum::body::Bytes;
    use axum::extract::{Request, State};
    use axum::http::HeaderMap;
    use iroh::endpoint::Connection;
    use iroh::{Endpoint, EndpointAddr};
    use serde::{Deserialize, Serialize};
    use tokio::net::UnixListener;
    use tokio::sync::watch;
    use tokio::task::JoinHandle;

    use crate::http;
    use crate::iroh_endpoint::{ALPN, test_endpoint};
    use crate::sessions::{Mode, Sessions};

    /// Upper bound on any single step that could hang.
    const STEP: Duration = Duration::from_secs(10);

    /// What the fake API saw of one request.
    #[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
    struct Seen {
        method: String,
        path: String,
        query: Option<String>,
        devices: Vec<String>,
        hosts: Vec<String>,
        body_len: usize,
    }

    #[derive(Clone, Default)]
    struct FakeApi {
        seen: Arc<Mutex<Vec<Seen>>>,
        bodies: Arc<Mutex<Vec<Vec<u8>>>>,
    }

    async fn echo(State(api): State<FakeApi>, req: Request) -> Response<Body> {
        let (parts, body) = req.into_parts();
        let body: Bytes = axum::body::to_bytes(body, usize::MAX).await.unwrap();
        let seen = Seen {
            method: parts.method.to_string(),
            path: parts.uri.path().to_string(),
            query: parts.uri.query().map(str::to_string),
            devices: values(&parts.headers, DEVICE_HEADER),
            hosts: values(&parts.headers, HOST.as_str()),
            body_len: body.len(),
        };
        api.seen.lock().unwrap().push(seen.clone());
        api.bodies.lock().unwrap().push(body.to_vec());
        if seen.path.starts_with("/internal/playback/") {
            return Response::builder().status(StatusCode::NO_CONTENT).body(Body::empty()).unwrap();
        }
        Response::new(Body::from(serde_json::to_vec(&seen).unwrap()))
    }

    fn values(headers: &HeaderMap, name: &str) -> Vec<String> {
        headers
            .get_all(name)
            .iter()
            .map(|v| v.to_str().unwrap().to_string())
            .collect()
    }

    /// Serves the fake API on `socket` and returns what it records.
    fn fake_api(socket: &Path) -> FakeApi {
        let api = FakeApi::default();
        let listener = UnixListener::bind(socket).unwrap();
        let app = Router::new().fallback(echo).with_state(api.clone());
        tokio::spawn(async move { axum::serve(listener, app).await });
        api
    }

    /// A gateway on a loopback endpoint, its API socket path and a client
    /// connection to it.
    struct Harness {
        _dir: tempfile::TempDir,
        api_socket: PathBuf,
        media_root: PathBuf,
        server: Endpoint,
        client: Endpoint,
        stop: watch::Sender<bool>,
        task: JoinHandle<anyhow::Result<()>>,
    }

    impl Harness {
        async fn start(sessions: Sessions) -> Self {
            // Short path: macOS limits Unix socket paths to ~104 bytes.
            let dir = tempfile::Builder::new().tempdir_in("/tmp").unwrap();
            let root = dir.path().canonicalize().unwrap();
            let api_socket = root.join("api.sock");
            let server = test_endpoint(&[ALPN]).await;
            let client = test_endpoint(&[]).await;
            let (stop, stop_rx) = watch::channel(false);
            let task = tokio::spawn(serve(
                server.clone(),
                http::router(sessions, root.clone()),
                api_socket.clone(),
                stop_rx,
                Duration::from_millis(200),
            ));
            Self {
                _dir: dir,
                api_socket,
                media_root: root,
                server,
                client,
                stop,
                task,
            }
        }

        fn server_addr(&self) -> EndpointAddr {
            EndpointAddr::new(self.server.id()).with_ip_addr(self.server.bound_sockets()[0])
        }

        async fn connect(&self) -> Connection {
            tokio::time::timeout(STEP, self.client.connect(self.server_addr(), ALPN))
                .await
                .expect("connect within the time limit")
                .expect("connect")
        }

        async fn shutdown(self) {
            self.stop.send(true).unwrap();
            tokio::time::timeout(STEP, self.task)
                .await
                .expect("gateway stops within the time limit")
                .unwrap()
                .unwrap();
            self.client.close().await;
            self.server.close().await;
        }
    }

    struct Response {
        status: u16,
        headers: Vec<(String, String)>,
        body: Vec<u8>,
    }

    impl Response {
        fn header(&self, name: &str) -> Option<&str> {
            self.headers
                .iter()
                .find(|(k, _)| k.eq_ignore_ascii_case(name))
                .map(|(_, v)| v.as_str())
        }
    }

    /// Sends one HTTP/1.1 request on a new bidirectional stream, as the
    /// spike client does. With `stop_after`, reads at most that many body
    /// bytes and then stops the stream, as a player does when it seeks.
    async fn request(
        conn: &Connection,
        method: &str,
        path: &str,
        headers: &[(&str, &str)],
        body: &[u8],
        stop_after: Option<usize>,
    ) -> anyhow::Result<Response> {
        let mut head = format!("{method} {path} HTTP/1.1\r\nHost: lartheca\r\n");
        for (k, v) in headers {
            head += &format!("{k}: {v}\r\n");
        }
        request_raw(conn, head, body, stop_after).await
    }

    /// Like [`request`], with the request line and headers given verbatim
    /// (without the blank line ending them).
    async fn request_raw(
        conn: &Connection,
        head: String,
        body: &[u8],
        stop_after: Option<usize>,
    ) -> anyhow::Result<Response> {
        let exchange = async {
            let (mut send, mut recv) = conn.open_bi().await.context("open stream")?;
            let mut req = head;
            if !body.is_empty() {
                req += &format!("Content-Length: {}\r\n", body.len());
            }
            req += "\r\n";
            send.write_all(req.as_bytes()).await?;
            send.write_all(body).await?;
            send.finish()?;

            let mut head = Vec::new();
            let mut byte = [0u8; 1];
            while !head.ends_with(b"\r\n\r\n") {
                if recv.read(&mut byte).await?.unwrap_or(0) == 0 {
                    bail!("stream ended inside the response head");
                }
                head.push(byte[0]);
            }
            let head = String::from_utf8(head)?;
            let mut lines = head.split("\r\n");
            let status: u16 = lines
                .next()
                .and_then(|l| l.split(' ').nth(1))
                .and_then(|s| s.parse().ok())
                .context("bad status line")?;
            let headers = lines
                .filter_map(|l| {
                    l.split_once(':')
                        .map(|(k, v)| (k.trim().to_string(), v.trim().to_string()))
                })
                .collect();
            let mut resp = Response {
                status,
                headers,
                body: Vec::new(),
            };
            match stop_after {
                Some(limit) => {
                    let mut buf = vec![0u8; 64 * 1024];
                    while resp.body.len() < limit {
                        let Some(n) = recv.read(&mut buf).await? else {
                            break;
                        };
                        resp.body.extend_from_slice(&buf[..n]);
                    }
                    resp.body.truncate(limit);
                    recv.stop(0u32.into())?;
                }
                None => resp.body = recv.read_to_end(64 << 20).await?,
            }
            Ok(resp)
        };
        tokio::time::timeout(STEP, exchange)
            .await
            .context("exchange within the time limit")?
    }

    fn pattern(len: usize) -> Vec<u8> {
        (0..len).map(|i| (i % 251) as u8).collect()
    }

    #[tokio::test]
    async fn forwards_with_authenticated_device_only() {
        let h = Harness::start(Sessions::new()).await;
        let api = fake_api(&h.api_socket);
        let conn = h.connect().await;

        let resp = request(
            &conn,
            "GET",
            "/api/v1/echo?x=1",
            &[
                ("X-Lartheca-Device", "forged"),
                ("x-lartheca-device", "forged2"),
            ],
            b"",
            None,
        )
        .await
        .unwrap();
        assert_eq!(resp.status, 200);

        let id = h.client.id().to_string();
        assert_eq!(id.len(), 64);
        assert!(id.chars().all(|c| matches!(c, '0'..='9' | 'a'..='f')));
        let seen: Seen = serde_json::from_slice(&resp.body).unwrap();
        let want = Seen {
            method: "GET".into(),
            path: "/api/v1/echo".into(),
            query: Some("x=1".into()),
            devices: vec![id],
            hosts: vec!["lartheca".into()],
            body_len: 0,
        };
        assert_eq!(seen, want);
        assert_eq!(api.seen.lock().unwrap().as_slice(), &[want]);
        h.shutdown().await;
    }

    #[tokio::test]
    async fn forwards_with_fixed_host() {
        let h = Harness::start(Sessions::new()).await;
        let api = fake_api(&h.api_socket);
        let conn = h.connect().await;

        let other = request_raw(
            &conn,
            "GET /api/v1/echo HTTP/1.1\r\nHost: evil.example\r\n".into(),
            b"",
            None,
        )
        .await
        .unwrap();
        assert_eq!(other.status, 200);
        let none = request_raw(&conn, "GET /api/v1/echo HTTP/1.1\r\n".into(), b"", None)
            .await
            .unwrap();
        assert_eq!(none.status, 200);

        let hosts: Vec<_> = api
            .seen
            .lock()
            .unwrap()
            .iter()
            .map(|s| s.hosts.clone())
            .collect();
        assert_eq!(hosts, vec![vec!["lartheca".to_string()]; 2]);
        h.shutdown().await;
    }

    #[tokio::test]
    async fn forwards_request_bodies() {
        let h = Harness::start(Sessions::new()).await;
        let api = fake_api(&h.api_socket);
        let conn = h.connect().await;

        let body = pattern(100 * 1024);
        let resp = request(&conn, "POST", "/api/v1/echo", &[], &body, None)
            .await
            .unwrap();
        assert_eq!(resp.status, 200);
        assert_eq!(api.bodies.lock().unwrap().as_slice(), &[body]);
        assert_eq!(api.seen.lock().unwrap()[0].method, "POST");
        h.shutdown().await;
    }

    #[tokio::test]
    async fn api_socket_down_answers_502() {
        let h = Harness::start(Sessions::new()).await;
        let conn = h.connect().await;

        for _ in 0..2 {
            let resp = request(&conn, "GET", "/api/v1/me", &[], b"", None)
                .await
                .unwrap();
            assert_eq!(resp.status, 502);
            assert_eq!(
                resp.header("content-type"),
                Some("application/problem+json")
            );
            let problem: serde_json::Value = serde_json::from_slice(&resp.body).unwrap();
            assert_eq!(
                problem,
                serde_json::json!({"type":"about:blank","title":"API unavailable","status":502})
            );
        }
        h.shutdown().await;
    }

    #[tokio::test]
    async fn stream_paths_are_served_locally() {
        let sessions = Sessions::new();
        let h = Harness::start(sessions.clone()).await;
        let api = fake_api(&h.api_socket);
        let data = pattern(4096);
        let file = h.media_root.join("film.mkv");
        std::fs::write(&file, &data).unwrap();
        let id = sessions.open("tok".into(), file, Mode::DirectPlay).await;
        let conn = h.connect().await;

        let resp = request(
            &conn,
            "GET",
            &format!("/stream/{id}/file?token=tok"),
            &[("Range", "bytes=0-1023")],
            b"",
            None,
        )
        .await
        .unwrap();
        assert_eq!(resp.status, 206);
        assert_eq!(resp.body, &data[..1024]);
        let seen = api.seen.lock().unwrap().clone();
        assert_eq!(seen.len(), 1);
        assert_eq!(seen[0].path, format!("/internal/playback/{id}/authorize"));
        assert_eq!(seen[0].devices, vec![h.client.id().to_string()]);
        h.shutdown().await;
    }

    #[tokio::test]
    async fn seek_stops_stream_and_next_range_answers() {
        let sessions = Sessions::new();
        let h = Harness::start(sessions.clone()).await;
        let _api = fake_api(&h.api_socket);
        let data = pattern(4 << 20);
        let file = h.media_root.join("film.mkv");
        std::fs::write(&file, &data).unwrap();
        let id = sessions.open("tok".into(), file, Mode::DirectPlay).await;
        let path = format!("/stream/{id}/file?token=tok");
        let conn = h.connect().await;

        let first = request(&conn, "GET", &path, &[], b"", Some(256 * 1024))
            .await
            .unwrap();
        assert_eq!(first.status, 200);
        assert_eq!(first.body, &data[..256 * 1024]);

        let second = request(
            &conn,
            "GET",
            &path,
            &[("Range", "bytes=3000000-3001023")],
            b"",
            None,
        )
        .await
        .unwrap();
        assert_eq!(second.status, 206);
        assert_eq!(second.body, &data[3_000_000..3_001_024]);
        h.shutdown().await;
    }

    #[tokio::test]
    async fn media_denied_without_authorization_service() {
        let sessions = Sessions::new();
        let h = Harness::start(sessions.clone()).await;
        let file = h.media_root.join("film.mkv");
        std::fs::write(&file, b"private").unwrap();
        let id = sessions.open("tok".into(), file, Mode::DirectPlay).await;
        let conn = h.connect().await;
        let response = request(&conn, "GET", &format!("/stream/{id}/file?token=tok"), &[], b"", None).await.unwrap();
        assert_eq!(response.status, 404);
        assert!(response.body.is_empty());
        h.shutdown().await;
    }

    #[tokio::test]
    async fn wrong_alpn_is_refused() {
        let h = Harness::start(Sessions::new()).await;
        let attempt = tokio::time::timeout(STEP, h.client.connect(h.server_addr(), b"other/1"))
            .await
            .expect("connection attempt ends within the time limit");
        assert!(attempt.is_err());
        h.shutdown().await;
    }

    #[tokio::test]
    async fn stalled_stream_does_not_block_shutdown() {
        let sessions = Sessions::new();
        let h = Harness::start(sessions.clone()).await;
        let _api = fake_api(&h.api_socket);
        // Larger than the stream's flow-control window: it cannot finish unread.
        let file = h.media_root.join("big.mkv");
        std::fs::write(&file, pattern(16 << 20)).unwrap();
        let id = sessions.open("tok".into(), file, Mode::DirectPlay).await;
        let conn = h.connect().await;

        // A paused player: reads the first bytes, then nothing.
        let (mut send, mut recv) = conn.open_bi().await.unwrap();
        let req = format!("GET /stream/{id}/file?token=tok HTTP/1.1\r\nHost: x\r\n\r\n");
        send.write_all(req.as_bytes()).await.unwrap();
        send.finish().unwrap();
        let mut first = [0u8; 16];
        tokio::time::timeout(STEP, recv.read_exact(&mut first))
            .await
            .unwrap()
            .unwrap();

        // The harness gives open streams 200 ms.
        h.stop.send(true).unwrap();
        tokio::time::timeout(Duration::from_secs(2), h.task)
            .await
            .expect("gateway still running 2 s after the stop request")
            .unwrap()
            .unwrap();
    }
}
