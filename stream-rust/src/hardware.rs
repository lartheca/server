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
    pub fn codec(self) -> &'static str {
        match self {
            Self::Software => "libx264",
            Self::Vaapi => "h264_vaapi",
            Self::Qsv => "h264_qsv",
            Self::Nvenc => "h264_nvenc",
            Self::VideoToolbox => "h264_videotoolbox",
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

async fn usable(encoder: Encoder) -> bool {
    let mut cmd = Command::new("ffmpeg");
    cmd.kill_on_drop(true).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null());
    cmd.args(["-nostdin", "-hide_banner", "-loglevel", "error"]);
    encoder.init(&mut cmd);
    cmd.args(["-f", "lavfi", "-i", "color=size=128x128:rate=25",
        "-frames:v", "4", "-vf"])
        .arg(encoder.filter("scale=128:128"))
        .args(["-c:v", encoder.codec(), "-f", "null", "-"]);
    matches!(tokio::time::timeout(Duration::from_secs(3), cmd.status()).await,
        Ok(Ok(status)) if status.success())
}

pub async fn detect() -> Vec<Encoder> {
    let candidates = if cfg!(target_os = "macos") {
        vec![Encoder::VideoToolbox]
    } else if cfg!(target_os = "linux") {
        vec![Encoder::Qsv, Encoder::Vaapi, Encoder::Nvenc]
    } else {
        Vec::new()
    };
    let mut available = Vec::new();
    for encoder in candidates {
        if usable(encoder).await {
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
    fn selection_falls_back_when_device_is_unavailable() {
        assert_eq!(select(&[], "auto"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "nvenc"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "auto"), Encoder::Vaapi);
        assert_eq!(select(&[Encoder::Vaapi], "software"), Encoder::Software);
    }
}
