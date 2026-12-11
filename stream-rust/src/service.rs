use std::process::Stdio;
use std::sync::Arc;
use tokio::sync::Semaphore;

use iroh::Endpoint;
use iroh_tickets::Ticket;
use tonic::{Request, Response, Status};

use crate::config::Config;
use crate::media_path::{self, PathError};
use crate::pb::PlaybackMode;
use crate::pb::{
    HealthRequest, HealthResponse, MakeTicketRequest, MakeTicketResponse, ProbeRequest,
    ProbeResponse, StartSessionRequest, StartSessionResponse, StopSessionRequest,
    StopSessionResponse, engine_service_server::EngineService,
};
use crate::probe::{self, ProbeError};
use crate::sessions::{Mode, Sessions};
use crate::ticket::{self, LarthecaTicket, TicketPurpose};

pub struct Engine {
    cfg: Config,
    sessions: Sessions,
    endpoint: Endpoint,
    transcode_slots: Arc<Semaphore>,
    hardware: Arc<tokio::sync::OnceCell<Vec<crate::hardware::Encoder>>>,
    hardware_hevc: Arc<tokio::sync::OnceCell<Vec<crate::hardware::Encoder>>>,
    apple_scale: tokio::sync::OnceCell<bool>,
}

impl Engine {
    pub fn new(cfg: Config, sessions: Sessions, endpoint: Endpoint) -> Self {
        Self {
            cfg,
            sessions,
            endpoint,
            transcode_slots: Arc::new(Semaphore::new(1)),
            hardware: Arc::new(tokio::sync::OnceCell::new()),
            hardware_hevc: Arc::new(tokio::sync::OnceCell::new()),
            apple_scale: tokio::sync::OnceCell::new(),
        }
    }

    /// Warm the same per-codec cache used by playback. Health never waits
    /// on slow GPU probes and concurrent playback shares the result.
    pub fn warm_hardware(&self) {
        if !self.cfg.transcoding_enabled || crate::hardware::policy() == "software" {
            return;
        }
        let h264 = Arc::clone(&self.hardware);
        let hevc = Arc::clone(&self.hardware_hevc);
        tokio::spawn(async move {
            h264.get_or_init(|| crate::hardware::detect(false)).await;
            hevc.get_or_init(|| crate::hardware::detect(true)).await;
        });
    }

    fn detected_accels(&self) -> Vec<i32> {
        let mut result = Vec::new();
        for encoder in self.hardware.get().into_iter().chain(self.hardware_hevc.get()).flatten() {
            if let Some(accel) = encoder.accel() {
                let value = accel as i32;
                if !result.contains(&value) {
                    result.push(value);
                }
            }
        }
        result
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
            hardware_accels: self.detected_accels(),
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
                Mode::Hls
            }
            _ => return Err(Status::invalid_argument("mode must be set")),
        };

        let path = media_path::resolve(&self.cfg.media_dir, &req.path)
            .await
            .map_err(path_status)?;
        let id = match mode {
            Mode::DirectPlay => self.sessions.open(req.streaming_token, path, mode).await,
            Mode::Hls => {
                if !matches!(req.video_codec.as_str(), "" | "h264" | "hevc" | "copy" | "h264_adaptive" | "hevc_adaptive" | "h264_burn" | "hevc_burn")
                    || !matches!(req.audio_codec.as_str(), "" | "aac") {
                    return Err(Status::invalid_argument("unsupported HLS options"));
                }
                let copy_video = req.video_codec == "copy";
                let (info, hdr_details) = probe::probe_with_hdr(&self.cfg.ffprobe, &path).await.map_err(probe_status)?;
                let first = info.streams.iter().find(|s| s.kind == crate::pb::StreamKind::Video as i32);
                validate_start_position(req.start_position_ms, info.duration_ms, copy_video)?;
                let audio_stream_index = selected_audio_index(req.audio_stream_index, &info)?;
                let burn = matches!(req.video_codec.as_str(), "h264_burn" | "hevc_burn");
                let tone_map = first.is_some_and(|s| s.hdr);
                if tone_map && !hdr_details.static_base_compatible() {
                    return Err(Status::invalid_argument("HDR source has no supported compatible base layer"));
                }
                if burn && (req.start_position_ms != 0 || !first.is_some_and(|s| !s.hdr)
                    || hdr_details.dolby_vision || hdr_details.hdr10_plus) {
                    return Err(Status::invalid_argument("bitmap subtitles require SDR HLS at offset zero"));
                }
                let selected_subtitle = selected_subtitle_index(req.subtitle_stream_index, &info, burn)?;
                let (subtitle_stream_index, bitmap_subtitle_index) = if burn {
                    (None, selected_subtitle)
                } else {
                    (selected_subtitle, None)
                };
                let hevc = matches!(req.video_codec.as_str(), "hevc" | "hevc_adaptive" | "hevc_burn");
                let adaptive = matches!(req.video_codec.as_str(), "h264_adaptive" | "hevc_adaptive");
                if adaptive && (!first.is_some_and(|s| s.height >= 480) || req.max_height < 480 || req.max_bitrate_bps < 1_500_000) {
                    return Err(Status::invalid_argument("adaptive HLS requires at least 480p and 1500000 bps"));
                }
                if copy_video {
                    if !first.is_some_and(|s| s.codec == "h264" && !s.hdr) {
                        return Err(Status::failed_precondition("Direct Stream requires compatible SDR H.264 video"));
                    }
                }
                let policy = crate::hardware::policy();
                let hardware_adaptive = crate::hardware::adaptive_enabled(std::env::var("LARTHECA_HARDWARE_ADAPTIVE").ok().as_deref(), cfg!(target_os = "macos"));
                let mut encoder = if copy_video || (adaptive && !hardware_adaptive) || policy == "software" {
                    crate::hardware::Encoder::Software
                } else {
                    // H.264 support does not imply HEVC support on the same GPU.
                    let cache = if hevc { &self.hardware_hevc } else { &self.hardware };
                    let available = cache.get_or_init(|| crate::hardware::detect(hevc)).await;
                    crate::hardware::select(available, &policy)
                };
                // The optional dynamic metadata filter uses Vulkan and a
                // software encoder. Avoid mixing incompatible GPU contexts.
                let dynamic_tone_map = tone_map && hdr_details.dynamic_candidate()
                    && std::env::var("LARTHECA_DYNAMIC_HDR_TONE_MAPPING").as_deref() == Ok("true");
                if dynamic_tone_map {
                    encoder = crate::hardware::Encoder::Software;
                }
                // GPU tone mapping is opt-in until validated on real devices.
                // Unknown metadata and unsupported backends use the CPU path.
                let apple = encoder == crate::hardware::Encoder::VideoToolbox;
                let scale_vt = apple && *self.apple_scale.get_or_init(crate::hardware::has_scale_vt).await;
                let gpu_tone_map = tone_map
                    && std::env::var("LARTHECA_GPU_TONE_MAPPING").as_deref() == Ok("true")
                    && encoder.supports_tone_map(hdr_details)
                    && (!apple || (scale_vt && first.is_some_and(|s| s.codec == "hevc")));
                let apple_decode = apple && !tone_map && !burn && !copy_video
                    && first.is_some_and(|s| matches!(s.codec.as_str(), "h264" | "hevc"));
                let apple_surfaces = apple_decode && scale_vt;
                let options = crate::transcode::HlsOptions {
                    height: req.max_height,
                    bitrate: req.max_bitrate_bps,
                    copy_video,
                    encoder,
                    hevc,
                    adaptive,
                    tone_map,
                    gpu_tone_map,
                    dynamic_tone_map,
                    apple_decode,
                    apple_surfaces,
                    audio_stream_index,
                    subtitle_stream_index,
                    bitmap_subtitle_index,
                    start_position_ms: req.start_position_ms,
                };
                tracing::info!(codec = encoder.codec(hevc), ?encoder, adaptive, tone_map, gpu_tone_map, dynamic_tone_map, apple_decode, apple_surfaces, "HLS encoder selected");
                let job = crate::transcode::start(self.transcode_slots.clone(), &path, options).await
                    .map_err(|_| Status::failed_precondition("HLS job unavailable"))?;
                self.sessions.open_hls(req.streaming_token, path, job).await
            }
        };
        tracing::info!(session = %id, ?mode, "playback session opened");
        Ok(Response::new(StartSessionResponse {
            playback_path: match mode {
                Mode::DirectPlay => format!("/stream/{id}/file"),
                Mode::Hls => format!("/stream/{id}/index.m3u8"),
            },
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

    async fn make_ticket(
        &self,
        req: Request<MakeTicketRequest>,
    ) -> Result<Response<MakeTicketResponse>, Status> {
        let req = req.into_inner();
        let purpose = match crate::pb::TicketPurpose::try_from(req.purpose) {
            Ok(crate::pb::TicketPurpose::Server) => TicketPurpose::Server,
            Ok(crate::pb::TicketPurpose::Bootstrap) => TicketPurpose::Bootstrap,
            Ok(crate::pb::TicketPurpose::Device) => TicketPurpose::Device,
            Ok(crate::pb::TicketPurpose::Invite) => TicketPurpose::Invite,
            _ => return Err(Status::invalid_argument("purpose must be set")),
        };
        // Error messages never repeat the token.
        let token = match (purpose, req.token.is_empty()) {
            (TicketPurpose::Server, true) => None,
            (TicketPurpose::Server, false) => {
                return Err(Status::invalid_argument("a server ticket carries no token"));
            }
            (_, true) => return Err(Status::invalid_argument("token must be set")),
            (_, false) => {
                ticket::validate_token(&req.token)
                    .map_err(|e| Status::invalid_argument(e.to_string()))?;
                Some(req.token)
            }
        };
        // The address as it is now: current relay and direct addresses.
        let t = LarthecaTicket {
            addr: self.endpoint.addr(),
            token,
            purpose,
        };
        Ok(Response::new(MakeTicketResponse {
            ticket: t.encode_string(),
        }))
    }
}

fn validate_start_position(position: i64, duration: i64, copy_video: bool) -> Result<(), Status> {
    if position < 0 || position > 0 && (copy_video || duration <= 0 || position >= duration) {
        return Err(Status::invalid_argument("invalid HLS start position"));
    }
    Ok(())
}

fn selected_subtitle_index(encoded: i32, info: &ProbeResponse, burn: bool) -> Result<Option<i32>, Status> {
    if encoded == 0 {
        return if burn { Err(Status::invalid_argument("bitmap subtitle required")) } else { Ok(None) };
    }
    if encoded < 0 {
        return Err(Status::invalid_argument("invalid subtitle selection"));
    }
    let index = encoded - 1;
    if info.streams.iter().any(|stream| stream.index == index
        && stream.kind == crate::pb::StreamKind::Subtitle as i32
        && if burn {
            matches!(stream.codec.as_str(), "hdmv_pgs_subtitle" | "dvd_subtitle")
        } else {
            matches!(stream.codec.as_str(), "subrip" | "ass" | "ssa" | "webvtt" | "mov_text" | "text")
        }) {
        Ok(Some(index))
    } else {
        Err(Status::invalid_argument("requested subtitle type unavailable"))
    }
}

fn selected_audio_index(encoded: i32, info: &ProbeResponse) -> Result<Option<i32>, Status> {
    if encoded == 0 {
        return Ok(None);
    }
    if encoded < 0 {
        return Err(Status::invalid_argument("invalid audio stream index"));
    }
    let index = encoded - 1;
    if info.streams.iter().any(|stream| stream.index == index
        && stream.kind == crate::pb::StreamKind::Audio as i32) {
        Ok(Some(index))
    } else {
        Err(Status::invalid_argument("requested audio stream unavailable"))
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
    use std::time::Duration;

    use iroh::Watcher;
    use iroh_tickets::Ticket;
    use tonic::Code;

    use crate::iroh_endpoint::test_endpoint;
    use crate::pb::TicketPurpose as PbTicketPurpose;
    use crate::ticket::{LarthecaTicket, TicketPurpose};

    async fn engine(media_dir: PathBuf) -> Engine {
        let mut cfg = Config::from_lookup(|_| None).unwrap();
        cfg.media_dir = media_dir;
        Engine::new(cfg, Sessions::new(), test_endpoint(&[]).await)
    }

    fn ticket_req(token: &str, purpose: PbTicketPurpose) -> Request<MakeTicketRequest> {
        Request::new(MakeTicketRequest {
            token: token.into(),
            purpose: purpose as i32,
        })
    }

    #[tokio::test]
    async fn make_ticket_round_trips() {
        let dir = tempfile::tempdir().unwrap();
        let e = engine(dir.path().to_path_buf()).await;
        // Ruling R1: let the endpoint report its direct addresses first.
        let mut addrs = e.endpoint.watch_addr();
        tokio::time::timeout(Duration::from_secs(5), async {
            while addrs.get().addrs.is_empty() {
                addrs.updated().await.unwrap();
            }
        })
        .await
        .expect("direct addresses within 5 s");

        let token = "abcdefghijklmnopqrstuvwxyz012345";
        let resp = e
            .make_ticket(ticket_req(token, PbTicketPurpose::Device))
            .await
            .unwrap()
            .into_inner();
        let t = LarthecaTicket::decode_string(&resp.ticket).unwrap();
        assert_eq!(t.addr.id, e.endpoint.id());
        assert_eq!(t.token.as_deref(), Some(token));
        assert_eq!(t.purpose, TicketPurpose::Device);
        assert!(!t.addr.addrs.is_empty());
    }

    #[tokio::test]
    async fn make_ticket_server_purpose_has_no_token() {
        let dir = tempfile::tempdir().unwrap();
        let e = engine(dir.path().to_path_buf()).await;
        let resp = e
            .make_ticket(ticket_req("", PbTicketPurpose::Server))
            .await
            .unwrap()
            .into_inner();
        let t = LarthecaTicket::decode_string(&resp.ticket).unwrap();
        assert_eq!(t.token, None);
        assert_eq!(t.purpose, TicketPurpose::Server);
        assert_eq!(t.addr.id, e.endpoint.id());

        let err = e
            .make_ticket(ticket_req(
                "abcdefghijklmnopqrstuvwxyz012345",
                PbTicketPurpose::Server,
            ))
            .await
            .unwrap_err();
        assert_eq!(err.code(), Code::InvalidArgument);
    }

    #[tokio::test]
    async fn make_ticket_rejects_bad_input() {
        let dir = tempfile::tempdir().unwrap();
        let e = engine(dir.path().to_path_buf()).await;
        let good = "abcdefghijklmnopqrstuvwxyz012345";
        let bad_token = "short";
        let cases = [
            (good, PbTicketPurpose::Unspecified),
            ("", PbTicketPurpose::Bootstrap),
            (bad_token, PbTicketPurpose::Device),
            (bad_token, PbTicketPurpose::Invite),
        ];
        for (token, purpose) in cases {
            let err = e.make_ticket(ticket_req(token, purpose)).await.unwrap_err();
            assert_eq!(err.code(), Code::InvalidArgument, "{token:?} {purpose:?}");
            if !token.is_empty() {
                assert!(!err.message().contains(token), "{}", err.message());
            }
        }
        // An unknown enum value is rejected like UNSPECIFIED.
        let err = e
            .make_ticket(Request::new(MakeTicketRequest {
                token: good.into(),
                purpose: 99,
            }))
            .await
            .unwrap_err();
        assert_eq!(err.code(), Code::InvalidArgument);
        assert!(!err.message().contains(good), "{}", err.message());
    }

    #[test]
    fn start_position_requires_encoded_hls_and_known_duration() {
        assert!(validate_start_position(0, 0, true).is_ok());
        assert!(validate_start_position(1999, 2000, false).is_ok());
        for (position, duration, copy_video) in [
            (-1, 2000, false), (2000, 2000, false),
            (1, 0, false), (1, 2000, true),
        ] {
            assert_eq!(validate_start_position(position, duration, copy_video).unwrap_err().code(), Code::InvalidArgument);
        }
    }

    #[test]
    fn subtitle_selection_requires_text() {
        let info = ProbeResponse {
            streams: vec![
                crate::pb::Stream { index: 0, kind: crate::pb::StreamKind::Subtitle as i32, codec: "subrip".into(), ..Default::default() },
                crate::pb::Stream { index: 4, kind: crate::pb::StreamKind::Subtitle as i32, codec: "hdmv_pgs_subtitle".into(), ..Default::default() },
            ],
            ..Default::default()
        };
        assert_eq!(selected_subtitle_index(0, &info, false).unwrap(), None);
        assert_eq!(selected_subtitle_index(1, &info, false).unwrap(), Some(0));
        assert_eq!(selected_subtitle_index(5, &info, true).unwrap(), Some(4));
        assert!(selected_subtitle_index(0, &info, true).is_err());
        assert!(selected_subtitle_index(1, &info, true).is_err());
        for index in [-1, 5, 2] {
            assert_eq!(selected_subtitle_index(index, &info, false).unwrap_err().code(), Code::InvalidArgument);
        }
    }

    #[test]
    fn audio_selection_requires_an_existing_audio_stream() {
        let info = ProbeResponse {
            streams: vec![
                crate::pb::Stream { index: 0, kind: crate::pb::StreamKind::Audio as i32, ..Default::default() },
                crate::pb::Stream { index: 1, kind: crate::pb::StreamKind::Video as i32, ..Default::default() },
                crate::pb::Stream { index: 4, kind: crate::pb::StreamKind::Audio as i32, ..Default::default() },
            ],
            ..Default::default()
        };
        assert_eq!(selected_audio_index(0, &info).unwrap(), None);
        assert_eq!(selected_audio_index(1, &info).unwrap(), Some(0));
        assert_eq!(selected_audio_index(5, &info).unwrap(), Some(4));
        for invalid in [-1, 2, 3] {
            assert_eq!(selected_audio_index(invalid, &info).unwrap_err().code(), Code::InvalidArgument);
        }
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
        let e = engine(dir.path().to_path_buf()).await;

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
        let e = engine(dir.path().to_path_buf()).await;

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
                Code::FailedPrecondition,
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
        let off = Engine::new(cfg, Sessions::new(), test_endpoint(&[]).await);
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
        let e = engine(dir.path().to_path_buf()).await;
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
