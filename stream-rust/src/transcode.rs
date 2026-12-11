//! One bounded software HLS job. Output is private until a session owns it.
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Arc;
use std::time::Duration;

use tokio::process::Command;
use tokio::sync::{Semaphore, watch};

pub struct HlsJob {
    pub dir: PathBuf,
    stop: watch::Sender<bool>,

}

impl Drop for HlsJob {
    fn drop(&mut self) {
        let _ = self.stop.send(true);
    }
}

pub async fn start(
    slots: Arc<Semaphore>,
    input: &Path,
    height: i32,
    bitrate: i64,
    copy_video: bool,
    encoder: crate::hardware::Encoder,
    hevc: bool,
    tone_map: bool,
) -> anyhow::Result<Arc<HlsJob>> {
    let permit = slots.try_acquire_owned()?;
    if !copy_video {
    match height {
        360 | 480 | 720 | 1080 => height,
        _ => anyhow::bail!("unsupported HLS height"),
    };
    if !(500_000..=12_000_000).contains(&bitrate) {
        anyhow::bail!("unsupported HLS bitrate");
    }
    } else if height != 0 || bitrate != 0 {
        anyhow::bail!("quality options are not valid for remux");
    }
    let limit = cache_limit()?;
    let base = PathBuf::from("/transcode");
    tokio::fs::create_dir_all(&base).await?;
    let dir = base.join(uuid::Uuid::new_v4().simple().to_string());
    tokio::fs::create_dir(&dir).await?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        tokio::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700)).await?;
    }
    let mut command = Command::new("ffmpeg");
    command
        .kill_on_drop(true)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .args(["-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file"]);
    if !copy_video { encoder.init(&mut command); }
    command.arg("-i").arg(input)
        .args(["-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-map_metadata", "-1"])
        ;
    if copy_video {
        command.args(["-c:v", "copy"]);
    } else {
        command.args(["-c:v", encoder.codec(hevc)]);
        if hevc {
            command.args(["-tag:v", "hvc1"]);
            if encoder == crate::hardware::Encoder::Software {
                command.args(["-x265-params", "pools=2:frame-threads=2"]);
            }
        }
        if encoder == crate::hardware::Encoder::Software { command.args(["-preset", "veryfast"]); }
        command
        .arg("-vf").arg(video_filter(encoder, height, tone_map))
        .arg("-b:v").arg(bitrate.to_string())
        .arg("-maxrate").arg(bitrate.to_string())
        .arg("-bufsize").arg((bitrate * 2).to_string())
        .args(["-threads", "2", "-force_key_frames", "expr:gte(t,n_forced*4)"]);
    }
    command
        .args(["-c:a", "aac", "-b:a", "128k", "-ac", "2"])
        .args(["-f", "hls", "-hls_time", "4", "-hls_list_size", "0",
            "-hls_playlist_type", "event", "-hls_flags", "temp_file+independent_segments"])
        .arg("-hls_segment_filename").arg(dir.join(if hevc { "seg-%06d.m4s" } else { "seg-%06d.ts" }))
        ;
    if hevc {
        command.args(["-hls_segment_type", "fmp4", "-hls_fmp4_init_filename", "init.mp4"]);
    }
    command.arg(dir.join("index.m3u8"));
    let mut child = match command.spawn() {
        Ok(child) => child,
        Err(err) => {
            let _ = tokio::fs::remove_dir_all(&dir).await;
            return Err(err.into());
        }
    };
    let (stop, mut stopped) = watch::channel(false);
    let work_dir = dir.clone();
    tokio::spawn(async move {
        let _permit = permit;
        // Bound runtime and output footprint. The event playlist retains
        // earlier segments, so the first implementation is not unlimited.
        let deadline = tokio::time::sleep(Duration::from_secs(4 * 3600));
        tokio::pin!(deadline);
        let mut tick = tokio::time::interval(Duration::from_secs(2));
        loop {
            tokio::select! {
                _ = stopped.changed() => break,
                _ = &mut deadline => break,
                result = child.wait() => {
                    if result.is_ok_and(|status| status.success()) {
                        tokio::select! {
                            _ = stopped.changed() => {},
                            _ = &mut deadline => {},
                        }
                    }
                    break;
                }
                _ = tick.tick() => {
                    let mut total = 0u64;
                    if let Ok(mut entries) = tokio::fs::read_dir(&work_dir).await {
                        while let Ok(Some(entry)) = entries.next_entry().await {
                            if let Ok(meta) = entry.metadata().await {
                                total = total.saturating_add(meta.len());
                            }
                        }
                    }
                    if total > limit {
                        tracing::warn!("HLS cache budget exceeded");
                        break;
                    }
                }
            }
        }
        let _ = child.kill().await;
        let _ = child.wait().await;
        let _ = tokio::fs::remove_dir_all(&work_dir).await;
    });
    Ok(Arc::new(HlsJob { dir, stop }))
}

// The cache budget is an operator setting, not a client request.
fn cache_limit() -> anyhow::Result<u64> {
    let gib = match std::env::var("LARTHECA_TRANSCODE_CACHE_GIB") {
        Ok(value) => value.parse::<u64>()?,
        Err(std::env::VarError::NotPresent) => 8,
        Err(err) => return Err(err.into()),
    };
    if !(1..=64).contains(&gib) {
        anyhow::bail!("transcode cache budget must be between 1 and 64 GiB");
    }
    Ok(gib << 30)
}

fn video_filter(encoder: crate::hardware::Encoder, height: i32, tone_map: bool) -> String {
    let scale = format!("scale=-2:min(ih\\,{height})");
    if tone_map {
        format!("zscale=transfer=linear:npl=100,format=gbrpf32le,zscale=primaries=bt709,tonemap=tonemap=hable:desat=2,zscale=transfer=bt709:matrix=bt709:range=limited,{scale},format=yuv420p")
    } else {
        encoder.filter(&scale)
    }
}

pub fn valid_segment(name: &str) -> bool {
    name.starts_with("seg-") && (name.len() == 13 && name.ends_with(".ts")
        || name.len() == 14 && name.ends_with(".m4s"))
        && name.as_bytes()[4..10].iter().all(u8::is_ascii_digit)
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn only_generated_segment_names_are_allowed() {
        assert!(valid_segment("seg-000001.ts"));
        for name in ["../secret.ts", "seg-00001.ts", "index.m3u8", "seg-000001.ts.tmp"] {
            assert!(!valid_segment(name));
        }
    }
}
