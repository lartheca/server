//! Media inspection with FFprobe.

use std::path::Path;
use std::process::Stdio;
use std::time::Duration;

use serde::Deserialize;

use crate::pb::{ProbeResponse, Stream, StreamKind};

/// Upper bound for one FFprobe run. A healthy probe of a local file takes
/// well under a second; network shares can be slow, so stay generous.
pub const PROBE_TIMEOUT: Duration = Duration::from_secs(30);

#[derive(Debug)]
pub enum ProbeError {
    /// FFprobe could not be started (missing binary).
    Spawn(std::io::Error),
    /// FFprobe ran but rejected the file (corrupt or unsupported).
    Failed(String),
    /// FFprobe produced output we could not parse.
    Parse(serde_json::Error),
    Timeout,
}

impl std::fmt::Display for ProbeError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Spawn(e) => write!(f, "cannot run ffprobe: {e}"),
            Self::Failed(msg) => write!(f, "ffprobe failed: {msg}"),
            Self::Parse(e) => write!(f, "unexpected ffprobe output: {e}"),
            Self::Timeout => f.write_str("ffprobe timed out"),
        }
    }
}

impl std::error::Error for ProbeError {}

/// Runs FFprobe on an already validated path (see `media_path::resolve`).
pub async fn probe(ffprobe: &Path, file: &Path) -> Result<ProbeResponse, ProbeError> {
    probe_with_hdr(ffprobe, file).await.map(|(response, _)| response)
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct HdrDetails {
    pub pq: bool,
    pub hlg: bool,
    pub mastering: bool,
    pub dolby_vision: bool,
    pub hdr10_plus: bool,
    pub dv_profile: Option<u32>,
    pub dv_compatibility: Option<u32>,
    pub dv_base_present: bool,
}

impl HdrDetails {
    pub fn is_hdr(self) -> bool {
        self.pq || self.hlg || self.dolby_vision || self.hdr10_plus
    }

    pub fn static_base_compatible(self) -> bool {
        if !self.dolby_vision {
            return self.pq || self.hlg;
        }
        // Never reinterpret profile 5's proprietary base as HDR10.
        self.dv_base_present && match (self.dv_profile, self.dv_compatibility) {
            (Some(7), Some(6)) | (Some(8), Some(1)) => self.pq,
            (Some(8), Some(4)) => self.hlg,
            _ => false,
        }
    }

    pub fn dynamic_candidate(self) -> bool {
        self.static_base_compatible() && (self.hdr10_plus || self.dv_profile == Some(8))
            && (!self.dolby_vision || self.dv_profile == Some(8))
    }
}

pub async fn probe_with_hdr(ffprobe: &Path, file: &Path) -> Result<(ProbeResponse, HdrDetails), ProbeError> {
    let mut cmd = tokio::process::Command::new(ffprobe);
    cmd.args([
        "-v",
        "error",
        "-print_format",
        "json",
        "-protocol_whitelist", "file",
        "-show_format",
        "-show_streams",
        "-i",
    ])
    .arg(file)
    .stdin(Stdio::null())
    .stdout(Stdio::piped())
    .stderr(Stdio::piped())
    .kill_on_drop(true);

    let child = cmd.spawn().map_err(ProbeError::Spawn)?;
    let out = tokio::time::timeout(PROBE_TIMEOUT, child.wait_with_output())
        .await
        .map_err(|_| ProbeError::Timeout)?
        .map_err(ProbeError::Spawn)?;

    if !out.status.success() {
        let msg = String::from_utf8_lossy(&out.stderr).trim().to_string();
        return Err(ProbeError::Failed(if msg.is_empty() {
            out.status.to_string()
        } else {
            msg
        }));
    }
    let (mut response, mut hdr) = parse_with_hdr(&out.stdout)?;
    // Dynamic metadata can be present in frames rather than container
    // stream side data. Inspect a bounded initial sample, not the whole film.
    if let Some(video) = response.streams.iter_mut().find(|s| s.kind == StreamKind::Video as i32) {
        if hdr.is_hdr() || matches!(video.codec.as_str(), "hevc" | "av1") {
            if let Some(frames) = sample_hdr_frames(ffprobe, file).await {
                hdr.merge_sample(&frames);
                video.hdr = hdr.is_hdr();
            }
        }
    }
    Ok((response, hdr))
}

async fn sample_hdr_frames(ffprobe: &Path, file: &Path) -> Option<FrameOutput> {
    let mut cmd = tokio::process::Command::new(ffprobe);
    cmd.kill_on_drop(true).stdin(Stdio::null()).stderr(Stdio::null())
        .args(["-v", "error", "-protocol_whitelist", "file", "-threads", "2",
            "-select_streams", "V:0", "-read_intervals", "%+#32",
            "-show_frames", "-show_entries", "frame=side_data_list:frame_side_data=side_data_type",
            "-of", "json", "-i"])
        .arg(file);
    let output = tokio::time::timeout(Duration::from_secs(3), cmd.output()).await.ok()?.ok()?;
    if !output.status.success() || output.stdout.len() > 1024 * 1024 {
        return None;
    }
    serde_json::from_slice(&output.stdout).ok()
}

// --- FFprobe JSON ------------------------------------------------------------

#[derive(Deserialize)]
struct Output {
    #[serde(default)]
    streams: Vec<RawStream>,
    format: Option<RawFormat>,
}

#[derive(Deserialize)]
struct RawFormat {
    format_name: Option<String>,
    duration: Option<String>,
    size: Option<String>,
}

#[derive(Deserialize)]
struct RawStream {
    index: i32,
    codec_type: Option<String>,
    codec_name: Option<String>,
    width: Option<i32>,
    height: Option<i32>,
    channels: Option<i32>,
    color_transfer: Option<String>,
    codec_tag_string: Option<String>,
    #[serde(default)]
    side_data_list: Vec<SideData>,
    #[serde(default)]
    disposition: Disposition,
    #[serde(default)]
    tags: Tags,
}

#[derive(Deserialize)]
struct SideData {
    side_data_type: Option<String>,
    dv_profile: Option<u32>,
    dv_bl_signal_compatibility_id: Option<u32>,
    bl_present_flag: Option<u32>,
}

impl SideData {
    fn has(&self, needle: &str) -> bool {
        self.side_data_type.as_deref().is_some_and(|kind| kind.to_ascii_lowercase().contains(needle))
    }

    fn is_dovi(&self) -> bool {
        self.dv_profile.is_some() || self.has("dovi") || self.has("dolby vision")
    }
}

#[derive(Deserialize)]
struct FrameOutput {
    #[serde(default)]
    frames: Vec<RawFrame>,
}

#[derive(Deserialize)]
struct RawFrame {
    #[serde(default)]
    side_data_list: Vec<SideData>,
}

impl HdrDetails {
    fn merge_sample(&mut self, frames: &FrameOutput) {
        for side in frames.frames.iter().flat_map(|frame| &frame.side_data_list) {
            self.mastering |= side.has("mastering display");
            self.dolby_vision |= side.is_dovi();
            self.hdr10_plus |= side.has("2094-40") || side.has("hdr10+");
        }
    }
}

impl RawStream {
    fn hdr_details(&self) -> HdrDetails {
        let has = |needle: &str| self.side_data_list.iter().any(|d| d.has(needle));
        let config = self.side_data_list.iter().find(|d| d.dv_profile.is_some());
        HdrDetails {
            pq: self.color_transfer.as_deref() == Some("smpte2084"),
            hlg: self.color_transfer.as_deref() == Some("arib-std-b67"),
            mastering: has("mastering display"),
            dolby_vision: self.side_data_list.iter().any(SideData::is_dovi)
                || matches!(self.codec_tag_string.as_deref(), Some("dvhe" | "dvh1" | "dvav" | "dva1" | "dav1")),
            hdr10_plus: has("2094-40") || has("hdr10+"),
            dv_profile: config.and_then(|d| d.dv_profile),
            dv_compatibility: config.and_then(|d| d.dv_bl_signal_compatibility_id),
            dv_base_present: config.is_some_and(|d| d.bl_present_flag == Some(1)),
        }
    }
}

#[derive(Deserialize, Default)]
struct Disposition {
    #[serde(default)]
    default: i32,
    #[serde(default)]
    forced: i32,
    #[serde(default)]
    attached_pic: i32,
}

#[derive(Deserialize, Default)]
struct Tags {
    language: Option<String>,
    title: Option<String>,
}

#[cfg(test)]
pub fn parse(json: &[u8]) -> Result<ProbeResponse, ProbeError> {
    parse_with_hdr(json).map(|(response, _)| response)
}

fn parse_with_hdr(json: &[u8]) -> Result<(ProbeResponse, HdrDetails), ProbeError> {
    let out: Output = serde_json::from_slice(json).map_err(ProbeError::Parse)?;
    let hdr_details = out.streams.iter().find(|s| s.codec_type.as_deref() == Some("video")
        && s.disposition.attached_pic != 1).map(RawStream::hdr_details).unwrap_or_default();
    let format = out.format.unwrap_or(RawFormat {
        format_name: None,
        duration: None,
        size: None,
    });

    let streams = out
        .streams
        .into_iter()
        .filter_map(|s| {
            let kind = match s.codec_type.as_deref() {
                // Cover art is stored as a video stream; it is not playable video.
                Some("video") if s.disposition.attached_pic == 1 => return None,
                Some("video") => StreamKind::Video,
                Some("audio") => StreamKind::Audio,
                Some("subtitle") => StreamKind::Subtitle,
                _ => return None,
            };
            let hdr = kind == StreamKind::Video && s.hdr_details().is_hdr();
            Some(Stream {
                index: s.index,
                kind: kind as i32,
                codec: s.codec_name.unwrap_or_default(),
                language: s.tags.language.filter(|l| l != "und").unwrap_or_default(),
                title: s.tags.title.unwrap_or_default(),
                is_default: s.disposition.default == 1,
                is_forced: s.disposition.forced == 1,
                width: s.width.unwrap_or(0),
                height: s.height.unwrap_or(0),
                hdr,
                channels: s.channels.unwrap_or(0),
            })
        })
        .collect();

    Ok((ProbeResponse {
        // FFprobe lists aliases ("matroska,webm"); the first is the canonical one.
        container: format
            .format_name
            .as_deref()
            .and_then(|n| n.split(',').next())
            .unwrap_or_default()
            .to_string(),
        duration_ms: format
            .duration
            .and_then(|d| d.parse::<f64>().ok())
            .map(|secs| (secs * 1000.0).round() as i64)
            .unwrap_or(0),
        size_bytes: format.size.and_then(|s| s.parse().ok()).unwrap_or(0),
        streams,
    }, hdr_details))
}

#[cfg(test)]
mod tests {
    use super::*;

    const SAMPLE: &str = r#"{
      "streams": [
        {"index": 0, "codec_type": "video", "codec_name": "hevc", "width": 3840, "height": 2160,
         "color_transfer": "smpte2084", "disposition": {"default": 1, "forced": 0, "attached_pic": 0}},
        {"index": 1, "codec_type": "audio", "codec_name": "eac3", "channels": 6,
         "disposition": {"default": 1, "forced": 0}, "tags": {"language": "fre", "title": "VF 5.1"}},
        {"index": 2, "codec_type": "audio", "codec_name": "aac", "channels": 2,
         "disposition": {"default": 0, "forced": 0}, "tags": {"language": "und"}},
        {"index": 3, "codec_type": "subtitle", "codec_name": "subrip",
         "disposition": {"default": 0, "forced": 1}, "tags": {"language": "fre", "title": "Forcés"}},
        {"index": 4, "codec_type": "video", "codec_name": "mjpeg",
         "disposition": {"default": 0, "attached_pic": 1}},
        {"index": 5, "codec_type": "attachment", "codec_name": "ttf"}
      ],
      "format": {"format_name": "matroska,webm", "duration": "7265.432000", "size": "8123456789"}
    }"#;

    #[test]
    fn parses_ffprobe_output() {
        let r = parse(SAMPLE.as_bytes()).unwrap();
        assert_eq!(r.container, "matroska");
        assert_eq!(r.duration_ms, 7_265_432);
        assert_eq!(r.size_bytes, 8_123_456_789);
        // Cover art and attachments are dropped.
        assert_eq!(r.streams.len(), 4);

        let v = &r.streams[0];
        assert_eq!(v.kind, StreamKind::Video as i32);
        assert_eq!(
            (v.codec.as_str(), v.width, v.height, v.hdr),
            ("hevc", 3840, 2160, true)
        );

        let a = &r.streams[1];
        assert_eq!(
            (a.language.as_str(), a.title.as_str(), a.channels),
            ("fre", "VF 5.1", 6)
        );
        assert!(a.is_default);

        assert_eq!(r.streams[2].language, "", "'und' means unknown");

        let s = &r.streams[3];
        assert_eq!(s.kind, StreamKind::Subtitle as i32);
        assert!(s.is_forced);
    }

    #[test]
    fn hdr_details_are_taken_from_playable_video_not_cover_art() {
        let (_, hdr) = parse_with_hdr(br#"{"streams":[
            {"index":0,"codec_type":"video","disposition":{"attached_pic":1},"color_transfer":"arib-std-b67"},
            {"index":1,"codec_type":"video","color_transfer":"smpte2084","side_data_list":[
                {"side_data_type":"Mastering display metadata"},
                {"side_data_type":"DOVI configuration record"},
                {"side_data_type":"HDR Dynamic Metadata SMPTE2094-40"}]}]}"#).unwrap();
        assert!(hdr.pq && hdr.mastering && hdr.dolby_vision && hdr.hdr10_plus);
        assert!(!hdr.hlg);
    }

    #[test]
    fn dolby_vision_base_compatibility_is_not_guessed_from_pq() {
        let profile5 = HdrDetails {
            pq: true, dolby_vision: true, dv_profile: Some(5),
            dv_compatibility: Some(0), dv_base_present: true, ..Default::default()
        };
        assert!(!profile5.static_base_compatible());
        let profile7 = HdrDetails { dv_profile: Some(7), dv_compatibility: Some(6), ..profile5 };
        assert!(profile7.static_base_compatible());
        assert!(!profile7.dynamic_candidate());
        let profile8 = HdrDetails { dv_profile: Some(8), dv_compatibility: Some(1), ..profile5 };
        assert!(profile8.dynamic_candidate());
        let hlg = HdrDetails { pq: false, hlg: true, dv_compatibility: Some(4), ..profile8 };
        assert!(hlg.static_base_compatible());
        assert!(!HdrDetails { dv_compatibility: None, ..profile8 }.static_base_compatible());
        assert!(!HdrDetails { dv_base_present: false, ..profile8 }.static_base_compatible());
        let (_, actual) = parse_with_hdr(br#"{"streams":[{"index":0,"codec_type":"video",
            "codec_tag_string":"dvhe","color_transfer":"smpte2084","side_data_list":[
                {"side_data_type":"DOVI configuration record","dv_profile":5,
                 "dv_bl_signal_compatibility_id":0,"bl_present_flag":1}]}]}"#).unwrap();
        assert_eq!(actual.dv_profile, Some(5));
        assert!(!actual.static_base_compatible());
    }

    #[test]
    fn frame_sample_recognizes_dynamic_hdr_without_stream_side_data() {
        let frames: FrameOutput = serde_json::from_str(r#"{"frames":[
            {"side_data_list":[{"side_data_type":"HDR Dynamic Metadata SMPTE2094-40"}]},
            {"side_data_list":[{"side_data_type":"Mastering display metadata"}]}
        ]}"#).unwrap();
        let mut hdr = HdrDetails { pq: true, ..Default::default() };
        hdr.merge_sample(&frames);
        assert!(hdr.hdr10_plus && hdr.mastering && hdr.dynamic_candidate());
    }

    #[test]
    fn tolerates_missing_format() {
        let r = parse(br#"{"streams": []}"#).unwrap();
        assert_eq!(
            (r.container.as_str(), r.duration_ms, r.size_bytes),
            ("", 0, 0)
        );
    }

    #[test]
    fn rejects_garbage() {
        assert!(matches!(parse(b"not json"), Err(ProbeError::Parse(_))));
    }

    #[tokio::test]
    async fn missing_binary_is_a_spawn_error() {
        let err = probe(Path::new("/nonexistent/ffprobe"), Path::new("/tmp/x"))
            .await
            .unwrap_err();
        assert!(matches!(err, ProbeError::Spawn(_)));
    }

    /// Real FFprobe on a generated file. Skipped when FFmpeg is not installed.
    #[tokio::test]
    async fn probes_a_real_file() {
        let ok = std::process::Command::new("ffmpeg")
            .arg("-version")
            .output();
        if !matches!(ok, Ok(o) if o.status.success()) {
            eprintln!("ffmpeg not installed, skipping");
            return;
        }
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("sample.mkv");
        let status = std::process::Command::new("ffmpeg")
            .args([
                "-v",
                "error",
                "-f",
                "lavfi",
                "-i",
                "testsrc=duration=2:size=320x240:rate=25",
                "-f",
                "lavfi",
                "-i",
                "sine=duration=2",
                "-metadata:s:a:0",
                "language=eng",
                "-c:v",
                "mpeg4",
                "-c:a",
                "aac",
                "-shortest",
            ])
            .arg(&file)
            .status()
            .unwrap();
        assert!(status.success());

        let r = probe(Path::new("ffprobe"), &file).await.unwrap();
        assert_eq!(r.container, "matroska");
        assert!((1900..=2100).contains(&r.duration_ms), "{}", r.duration_ms);
        let kinds: Vec<i32> = r.streams.iter().map(|s| s.kind).collect();
        assert_eq!(
            kinds,
            vec![StreamKind::Video as i32, StreamKind::Audio as i32]
        );
        assert_eq!((r.streams[0].width, r.streams[0].height), (320, 240));
        assert_eq!(r.streams[1].language, "eng");
    }

    #[tokio::test]
    async fn corrupt_file_is_reported() {
        if std::process::Command::new("ffprobe")
            .arg("-version")
            .output()
            .is_err()
        {
            return;
        }
        let dir = tempfile::tempdir().unwrap();
        let file = dir.path().join("broken.mkv");
        std::fs::write(&file, b"this is not a video").unwrap();
        assert!(matches!(
            probe(Path::new("ffprobe"), &file).await,
            Err(ProbeError::Failed(_))
        ));
    }
}
