//! Test actual encoding, not just compiled-in FFmpeg encoder names.
use std::process::Stdio;
use std::time::Duration;

use tokio::process::Command;

use crate::pb::HardwareAccel;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Encoder {
    Software,
    Vaapi,
    Qsv,
    Nvenc,
    VideoToolbox,
}

impl Encoder {
    pub fn codec(self, hevc: bool) -> &'static str {
        match (self, hevc) {
            (Self::Software, false) => "libx264",
            (Self::Software, true) => "libx265",
            (Self::Vaapi, false) => "h264_vaapi",
            (Self::Vaapi, true) => "hevc_vaapi",
            (Self::Qsv, false) => "h264_qsv",
            (Self::Qsv, true) => "hevc_qsv",
            (Self::Nvenc, false) => "h264_nvenc",
            (Self::Nvenc, true) => "hevc_nvenc",
            (Self::VideoToolbox, false) => "h264_videotoolbox",
            (Self::VideoToolbox, true) => "hevc_videotoolbox",
        }
    }

    pub fn init(self, cmd: &mut Command) {
        match self {
            Self::Vaapi => {
                cmd.args(["-vaapi_device", "/dev/dri/renderD128"]);
            }
            Self::Qsv => {
                cmd.args(["-init_hw_device", "vaapi=va:/dev/dri/renderD128",
                    "-init_hw_device", "qsv=qs@va", "-filter_hw_device", "qs"]);
            }
            _ => {}
        }
    }

    pub fn filter(self, scale: &str) -> String {
        match self {
            Self::Vaapi | Self::Qsv => format!("{scale},format=nv12,hwupload"),
            Self::Nvenc | Self::VideoToolbox => format!("{scale},format=nv12"),
            Self::Software => format!("{scale},format=yuv420p"),
        }
    }

    pub fn accel(self) -> Option<HardwareAccel> {
        match self {
            Self::Software => None,
            Self::Vaapi => Some(HardwareAccel::Vaapi),
            Self::Qsv => Some(HardwareAccel::Qsv),
            Self::Nvenc => Some(HardwareAccel::Nvenc),
            Self::VideoToolbox => Some(HardwareAccel::Videotoolbox),
        }
    }
}

async fn usable(encoder: Encoder, hevc: bool) -> bool {
    let mut cmd = Command::new("ffmpeg");
    cmd.kill_on_drop(true).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    cmd.args(["-nostdin", "-hide_banner", "-loglevel", "error"]);
    encoder.init(&mut cmd);
    cmd.args(["-f", "lavfi", "-i", "color=size=128x128:rate=25",
        "-frames:v", "4", "-vf"])
        .arg(encoder.filter("scale=128:128"))
        .args(["-c:v", encoder.codec(hevc), "-f", "null", "-"]);
    matches!(tokio::time::timeout(Duration::from_secs(3), cmd.status()).await,
        Ok(Ok(status)) if status.success())
}

pub async fn detect(hevc: bool) -> Vec<Encoder> {
    let candidates = if cfg!(target_os = "macos") {
        vec![Encoder::VideoToolbox]
    } else if cfg!(target_os = "linux") {
        vec![Encoder::Qsv, Encoder::Vaapi, Encoder::Nvenc]
    } else {
        Vec::new()
    };
    let mut available = Vec::new();
    for encoder in candidates {
        if usable(encoder, hevc).await {
            available.push(encoder);
        }
    }
    available
}

pub fn select(available: &[Encoder], policy: &str) -> Encoder {
    if policy == "auto" {
        return available.first().copied().unwrap_or(Encoder::Software);
    }
    let wanted = match policy {
        "vaapi" => Encoder::Vaapi,
        "qsv" => Encoder::Qsv,
        "nvenc" => Encoder::Nvenc,
        "videotoolbox" => Encoder::VideoToolbox,
        _ => Encoder::Software,
    };
    if available.contains(&wanted) { wanted } else { Encoder::Software }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn codec_names_are_specific_to_the_requested_format() {
        for (encoder, h264, hevc) in [
            (Encoder::Software, "libx264", "libx265"),
            (Encoder::Vaapi, "h264_vaapi", "hevc_vaapi"),
            (Encoder::Qsv, "h264_qsv", "hevc_qsv"),
            (Encoder::Nvenc, "h264_nvenc", "hevc_nvenc"),
            (Encoder::VideoToolbox, "h264_videotoolbox", "hevc_videotoolbox"),
        ] {
            assert_eq!(encoder.codec(false), h264);
            assert_eq!(encoder.codec(true), hevc);
        }
    }

    #[test]
    fn selection_falls_back_when_device_is_unavailable() {
        assert_eq!(select(&[], "auto"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "nvenc"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "auto"), Encoder::Vaapi);
        assert_eq!(select(&[Encoder::Vaapi], "software"), Encoder::Software);
    }
}
