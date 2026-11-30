use std::process::Stdio;

use tonic::{Request, Response, Status};

use crate::config::Config;
use crate::pb::{
    HealthRequest, HealthResponse, ProbeRequest, ProbeResponse, StartSessionRequest,
    StartSessionResponse, StopSessionRequest, StopSessionResponse,
    engine_service_server::EngineService,
};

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

    async fn probe(&self, _req: Request<ProbeRequest>) -> Result<Response<ProbeResponse>, Status> {
        Err(Status::unimplemented("probe: not implemented yet"))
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
