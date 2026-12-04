use std::process::Stdio;

use tonic::{Request, Response, Status};

use crate::config::Config;
use crate::media_path::{self, PathError};
use crate::pb::PlaybackMode;
use crate::pb::{
    HealthRequest, HealthResponse, ProbeRequest, ProbeResponse, StartSessionRequest,
    StartSessionResponse, StopSessionRequest, StopSessionResponse,
    engine_service_server::EngineService,
};
use crate::probe::{self, ProbeError};
use crate::sessions::{Mode, Sessions};

pub struct Engine {
    cfg: Config,
    sessions: Sessions,
}

impl Engine {
    pub fn new(cfg: Config, sessions: Sessions) -> Self {
        Self { cfg, sessions }
    }
}

/// Tokens are opaque to the engine, but must look like something server-go
/// generated: long enough to be unguessable, short enough to fit a URL.
const MIN_TOKEN_LEN: usize = 32;
const MAX_TOKEN_LEN: usize = 512;

async fn ffmpeg_available() -> bool {
    tokio::process::Command::new("ffmpeg")
        .arg("-version")
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
        .await
        .map(|s| s.success())
        .unwrap_or(false)
}

#[tonic::async_trait]
impl EngineService for Engine {
    async fn health(
        &self,
        _req: Request<HealthRequest>,
    ) -> Result<Response<HealthResponse>, Status> {
        Ok(Response::new(HealthResponse {
            version: env!("CARGO_PKG_VERSION").to_string(),
            ffmpeg_available: ffmpeg_available().await,
            transcoding_enabled: self.cfg.transcoding_enabled,
            // Hardware detection lands with the transcoding pipeline.
            hardware_accels: Vec::new(),
        }))
    }

    async fn probe(&self, req: Request<ProbeRequest>) -> Result<Response<ProbeResponse>, Status> {
        let path = media_path::resolve(&self.cfg.media_dir, &req.get_ref().path)
            .await
            .map_err(path_status)?;
        let resp = probe::probe(&self.cfg.ffprobe, &path).await.map_err(|e| {
            tracing::warn!(path = %path.display(), error = %e, "probe failed");
            probe_status(e)
        })?;
        Ok(Response::new(resp))
    }

    async fn start_session(
        &self,
        req: Request<StartSessionRequest>,
    ) -> Result<Response<StartSessionResponse>, Status> {
        let req = req.into_inner();
        let token_len = req.streaming_token.len();
        if !(MIN_TOKEN_LEN..=MAX_TOKEN_LEN).contains(&token_len)
            || !req.streaming_token.bytes().all(|b| b.is_ascii_graphic())
        {
            return Err(Status::invalid_argument(
                "streaming_token must be 32 to 512 printable ASCII characters",
            ));
        }
        let mode = match PlaybackMode::try_from(req.mode) {
            Ok(PlaybackMode::DirectPlay) => Mode::DirectPlay,
            Ok(PlaybackMode::HlsTranscode) => {
                if !self.cfg.transcoding_enabled {
                    return Err(Status::failed_precondition(
                        "transcoding is disabled on this server",
                    ));
                }
                return Err(Status::unimplemented(
                    "HLS transcoding: not implemented yet",
                ));
            }
            _ => return Err(Status::invalid_argument("mode must be set")),
        };

        let path = media_path::resolve(&self.cfg.media_dir, &req.path)
            .await
            .map_err(path_status)?;
        let id = self.sessions.open(req.streaming_token, path, mode).await;
        tracing::info!(session = %id, ?mode, "playback session opened");
        Ok(Response::new(StartSessionResponse {
            playback_path: format!("/stream/{id}/file"),
            session_id: id,
        }))
    }

    async fn stop_session(
        &self,
        req: Request<StopSessionRequest>,
    ) -> Result<Response<StopSessionResponse>, Status> {
        let id = req.into_inner().session_id;
        if !self.sessions.close(&id).await {
            return Err(Status::not_found("no such session"));
        }
        tracing::info!(session = %id, "playback session closed");
        Ok(Response::new(StopSessionResponse {}))
    }
}

fn path_status(e: PathError) -> Status {
    match e {
        PathError::NotAbsolute | PathError::NotAFile => Status::invalid_argument(e.to_string()),
        PathError::OutsideRoot => Status::permission_denied(e.to_string()),
        PathError::NotFound => Status::not_found(e.to_string()),
        PathError::Root(_) | PathError::Io(_) => Status::unavailable(e.to_string()),
    }
}

fn probe_status(e: ProbeError) -> Status {
    match e {
        ProbeError::Failed(_) => Status::failed_precondition(e.to_string()),
        ProbeError::Timeout => Status::deadline_exceeded(e.to_string()),
        ProbeError::Spawn(_) | ProbeError::Parse(_) => Status::internal(e.to_string()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;
    use tonic::Code;

    fn engine(media_dir: PathBuf) -> Engine {
        let mut cfg = Config::from_lookup(|_| None).unwrap();
        cfg.media_dir = media_dir;
        Engine::new(cfg, Sessions::new())
    }

    const TOKEN: &str = "0123456789abcdef0123456789abcdef";

    fn start(path: String, mode: PlaybackMode, token: &str) -> Request<StartSessionRequest> {
        Request::new(StartSessionRequest {
            streaming_token: token.into(),
            path,
            mode: mode as i32,
            ..Default::default()
        })
    }

    #[tokio::test]
    async fn session_lifecycle() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("film.mkv");
        std::fs::write(&file, b"data").unwrap();
        let e = engine(dir.path().to_path_buf());

        let resp = e
            .start_session(start(
                file.display().to_string(),
                PlaybackMode::DirectPlay,
                TOKEN,
            ))
            .await
            .unwrap()
            .into_inner();
        assert_eq!(
            resp.playback_path,
            format!("/stream/{}/file", resp.session_id)
        );
        assert!(
            e.sessions
                .authorize(&resp.session_id, TOKEN)
                .await
                .is_some()
        );

        let stop = |id: String| Request::new(StopSessionRequest { session_id: id });
        e.stop_session(stop(resp.session_id.clone())).await.unwrap();
        assert_eq!(
            e.stop_session(stop(resp.session_id))
                .await
                .unwrap_err()
                .code(),
            Code::NotFound
        );
    }

    #[tokio::test]
    async fn start_session_rejections() {
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("film.mkv");
        std::fs::write(&file, b"data").unwrap();
        let f = file.display().to_string();
        let e = engine(dir.path().to_path_buf());

        let cases = [
            (
                start(f.clone(), PlaybackMode::DirectPlay, "short"),
                Code::InvalidArgument,
            ),
            (
                start(f.clone(), PlaybackMode::Unspecified, TOKEN),
                Code::InvalidArgument,
            ),
            (
                start(f.clone(), PlaybackMode::HlsTranscode, TOKEN),
                Code::Unimplemented,
            ),
            (
                start("/etc/passwd".into(), PlaybackMode::DirectPlay, TOKEN),
                Code::PermissionDenied,
            ),
        ];
        for (req, code) in cases {
            assert_eq!(e.start_session(req).await.unwrap_err().code(), code);
        }
        assert_eq!(e.sessions.len().await, 0, "no session leaked");

        let mut cfg = Config::from_lookup(|_| None).unwrap();
        cfg.media_dir = dir.path().to_path_buf();
        cfg.transcoding_enabled = false;
        let off = Engine::new(cfg, Sessions::new());
        assert_eq!(
            off.start_session(start(f, PlaybackMode::HlsTranscode, TOKEN))
                .await
                .unwrap_err()
                .code(),
            Code::FailedPrecondition
        );
    }

    #[tokio::test]
    async fn probe_maps_path_errors_to_grpc_codes() {
        let dir = tempfile::tempdir().unwrap();
        let e = engine(dir.path().to_path_buf());
        let cases = [
            ("relative.mkv".to_string(), Code::InvalidArgument),
            ("/etc/passwd".to_string(), Code::PermissionDenied),
            (
                format!("{}/missing.mkv", dir.path().display()),
                Code::NotFound,
            ),
        ];
        for (path, code) in cases {
            let err = e
                .probe(Request::new(ProbeRequest { path: path.clone() }))
                .await
                .unwrap_err();
            assert_eq!(err.code(), code, "{path}");
        }
    }
}
