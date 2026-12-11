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
}

pub async fn probe_with_hdr(ffprobe: &Path, file: &Path) -> Result<(ProbeResponse, HdrDetails), ProbeError> {
    let mut cmd = tokio::process::Command::new(ffprobe);
    cmd.args([
        "-v",
        "error",
        "-print_format",
        "json",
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
    parse_with_hdr(&out.stdout)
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
        && s.disposition.attached_pic != 1).map(|s| {
        let has = |needle: &str| s.side_data_list.iter().any(|d|
            d.side_data_type.as_deref().is_some_and(|kind| kind.to_ascii_lowercase().contains(needle)));
        HdrDetails {
            pq: s.color_transfer.as_deref() == Some("smpte2084"),
            hlg: s.color_transfer.as_deref() == Some("arib-std-b67"),
            mastering: has("mastering display"),
            dolby_vision: has("dovi") || has("dolby vision"),
            hdr10_plus: has("2094-40") || has("hdr10+"),
        }
    }).unwrap_or_default();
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
            let hdr = matches!(
                s.color_transfer.as_deref(),
                Some("smpte2084") | Some("arib-std-b67")
            );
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
