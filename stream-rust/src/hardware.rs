//! Test actual encoding, not just compiled-in FFmpeg encoder names.
use std::process::Stdio;
use std::time::Duration;

use tokio::process::Command;

use crate::pb::HardwareAccel;
use crate::probe::HdrDetails;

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

    /// Require real hardware on Apple; do not let FFmpeg silently use its
    /// VideoToolbox software encoder and report it as hardware acceleration.
    pub fn encoding_options(self, cmd: &mut Command) {
        if self == Self::VideoToolbox {
            cmd.args(["-allow_sw", "0"]);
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

    // Native VAAPI/QSV HDR VPP is limited to PQ with known mastering
    // metadata. NVIDIA uses an explicitly GPU-class OpenCL device.
    pub fn supports_tone_map(self, hdr: HdrDetails) -> bool {
        if hdr.dolby_vision || hdr.hdr10_plus {
            return false;
        }
        match self {
            Self::Vaapi | Self::Qsv => hdr.pq && hdr.mastering,
            Self::Nvenc | Self::VideoToolbox => hdr.pq || hdr.hlg,
            _ => false,
        }
    }

    pub fn init_pipeline(self, cmd: &mut Command, gpu_tone_map: bool) {
        self.init(cmd);
        if gpu_tone_map && self == Self::Nvenc {
            cmd.args(["-init_hw_device", "opencl=tm:,device_type=gpu,device_vendor=NVIDIA",
                "-filter_hw_device", "tm"]);
        }
    }

    pub fn tone_map_filter(self, scale: &str) -> Option<String> {
        // Scale in the existing software decoder path before uploading
        // 10-bit frames; the dynamic-range conversion itself runs on GPU.
        let prefix = format!("{scale},format=p010le,hwupload");
        match self {
            Self::Vaapi => Some(format!("{prefix},tonemap_vaapi=format=nv12:p=bt709:t=bt709:m=bt709")),
            Self::Qsv => Some(format!("{prefix},vpp_qsv=tonemap=1:format=nv12:out_color_matrix=bt709:out_color_primaries=bt709:out_color_transfer=bt709:out_range=tv")),
            Self::Nvenc => Some(format!("{prefix},tonemap_opencl=tonemap=hable:desat=2:format=nv12:p=bt709:t=bt709:m=bt709:r=tv,hwdownload,format=nv12")),
            _ => None,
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
        .args(["-c:v", encoder.codec(hevc), "-b:v", "800k"]);
    encoder.encoding_options(&mut cmd);
    cmd.args(["-f", "null", "-"]);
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
    tracing::info!(codec = if hevc { "hevc" } else { "h264" }, backends = ?available, "hardware encoder detection completed");
    available
}

/// Filter availability is a build capability, not a device guarantee.
pub async fn has_scale_vt() -> bool {
    if !cfg!(target_os = "macos") {
        return false;
    }
    let mut cmd = Command::new("ffmpeg");
    cmd.kill_on_drop(true).stdin(Stdio::null()).stderr(Stdio::null())
        .args(["-hide_banner", "-filters"]);
    match tokio::time::timeout(Duration::from_secs(3), cmd.output()).await {
        Ok(Ok(output)) if output.status.success() => has_filter(&String::from_utf8_lossy(&output.stdout), "scale_vt"),
        _ => false,
    }
}

fn has_filter(list: &str, name: &str) -> bool {
    list.lines().any(|line| line.split_whitespace().nth(1) == Some(name))
}

pub fn policy() -> String {
    match std::env::var("LARTHECA_HARDWARE_ACCEL") {
        Ok(value) if !value.trim().is_empty() => value.trim().to_ascii_lowercase(),
        _ => "auto".into(),
    }
}

/// Apple tries hardware adaptive encoding automatically. Other backends
/// retain their experimental opt-in until their device matrix is validated.
pub fn adaptive_enabled(setting: Option<&str>, macos: bool) -> bool {
    match setting.map(str::trim).filter(|s| !s.is_empty()) {
        None => macos,
        Some(value) => value.eq_ignore_ascii_case("true"),
    }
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
    fn hdr_vpp_requires_compatible_metadata_and_device() {
        let pq = HdrDetails { pq: true, mastering: true, ..Default::default() };
        let hlg = HdrDetails { hlg: true, ..Default::default() };
        assert!(Encoder::Vaapi.supports_tone_map(pq));
        assert!(Encoder::Qsv.supports_tone_map(pq));
        assert!(Encoder::Nvenc.supports_tone_map(hlg));
        assert!(Encoder::VideoToolbox.supports_tone_map(pq));
        assert!(Encoder::VideoToolbox.supports_tone_map(hlg));
        assert!(!Encoder::Qsv.supports_tone_map(hlg));
        assert!(!Encoder::Vaapi.supports_tone_map(HdrDetails { mastering: false, ..pq }));
        assert!(!Encoder::Nvenc.supports_tone_map(HdrDetails { dolby_vision: true, ..pq }));
        assert!(!Encoder::Software.supports_tone_map(pq));
    }

    #[test]
    fn videotoolbox_disallows_implicit_software_encoding() {
        let mut cmd = Command::new("ffmpeg");
        Encoder::VideoToolbox.encoding_options(&mut cmd);
        let args: Vec<_> = cmd.as_std().get_args().collect();
        assert_eq!(args, ["-allow_sw", "0"]);
        let mut cmd = Command::new("ffmpeg");
        Encoder::Software.encoding_options(&mut cmd);
        assert_eq!(cmd.as_std().get_args().count(), 0);
    }

    #[test]
    fn scale_vt_detection_matches_the_filter_name_not_description() {
        assert!(has_filter(" ... scale_vt V->V Scale VideoToolbox frames", "scale_vt"));
        assert!(!has_filter(" ... scale V->V mentions scale_vt", "scale_vt"));
        assert!(!has_filter(" ... scale_vt_other V->V Scale", "scale_vt"));
    }

    #[test]
    fn adaptive_policy_defaults_to_apple_and_respects_override() {
        assert!(adaptive_enabled(None, true));
        assert!(!adaptive_enabled(None, false));
        assert!(!adaptive_enabled(Some("false"), true));
        assert!(adaptive_enabled(Some("true"), false));
    }

    #[test]
    fn selection_falls_back_when_device_is_unavailable() {
        assert_eq!(select(&[], "auto"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "nvenc"), Encoder::Software);
        assert_eq!(select(&[Encoder::Vaapi], "auto"), Encoder::Vaapi);
        assert_eq!(select(&[Encoder::Vaapi], "software"), Encoder::Software);
    }
}
