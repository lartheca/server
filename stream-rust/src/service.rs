use std::process::Stdio;

use tonic::{Request, Response, Status};

use crate::config::Config;
use crate::media_path::{self, PathError};
use crate::pb::{
    HealthRequest, HealthResponse, ProbeRequest, ProbeResponse, StartSessionRequest,
    StartSessionResponse, StopSessionRequest, StopSessionResponse,
    engine_service_server::EngineService,
};
use crate::probe::{self, ProbeError};

pub struct Engine {
    cfg: Config,
}

impl Engine {
    pub fn new(cfg: Config) -> Self {
        Self { cfg }
    }
}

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
        _req: Request<StartSessionRequest>,
    ) -> Result<Response<StartSessionResponse>, Status> {
        Err(Status::unimplemented("start_session: not implemented yet"))
    }

    async fn stop_session(
        &self,
        _req: Request<StopSessionRequest>,
    ) -> Result<Response<StopSessionResponse>, Status> {
        Err(Status::unimplemented("stop_session: not implemented yet"))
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
        let mut cfg = Config::from_lookup(|_| None);
        cfg.media_dir = media_dir;
        Engine::new(cfg)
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
