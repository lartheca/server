//! Media byte server.
//!
//! The iroh gateway serves this [`router`] to iroh clients. Every request
//! carries the session's streaming token, as `?token=` (what video players
//! can send) or `Authorization: Bearer`.
//!
//! Routes:
//!   GET|HEAD /stream/{session}/file   Direct Play, with HTTP Range support

use std::io::SeekFrom;
use std::path::PathBuf;

use axum::Router;
use axum::body::Body;
use axum::extract::{Path, Query, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::get;
use serde::Deserialize;
use tokio::io::{AsyncReadExt, AsyncSeekExt};
use tokio_util::io::ReaderStream;

use crate::media_path::{self, PathError};
use crate::range::{self, RangeResult};
use crate::sessions::{Mode, Sessions};

#[derive(Clone)]
struct Media {
    sessions: Sessions,
    root: PathBuf,
}

pub fn router(sessions: Sessions, media_root: PathBuf) -> Router {
    Router::new()
        .route("/stream/{session}/file", get(direct_play).head(direct_play))
        .route("/stream/{session}/{asset}", get(hls_asset).head(hls_asset))
        .with_state(Media {
            sessions,
            root: media_root,
        })
}

#[derive(Deserialize)]
struct TokenQuery {
    token: Option<String>,
}

fn token_from(headers: &HeaderMap, q: TokenQuery) -> Option<String> {
    if let Some(t) = q.token {
        return Some(t);
    }
    headers
        .get(header::AUTHORIZATION)?
        .to_str()
        .ok()?
        .strip_prefix("Bearer ")
        .map(str::to_owned)
}

async fn direct_play(
    State(media): State<Media>,
    Path(session): Path<String>,
    Query(q): Query<TokenQuery>,
    method: Method,
    headers: HeaderMap,
) -> Response {
    let Some(token) = token_from(&headers, q) else {
        return StatusCode::UNAUTHORIZED.into_response();
    };
    // Unknown session and wrong token are both 404: no session probing.
    let Some(grant) = media.sessions.authorize(&session, &token).await else {
        return StatusCode::NOT_FOUND.into_response();
    };
    if grant.mode != Mode::DirectPlay {
        return StatusCode::NOT_FOUND.into_response();
    }

    // The path was validated when the session opened; the file or one of its
    // folders may have been replaced by a symlink since.
    match grant.path.to_str() {
        Some(p) => match media_path::resolve(&media.root, p).await {
            Ok(resolved) if resolved == grant.path => {}
            Err(e @ (PathError::Root(_) | PathError::Io(_))) => {
                tracing::error!(path = %grant.path.display(), error = %e, "path check failed");
                return StatusCode::INTERNAL_SERVER_ERROR.into_response();
            }
            _ => return StatusCode::GONE.into_response(),
        },
        None => return StatusCode::GONE.into_response(),
    }

    let mut file = match tokio::fs::File::open(&grant.path).await {
        Ok(f) => f,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
            return StatusCode::GONE.into_response();
        }
        Err(e) => {
            tracing::error!(path = %grant.path.display(), error = %e, "open failed");
            return StatusCode::INTERNAL_SERVER_ERROR.into_response();
        }
    };
    let len = match file.metadata().await {
        Ok(m) => m.len(),
        Err(_) => return StatusCode::INTERNAL_SERVER_ERROR.into_response(),
    };

    let range_header = headers.get(header::RANGE).and_then(|v| v.to_str().ok());
    let (status, start, count) = match range::parse(range_header, len) {
        RangeResult::Full => (StatusCode::OK, 0, len),
        RangeResult::Partial(r) => (StatusCode::PARTIAL_CONTENT, r.start, r.len()),
        RangeResult::Unsatisfiable => {
            return Response::builder()
                .status(StatusCode::RANGE_NOT_SATISFIABLE)
                .header(header::CONTENT_RANGE, format!("bytes */{len}"))
                .body(Body::empty())
                .unwrap();
        }
    };

    let mut resp = Response::builder()
        .status(status)
        .header(header::ACCEPT_RANGES, "bytes")
        .header(header::CONTENT_LENGTH, count)
        .header(header::CONTENT_TYPE, content_type(&grant.path))
        .header(
            header::CACHE_CONTROL,
            HeaderValue::from_static("private, no-store"),
        );
    if status == StatusCode::PARTIAL_CONTENT {
        resp = resp.header(
            header::CONTENT_RANGE,
            format!("bytes {start}-{}/{len}", start + count - 1),
        );
    }

    if method == Method::HEAD {
        return resp.body(Body::empty()).unwrap();
    }
    if start > 0 && file.seek(SeekFrom::Start(start)).await.is_err() {
        return StatusCode::INTERNAL_SERVER_ERROR.into_response();
    }
    let body = Body::from_stream(ReaderStream::new(file.take(count)));
    resp.body(body).unwrap()
}

async fn hls_asset(
    State(media): State<Media>,
    Path((session, asset)): Path<(String, String)>,
    Query(q): Query<TokenQuery>,
    method: Method,
    headers: HeaderMap,
) -> Response {
    if !crate::transcode::valid_hls_asset(&asset) {
        return StatusCode::NOT_FOUND.into_response();
    }
    let Some(token) = token_from(&headers, q) else {
        return StatusCode::UNAUTHORIZED.into_response();
    };
    let Some(grant) = media.sessions.authorize(&session, &token).await else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let Some(job) = grant.hls else {
        return StatusCode::NOT_FOUND.into_response();
    };
    if grant.mode != Mode::Hls {
        return StatusCode::NOT_FOUND.into_response();
    }
    // A hardware attempt may be replaced before publication. Keep every
    // asset private until a playlist has been produced by the chosen encoder.
    if job.is_ended() {
        return Response::builder()
            .status(StatusCode::GONE)
            .header(header::CACHE_CONTROL, "no-store")
            .body(Body::empty())
            .unwrap();
    }
    if !job.is_ready() {
        return Response::builder()
            .status(StatusCode::SERVICE_UNAVAILABLE)
            .header(header::RETRY_AFTER, "2")
            .header(header::CACHE_CONTROL, "no-store")
            .body(Body::empty())
            .unwrap();
    }
    let path = job.dir.join(&asset);
    if asset == "subtitles.vtt" && !path.is_file() {
        return StatusCode::NOT_FOUND.into_response();
    }
    let meta = match tokio::fs::symlink_metadata(&path).await {
        Ok(meta) if meta.is_file() => meta,
        _ => return Response::builder()
            .status(StatusCode::SERVICE_UNAVAILABLE)
            .header(header::RETRY_AFTER, "2")
            .header(header::CACHE_CONTROL, "no-store")
            .body(Body::empty()).unwrap(),
    };
    if asset == "index.m3u8" || crate::transcode::variant_playlist(&asset) {
        if meta.len() > 1024 * 1024 {
            return StatusCode::INTERNAL_SERVER_ERROR.into_response();
        }
        let Ok(raw) = tokio::fs::read_to_string(path).await else {
            return StatusCode::SERVICE_UNAVAILABLE.into_response();
        };
        if !token.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_') {
            return StatusCode::NOT_FOUND.into_response();
        }
        let mut playlist = String::new();
        for line in raw.lines() {
            if let Some(init) = allowed_init_map(&asset, line) {
                playlist.push_str("#EXT-X-MAP:URI=\"");
                playlist.push_str(init);
                playlist.push_str("?token=");
                playlist.push_str(&token);
                playlist.push('"');
            } else if line.starts_with("#EXT-X-MAP:") || line.starts_with("#EXT-X-KEY:") {
                return StatusCode::INTERNAL_SERVER_ERROR.into_response();
            } else if line.starts_with('#') || line.is_empty() {
                playlist.push_str(line);
            } else if crate::transcode::valid_segment(line) || (asset == "index.m3u8" && crate::transcode::variant_playlist(line)) {
                playlist.push_str(line);
                playlist.push_str("?token=");
                playlist.push_str(&token);
            } else {
                return StatusCode::INTERNAL_SERVER_ERROR.into_response();
            }
            playlist.push('\n');
        }
        return Response::builder()
            .header(header::CONTENT_TYPE, "application/vnd.apple.mpegurl")
            .header(header::CACHE_CONTROL, "private, no-store")
            .header(header::CONTENT_LENGTH, playlist.len())
            .body(if method == Method::HEAD { Body::empty() } else { Body::from(playlist) })
            .unwrap();
    }
    if meta.len() > 32 * 1024 * 1024 {
        return StatusCode::INTERNAL_SERVER_ERROR.into_response();
    }
    let Ok(file) = tokio::fs::File::open(path).await else {
        return StatusCode::SERVICE_UNAVAILABLE.into_response();
    };
    Response::builder()
        .header(header::CONTENT_TYPE, if asset == "subtitles.vtt" { "text/vtt; charset=utf-8" } else if asset.ends_with(".ts") { "video/mp2t" } else { "video/mp4" })
        .header(header::CACHE_CONTROL, "private, no-store")
        .header(header::CONTENT_LENGTH, meta.len())
        .body(if method == Method::HEAD { Body::empty() } else { Body::from_stream(ReaderStream::new(file)) })
        .unwrap()
}

fn allowed_init_map(asset: &str, line: &str) -> Option<&'static str> {
    match (asset, line) {
        ("index.m3u8", "#EXT-X-MAP:URI=\"init.mp4\"") => Some("init.mp4"),
        ("low.m3u8", "#EXT-X-MAP:URI=\"low-init.mp4\"") => Some("low-init.mp4"),
        ("high.m3u8", "#EXT-X-MAP:URI=\"high-init.mp4\"") => Some("high-init.mp4"),
        _ => None,
    }
}

fn content_type(path: &std::path::Path) -> &'static str {
    match path
        .extension()
        .and_then(|e| e.to_str())
        .map(str::to_ascii_lowercase)
        .as_deref()
    {
        Some("mkv") => "video/x-matroska",
        Some("mp4" | "m4v") => "video/mp4",
        Some("webm") => "video/webm",
        Some("mov") => "video/quicktime",
        Some("avi") => "video/x-msvideo",
        Some("ts" | "m2ts") => "video/mp2t",
        Some("mpg" | "mpeg") => "video/mpeg",
        Some("ogv") => "video/ogg",
        Some("wmv") => "video/x-ms-wmv",
        Some("flv") => "video/x-flv",
        _ => "application/octet-stream",
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::http::Request;
    use http_body_util::BodyExt;
    use tower::ServiceExt;

    async fn setup() -> (tempfile::TempDir, Sessions, String) {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().canonicalize().unwrap().join("film.mkv");
        let data: Vec<u8> = (0..1000u32).map(|i| (i % 251) as u8).collect();
        std::fs::write(&path, &data).unwrap();
        let s = Sessions::new();
        let id = s.open("secret".into(), path, Mode::DirectPlay).await;
        (dir, s, id)
    }

    /// The media root of a test: the folder of its only session's file.
    async fn root_of(s: &Sessions) -> PathBuf {
        s.any_path().await.parent().unwrap().to_path_buf()
    }

    async fn call(s: &Sessions, req: Request<Body>) -> (StatusCode, HeaderMap, Vec<u8>) {
        let resp = router(s.clone(), root_of(s).await)
            .oneshot(req)
            .await
            .unwrap();
        let status = resp.status();
        let headers = resp.headers().clone();
        let body = resp
            .into_body()
            .collect()
            .await
            .unwrap()
            .to_bytes()
            .to_vec();
        (status, headers, body)
    }

    fn get(uri: &str) -> axum::http::request::Builder {
        Request::builder().uri(uri)
    }

    #[test]
    fn init_maps_are_bound_to_their_variant() {
        assert_eq!(allowed_init_map("index.m3u8", "#EXT-X-MAP:URI=\"init.mp4\""), Some("init.mp4"));
        assert_eq!(allowed_init_map("low.m3u8", "#EXT-X-MAP:URI=\"low-init.mp4\""), Some("low-init.mp4"));
        assert_eq!(allowed_init_map("high.m3u8", "#EXT-X-MAP:URI=\"high-init.mp4\""), Some("high-init.mp4"));
        assert_eq!(allowed_init_map("low.m3u8", "#EXT-X-MAP:URI=\"high-init.mp4\""), None);
        assert_eq!(allowed_init_map("low.m3u8", "#EXT-X-MAP:URI=\"../low-init.mp4\""), None);
    }

    #[tokio::test]
    async fn full_file() {
        let (_d, s, id) = setup().await;
        let (st, h, body) = call(
            &s,
            get(&format!("/stream/{id}/file?token=secret"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
        assert_eq!(st, StatusCode::OK);
        assert_eq!(body.len(), 1000);
        assert_eq!(h[header::ACCEPT_RANGES], "bytes");
        assert_eq!(h[header::CONTENT_TYPE], "video/x-matroska");
    }

    #[tokio::test]
    async fn range_request() {
        let (_d, s, id) = setup().await;
        let req = get(&format!("/stream/{id}/file"))
            .header(header::AUTHORIZATION, "Bearer secret")
            .header(header::RANGE, "bytes=500-509")
            .body(Body::empty())
            .unwrap();
        let (st, h, body) = call(&s, req).await;
        assert_eq!(st, StatusCode::PARTIAL_CONTENT);
        assert_eq!(h[header::CONTENT_RANGE], "bytes 500-509/1000");
        let want: Vec<u8> = (500..510u32).map(|i| (i % 251) as u8).collect();
        assert_eq!(body, want);
    }

    #[tokio::test]
    async fn unsatisfiable_range() {
        let (_d, s, id) = setup().await;
        let req = get(&format!("/stream/{id}/file?token=secret"))
            .header(header::RANGE, "bytes=5000-")
            .body(Body::empty())
            .unwrap();
        let (st, h, _) = call(&s, req).await;
        assert_eq!(st, StatusCode::RANGE_NOT_SATISFIABLE);
        assert_eq!(h[header::CONTENT_RANGE], "bytes */1000");
    }

    #[tokio::test]
    async fn head_has_no_body() {
        let (_d, s, id) = setup().await;
        let req = get(&format!("/stream/{id}/file?token=secret"))
            .method(Method::HEAD)
            .body(Body::empty())
            .unwrap();
        let (st, h, body) = call(&s, req).await;
        assert_eq!(st, StatusCode::OK);
        assert_eq!(h[header::CONTENT_LENGTH], "1000");
        assert!(body.is_empty());
    }

    #[tokio::test]
    async fn auth_failures() {
        let (_d, s, id) = setup().await;
        let no_token = get(&format!("/stream/{id}/file"))
            .body(Body::empty())
            .unwrap();
        assert_eq!(call(&s, no_token).await.0, StatusCode::UNAUTHORIZED);
        let bad = get(&format!("/stream/{id}/file?token=wrong"))
            .body(Body::empty())
            .unwrap();
        assert_eq!(call(&s, bad).await.0, StatusCode::NOT_FOUND);
        let unknown = get("/stream/nope/file?token=secret")
            .body(Body::empty())
            .unwrap();
        assert_eq!(call(&s, unknown).await.0, StatusCode::NOT_FOUND);
    }

    #[tokio::test]
    async fn file_swapped_for_a_symlink_is_not_served() {
        let (d, s, id) = setup().await;
        let outside = tempfile::tempdir().unwrap();
        let secret = outside.path().join("secret.txt");
        std::fs::write(&secret, b"secret").unwrap();
        std::fs::remove_file(d.path().join("film.mkv")).unwrap();
        std::os::unix::fs::symlink(&secret, d.path().join("film.mkv")).unwrap();
        let req = get(&format!("/stream/{id}/file?token=secret"))
            .body(Body::empty())
            .unwrap();
        let (st, _, body) = call(&s, req).await;
        assert_eq!(st, StatusCode::GONE);
        assert!(body.is_empty());
    }

    #[tokio::test]
    async fn deleted_file_is_gone() {
        let (d, s, id) = setup().await;
        std::fs::remove_file(d.path().join("film.mkv")).unwrap();
        let req = get(&format!("/stream/{id}/file?token=secret"))
            .body(Body::empty())
            .unwrap();
        assert_eq!(call(&s, req).await.0, StatusCode::GONE);
    }
}
