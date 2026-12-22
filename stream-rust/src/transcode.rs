//! One bounded HLS job. Assets are private until the first playlist is ready.
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

const STARTUP_TIMEOUT: Duration = Duration::from_secs(60);

use tokio::process::Command;
use tokio::sync::{Semaphore, watch};

pub struct HlsJob {
    pub dir: PathBuf,
    stop: watch::Sender<bool>,
    ready: Arc<AtomicBool>,
    ended: Arc<AtomicBool>,
}

impl HlsJob {
    pub fn is_ready(&self) -> bool {
        self.ready.load(Ordering::Acquire)
    }

    pub fn is_ended(&self) -> bool {
        self.ended.load(Ordering::Acquire)
    }
}

impl Drop for HlsJob {
    fn drop(&mut self) {
        let _ = self.stop.send(true);
    }
}

#[derive(Clone, Copy)]
pub struct HlsOptions {
    pub height: i32,
    pub bitrate: i64,
    pub copy_video: bool,
    pub encoder: crate::hardware::Encoder,
    pub hevc: bool,
    pub adaptive: bool,
    pub tone_map: bool,
    pub gpu_tone_map: bool,
    pub dynamic_tone_map: bool,
    pub apple_decode: bool,
    pub apple_surfaces: bool,
    pub audio_stream_index: Option<i32>,
    pub subtitle_stream_index: Option<i32>,
    pub bitmap_subtitle_index: Option<i32>,
    pub start_position_ms: i64,
}

pub async fn start(
    slots: Arc<Semaphore>,
    input: &Path,
    options: HlsOptions,
) -> anyhow::Result<Arc<HlsJob>> {
    let HlsOptions { height, bitrate, copy_video, .. } = options;
    let permit = slots.try_acquire_owned()?;
    if options.apple_surfaces && !options.apple_decode {
        anyhow::bail!("Apple surface scaling requires hardware decoding");
    }
    if options.apple_decode && (copy_video || options.tone_map || options.bitmap_subtitle_index.is_some() || options.encoder != crate::hardware::Encoder::VideoToolbox) {
        anyhow::bail!("unsupported Apple hardware decoding options");
    }
    if options.dynamic_tone_map && (!options.tone_map || options.gpu_tone_map || copy_video || options.encoder != crate::hardware::Encoder::Software) {
        anyhow::bail!("unsupported dynamic HDR options");
    }
    if options.bitmap_subtitle_index.is_some() && (copy_video || options.adaptive || options.tone_map || options.start_position_ms != 0 || options.subtitle_stream_index.is_some()) {
        anyhow::bail!("unsupported bitmap subtitle options");
    }
    if options.adaptive && (options.copy_video || height < 480 || bitrate < 1_500_000) {
        anyhow::bail!("unsupported adaptive HLS options");
    }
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
    let base = transcode_dir()?;
    tokio::fs::create_dir_all(&base).await?;
    let dir = base.join(uuid::Uuid::new_v4().simple().to_string());
    tokio::fs::create_dir(&dir).await?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        if let Err(err) = tokio::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700)).await {
            let _ = tokio::fs::remove_dir_all(&dir).await;
            return Err(err.into());
        }
    }
    if let Some(index) = options.subtitle_stream_index {
        if let Err(err) = extract_subtitle(input, &dir, index, options.start_position_ms).await {
            let _ = tokio::fs::remove_dir_all(&dir).await;
            return Err(err);
        }
    }
    let mut command = hls_command(input, &dir, options);
    let mut child = match command.spawn() {
        Ok(child) => child,
        Err(err) => {
            let _ = tokio::fs::remove_dir_all(&dir).await;
            return Err(err.into());
        }
    };
    let (stop, mut stopped) = watch::channel(false);
    let work_dir = dir.clone();
    let input = input.to_path_buf();
    let ready = Arc::new(AtomicBool::new(false));
    let published = Arc::clone(&ready);
    let ended = Arc::new(AtomicBool::new(false));
    let terminated = Arc::clone(&ended);
    tokio::spawn(async move {
        let mut active_options = options;
        let _permit = permit;
        // Bound runtime and output footprint. The event playlist retains
        // earlier segments, so the first implementation is not unlimited.
        let deadline = tokio::time::sleep(Duration::from_secs(4 * 3600));
        tokio::pin!(deadline);
        let mut tick = tokio::time::interval(Duration::from_secs(2));
        let mut attempt_started = tokio::time::Instant::now();
        loop {
            tokio::select! {
                _ = stopped.changed() => break,
                _ = &mut deadline => break,
                result = child.wait() => {
                    match result {
                        Ok(status) if status.success() && (!active_options.adaptive || adaptive_alignment(&work_dir, true).await == Alignment::Aligned) => {
                            // A short job can finish between cache checks.
                            // Validate its final footprint before retaining it.
                            if !within_cache_budget(&work_dir, limit).await {
                                tracing::warn!("HLS final cache budget exceeded or unreadable");
                                break;
                            }
                            if published.load(Ordering::Acquire) || publish_playlist_if_ready(&work_dir, active_options).await {
                                if !within_cache_budget(&work_dir, limit).await {
                                    break;
                                }
                                published.store(true, Ordering::Release);
                                tokio::select! {
                                    _ = stopped.changed() => {},
                                    _ = &mut deadline => {},
                                }
                            }
                            break;
                        }
                        Ok(_) if can_retry_in_software(active_options, published.load(Ordering::Acquire)) => {
                            // No asset has been exposed yet; discard the entire failed
                            // attempt before changing encoder. Never switch mid-stream.
                            tracing::warn!(encoder = ?active_options.encoder, "HLS hardware startup failed");
                            active_options = fallback_options(active_options);
                            tracing::info!(encoder = ?active_options.encoder, gpu_tone_map = active_options.gpu_tone_map, apple_decode = active_options.apple_decode, apple_surfaces = active_options.apple_surfaces, "retrying HLS startup");
                            if clear_output(&work_dir).await.is_err() {
                                break;
                            }
                            if *stopped.borrow() {
                                break;
                            }
                            match hls_command(&input, &work_dir, active_options).spawn() {
                                Ok(retry) => {
                                    child = retry;
                                    attempt_started = tokio::time::Instant::now();
                                }
                                Err(_) => break,
                            }
                        }
                        _ => break,
                    }
                }
                _ = tick.tick() => {
                    if !within_cache_budget(&work_dir, limit).await {
                        tracing::warn!("HLS cache budget exceeded or unreadable");
                        break;
                    }
                    if active_options.adaptive && published.load(Ordering::Acquire)
                        && adaptive_alignment(&work_dir, false).await == Alignment::Misaligned {
                        tracing::warn!("HLS renditions lost alignment after publication");
                        break;
                    }
                    if !published.load(Ordering::Acquire) && publish_playlist_if_ready(&work_dir, active_options).await {
                        published.store(true, Ordering::Release);
                    }
                    if startup_expired(attempt_started.elapsed(), published.load(Ordering::Acquire)) {
                        tracing::warn!(encoder = ?active_options.encoder, "HLS startup timed out before publication");
                        // Stop the previous process before removing its output.
                        // A failed kill must never leave competing writers.
                        if child.kill().await.is_err() && child.try_wait().ok().flatten().is_none() {
                            break;
                        }
                        if child.wait().await.is_err() {
                            break;
                        }
                        if !can_retry_in_software(active_options, false) || *stopped.borrow() {
                            break;
                        }
                        active_options = fallback_options(active_options);
                        if clear_output(&work_dir).await.is_err() {
                            break;
                        }
                        match hls_command(&input, &work_dir, active_options).spawn() {
                            Ok(retry) => {
                                child = retry;
                                attempt_started = tokio::time::Instant::now();
                            }
                            Err(_) => break,
                        }
                    }
                }
            }
        }
        terminated.store(true, Ordering::Release);
        let _ = child.kill().await;
        let _ = child.wait().await;
        let _ = tokio::fs::remove_dir_all(&work_dir).await;
    });
    Ok(Arc::new(HlsJob { dir, stop, ready, ended }))
}

async fn within_cache_budget(dir: &Path, limit: u64) -> bool {
    let Ok(mut entries) = tokio::fs::read_dir(dir).await else {
        return false;
    };
    let mut total = 0u64;
    loop {
        match entries.next_entry().await {
            Ok(Some(entry)) => {
                match tokio::fs::symlink_metadata(entry.path()).await {
                    Ok(meta) if meta.is_file() => {
                        total = total.saturating_add(meta.len());
                        if total > limit {
                            return false;
                        }
                    }
                    // FFmpeg atomically renames temporary files.
                    Err(err) if err.kind() == std::io::ErrorKind::NotFound => {}
                    _ => return false,
                }
            }
            Ok(None) => return true,
            Err(_) => return false,
        }
    }
}

fn startup_expired(elapsed: Duration, published: bool) -> bool {
    !published && elapsed >= STARTUP_TIMEOUT
}

fn can_retry_in_software(options: HlsOptions, published: bool) -> bool {
    !published && !options.copy_video && (options.dynamic_tone_map || options.encoder != crate::hardware::Encoder::Software)
}

fn fallback_options(mut options: HlsOptions) -> HlsOptions {
    if options.apple_surfaces {
        // Retry without the surface scaler, retaining hardware decode/encode.
        options.apple_surfaces = false;
    } else if options.apple_decode {
        // Retry with software decoding, preserving the hardware encoder.
        options.apple_decode = false;
    } else if options.dynamic_tone_map {
        // Service allows this path only with a known compatible base layer.
        options.dynamic_tone_map = false;
    } else if options.gpu_tone_map {
        // Keep hardware encoding if only the HDR filter failed.
        options.gpu_tone_map = false;
    } else {
        options.encoder = crate::hardware::Encoder::Software;
    }
    options
}

async fn playlist_ready(dir: &Path) -> bool {
    tokio::fs::symlink_metadata(dir.join("index.m3u8"))
        .await
        .is_ok_and(|meta| meta.is_file() && meta.len() > 0)
}

async fn clear_output(dir: &Path) -> std::io::Result<()> {
    let mut entries = tokio::fs::read_dir(dir).await?;
    while let Some(entry) = entries.next_entry().await? {
        if entry.file_name() != "subtitles.vtt" {
            tokio::fs::remove_file(entry.path()).await?;
        }
    }
    Ok(())
}

const SUBTITLE_LIMIT: u64 = 16 * 1024 * 1024;

async fn extract_subtitle(input: &Path, dir: &Path, index: i32, start_position_ms: i64) -> anyhow::Result<()> {
    let output = dir.join("subtitles.vtt");
    let mut command = Command::new("ffmpeg");
    command.kill_on_drop(true).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null())
        .args(["-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file", "-i"])
        .arg(input)
        .arg("-map").arg(format!("0:{index}"))
        .args(["-vn", "-an", "-dn", "-map_metadata", "-1", "-c:s", "webvtt", "-f", "webvtt", "-fs"])
        .arg(SUBTITLE_LIMIT.to_string())
        .arg(&output);
    let status = tokio::time::timeout(Duration::from_secs(10), command.status()).await??;
    if !status.success() {
        anyhow::bail!("subtitle extraction failed");
    }
    let meta = tokio::fs::symlink_metadata(&output).await?;
    if !meta.is_file() || meta.len() >= SUBTITLE_LIMIT {
        anyhow::bail!("subtitle output too large");
    }
    if start_position_ms > 0 {
        let raw = tokio::fs::read_to_string(&output).await?;
        let shifted = shift_webvtt(&raw, start_position_ms as u64)?;
        if shifted.len() as u64 >= SUBTITLE_LIMIT {
            anyhow::bail!("shifted subtitle output too large");
        }
        tokio::fs::write(&output, shifted).await?;
    }
    Ok(())
}

// FFmpeg emits MM:SS.mmm or HH:MM:SS.mmm. Use integer milliseconds
// to avoid rounding errors, and reject malformed timing instead of desyncing.
fn vtt_timestamp(value: &str) -> Option<u64> {
    let (whole, millis) = value.split_once('.')?;
    if millis.len() != 3 || !millis.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    let parts: Vec<_> = whole.split(':').collect();
    let (hours, minutes, seconds) = match parts.as_slice() {
        [m, s] => ("0", *m, *s),
        [h, m, s] => (*h, *m, *s),
        _ => return None,
    };
    if hours.is_empty() || minutes.len() != 2 || seconds.len() != 2
        || ![hours, minutes, seconds].iter().all(|p| p.bytes().all(|b| b.is_ascii_digit())) {
        return None;
    }
    let h: u64 = hours.parse().ok()?;
    let m: u64 = minutes.parse().ok()?;
    let s: u64 = seconds.parse().ok()?;
    if m >= 60 || s >= 60 {
        return None;
    }
    h.checked_mul(3_600_000)?
        .checked_add(m * 60_000 + s * 1000 + millis.parse::<u64>().ok()?)
}

fn format_vtt_timestamp(ms: u64) -> String {
    format!("{:02}:{:02}:{:02}.{:03}", ms / 3_600_000, ms / 60_000 % 60, ms / 1000 % 60, ms % 1000)
}

fn shift_webvtt(raw: &str, offset: u64) -> anyhow::Result<String> {
    let normalized = raw.replace("\r\n", "\n");
    let mut blocks = normalized.trim_end().split("\n\n");
    let header = blocks.next().unwrap_or_default();
    if header.trim() != "WEBVTT" {
        anyhow::bail!("unsupported WebVTT header");
    }
    let mut output = String::from("WEBVTT\n\n");
    for block in blocks {
        let block = block.trim_matches('\n');
        if block.is_empty() {
            continue;
        }
        let mut lines = block.lines();
        let first = lines.next().unwrap_or_default();
        if first == "NOTE" || first.starts_with("NOTE ") || first.starts_with("NOTE\t") {
            continue;
        }
        if matches!(first, "STYLE" | "REGION") {
            output.push_str(block);
            output.push_str("\n\n");
            continue;
        }
        let (identifier, timing) = if first.contains(" --> ") {
            (None, first)
        } else {
            (Some(first), lines.next().unwrap_or_default())
        };
        let (start, rest) = timing.split_once(" --> ").ok_or_else(|| anyhow::anyhow!("invalid WebVTT timing"))?;
        let end_at = rest.find(char::is_whitespace).unwrap_or(rest.len());
        let start = vtt_timestamp(start.trim()).ok_or_else(|| anyhow::anyhow!("invalid WebVTT start"))?;
        let end = vtt_timestamp(&rest[..end_at]).ok_or_else(|| anyhow::anyhow!("invalid WebVTT end"))?;
        if end <= start {
            anyhow::bail!("invalid WebVTT cue range");
        }
        if end <= offset {
            continue;
        }
        if let Some(id) = identifier {
            output.push_str(id);
            output.push('\n');
        }
        output.push_str(&format_vtt_timestamp(start.saturating_sub(offset)));
        output.push_str(" --> ");
        output.push_str(&format_vtt_timestamp(end - offset));
        output.push_str(&rest[end_at..]);
        output.push('\n');
        for line in lines {
            // Inline karaoke timestamps also require retiming. Reject them
            // in resumed sessions rather than deliver mismatched cues.
            if line.split('<').skip(1).any(|tag| tag.as_bytes().first().is_some_and(u8::is_ascii_digit) && tag.contains(':')) {
                anyhow::bail!("inline WebVTT timestamps are unsupported with resume");
            }
            output.push_str(line);
            output.push('\n');
        }
        output.push('\n');
    }
    Ok(output)
}

fn input_decoder(command: &mut Command, options: HlsOptions) {
    if options.apple_surfaces || apple_hdr_surfaces(options) {
        command.args(["-hwaccel:V:0", "videotoolbox", "-hwaccel_output_format:V:0", "videotoolbox_vld"]);
    } else if options.apple_decode {
        command.args(["-hwaccel:V:0", "videotoolbox"]);
    }
}

fn apple_hdr_surfaces(options: HlsOptions) -> bool {
    options.encoder == crate::hardware::Encoder::VideoToolbox && options.tone_map && options.gpu_tone_map
}

fn hls_command(input: &Path, dir: &Path, options: HlsOptions) -> Command {
    if options.adaptive {
        return adaptive_command(input, dir, options);
    }
    let HlsOptions { height, bitrate, copy_video, encoder, hevc, tone_map, audio_stream_index, start_position_ms, bitmap_subtitle_index, .. } = options;
    let mut command = Command::new("ffmpeg");
    command
        .kill_on_drop(true)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .args(["-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file"]);
    if !copy_video { init_pipeline(&mut command, options); }
    let audio_map = audio_stream_index.map_or_else(|| "0:a:0?".to_string(), |index| format!("0:{index}"));
    if start_position_ms > 0 {
        // FFmpeg input seeking is accurate when decoding and re-encoding.
        command.arg("-ss").arg(format!("{}.{:03}", start_position_ms / 1000, start_position_ms % 1000));
    }
    input_decoder(&mut command, options);
    command.arg("-i").arg(input);
    if let Some(index) = bitmap_subtitle_index {
        let filter = pipeline_filter(encoder, height, false, false);
        command.arg("-filter_complex")
            .arg(format!("[0:V:0][0:{index}]overlay=eof_action=pass:shortest=0,{filter}[burned]"))
            .args(["-map", "[burned]"]);
    } else {
        command.args(["-map", "0:V:0"]);
    }
    command.arg("-map")
        .arg(audio_map)
        .args(["-sn", "-dn", "-map_metadata", "-1"]);
    if copy_video {
        command.args(["-c:v", "copy"]);
    } else {
        command.args(["-c:v", encoder.codec(hevc)]);
        encoder.encoding_options(&mut command);
        if hevc {
            command.args(["-tag:v", "hvc1"]);
            if encoder == crate::hardware::Encoder::Software {
                command.args(["-x265-params", "pools=2:frame-threads=2"]);
            }
        }
        if encoder == crate::hardware::Encoder::Software { command.args(["-preset", "veryfast"]); }
        if bitmap_subtitle_index.is_none() {
            command.arg("-vf").arg(output_filter(options, height));
        }
        command.arg("-b:v").arg(bitrate.to_string())
        .arg("-maxrate").arg(bitrate.to_string())
        .arg("-bufsize").arg((bitrate * 2).to_string())
        .args(["-threads", "2", "-force_key_frames", "expr:gte(t,n_forced*4)"]);
    }
    if tone_map && !copy_video {
        // Explicit SDR signalling in the encoded bitstream and container.
        command.args([
            "-color_primaries", "bt709", "-color_trc", "bt709",
            "-colorspace", "bt709", "-color_range", "tv",
        ]);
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
    command
}

fn low_bitrate(options: HlsOptions) -> i64 {
    800_000.min(options.bitrate / 2)
}

fn adaptive_command(input: &Path, dir: &Path, options: HlsOptions) -> Command {
    let mut command = Command::new("ffmpeg");
    command.kill_on_drop(true).stdin(Stdio::null()).stdout(Stdio::null()).stderr(Stdio::null())
        .args(["-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file"]);
    init_pipeline(&mut command, options);
    if options.start_position_ms > 0 {
        command.arg("-ss").arg(format!("{}.{:03}", options.start_position_ms / 1000, options.start_position_ms % 1000));
    }
    input_decoder(&mut command, options);
    command.arg("-i").arg(input);
    let audio_map = options.audio_stream_index.map_or_else(|| "0:a:0?".to_string(), |index| format!("0:{index}"));
    // Both outputs share one FFmpeg process, decoder, slot and cache budget.
    // Closed GOPs and identical forced keyframe times align the renditions.
    for (name, height, bitrate) in [("low", 360, low_bitrate(options)), ("high", options.height, options.bitrate)] {
        command.args(["-map", "0:V:0", "-map"]).arg(&audio_map)
            .args(["-sn", "-dn", "-map_metadata", "-1", "-c:v", options.encoder.codec(options.hevc), "-vf"])
            .arg(output_filter(options, height))
            .arg("-b:v").arg(bitrate.to_string())
            .arg("-maxrate").arg(bitrate.to_string())
            .arg("-bufsize").arg((bitrate * 2).to_string())
            .args(["-threads", "2", "-flags", "+cgop"]);
        use crate::hardware::Encoder;
        match options.encoder {
            Encoder::Software => {
                command.args(["-preset", "veryfast"]);
                if options.hevc {
                    command.args(["-x265-params", "pools=2:frame-threads=2:open-gop=0:scenecut=0"]);
                } else {
                    command.args(["-sc_threshold", "0"]);
                }
            }
            Encoder::Nvenc => {
                command.args(["-bf", "0", "-forced-idr", "1", "-no-scenecut", "1"]);
            }
            Encoder::Qsv => {
                command.args(["-bf", "0", "-forced_idr", "1", "-adaptive_i", "0"]);
            }
            Encoder::Vaapi => {
                command.args(["-bf", "0", "-idr_interval", "0"]);
            }
            Encoder::VideoToolbox => {
                options.encoder.encoding_options(&mut command);
                command.args(["-bf", "0"]);
            }
        }
        if options.hevc {
            command.args(["-tag:v", "hvc1"]);
        }
        command.args(["-force_key_frames", "expr:gte(t,n_forced*4)"]);
        if options.tone_map {
            command.args(["-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709", "-color_range", "tv"]);
        }
        command.args(["-c:a", "aac", "-b:a", "128k", "-ac", "2", "-f", "hls", "-hls_time", "4", "-hls_list_size", "0",
            "-hls_playlist_type", "event", "-hls_flags", "temp_file+independent_segments"]);
        let ext = if options.hevc { "m4s" } else { "ts" };
        if options.hevc {
            command.args(["-hls_segment_type", "fmp4", "-hls_fmp4_init_filename"])
                .arg(format!("{name}-init.mp4"));
        }
        command.arg("-hls_segment_filename")
            .arg(dir.join(format!("{name}-seg-%06d.{ext}")))
            .arg(dir.join(format!("{name}.m3u8")));
    }
    command
}

async fn publish_playlist_if_ready(dir: &Path, options: HlsOptions) -> bool {
    if !options.adaptive {
        return playlist_ready(dir).await;
    }
    if adaptive_alignment(dir, false).await != Alignment::Aligned {
        return false;
    }
    for name in ["low", "high"] {
        let path = dir.join(format!("{name}.m3u8"));
        if !tokio::fs::symlink_metadata(path).await.is_ok_and(|m| m.is_file() && m.len() > 0) {
            return false;
        }
        if options.hevc && !tokio::fs::symlink_metadata(dir.join(format!("{name}-init.mp4"))).await
            .is_ok_and(|m| m.is_file() && m.len() > 0) {
            return false;
        }
    }
    // Budget estimates include AAC and container overhead. Exact peak
    // bandwidth may vary with source content and encoder rate control.
    let bandwidth = |video: i64| (video + 128_000) * 13 / 10;
    let version = if options.hevc { 7 } else { 6 };
    let master = format!("#EXTM3U\n#EXT-X-VERSION:{version}\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-STREAM-INF:BANDWIDTH={}\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH={}\nhigh.m3u8\n", bandwidth(low_bitrate(options)), bandwidth(options.bitrate));
    tokio::fs::write(dir.join("index.m3u8"), master).await.is_ok()
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Alignment {
    Pending,
    Aligned,
    Misaligned,
}

// Compare the common prefix: one encoder may be a little ahead of the other.
// At completion the full segment count must match as well. Durations are
// checked to 1 ms; this is a guard, not a proof of decoder switching quality.
fn compare_durations(low: &[f64], high: &[f64], finished: bool) -> Alignment {
    if low.is_empty() || high.is_empty() {
        return if finished { Alignment::Misaligned } else { Alignment::Pending };
    }
    if (finished && low.len() != high.len()) || low.iter().zip(high).any(|(a, b)| {
        !a.is_finite() || !b.is_finite() || *a <= 0.0 || *b <= 0.0 || (a - b).abs() > 0.001
    }) {
        return Alignment::Misaligned;
    }
    Alignment::Aligned
}

async fn adaptive_alignment(dir: &Path, finished: bool) -> Alignment {
    async fn durations(path: &Path) -> Option<Vec<f64>> {
        let meta = tokio::fs::symlink_metadata(path).await.ok()?;
        if !meta.is_file() || meta.len() > 1024 * 1024 {
            return None;
        }
        let raw = tokio::fs::read_to_string(path).await.ok()?;
        if raw.lines().next() != Some("#EXTM3U") {
            return None;
        }
        raw.lines().filter_map(|line| line.strip_prefix("#EXTINF:"))
            .map(|value| value.split_once(',')?.0.parse::<f64>().ok())
            .collect()
    }
    match (durations(&dir.join("low.m3u8")).await, durations(&dir.join("high.m3u8")).await) {
        (Some(low), Some(high)) => compare_durations(&low, &high, finished),
        _ if finished => Alignment::Misaligned,
        _ => Alignment::Pending,
    }
}

pub fn variant_playlist(name: &str) -> bool {
    matches!(name, "low.m3u8" | "high.m3u8")
}

pub fn valid_hls_asset(name: &str) -> bool {
    matches!(name, "index.m3u8" | "init.mp4" | "low-init.mp4" | "high-init.mp4" | "subtitles.vtt")
        || variant_playlist(name) || valid_segment(name)
}

fn transcode_dir() -> anyhow::Result<PathBuf> {
    let path = std::env::var_os("LARTHECA_TRANSCODE_DIR")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("/transcode"));
    validate_transcode_dir(path)
}

fn validate_transcode_dir(path: PathBuf) -> anyhow::Result<PathBuf> {
    if !path.is_absolute() || path.parent().is_none() {
        anyhow::bail!("transcode directory must be an absolute non-root path");
    }
    Ok(path)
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

fn init_pipeline(command: &mut Command, options: HlsOptions) {
    if options.dynamic_tone_map {
        command.args(["-init_hw_device", "vulkan=tm", "-filter_hw_device", "tm"]);
    } else {
        options.encoder.init_pipeline(command, options.gpu_tone_map);
    }
}

fn output_filter(options: HlsOptions, height: i32) -> String {
    // Explicit even dimensions, capped at source height. scale_vt accepts
    // dimension expressions and keeps the source hardware surface format.
    let apple_scale = || format!("scale_vt=w=trunc(iw*min(ih\\,{height})/ih/2)*2:h=trunc(min(ih\\,{height})/2)*2");
    if apple_hdr_surfaces(options) {
        // VTPixelTransferSession converts color on device. HDR HEVC normally
        // decodes to P010; download and reduce to 8-bit limited-range SDR
        // for H.264 and HEVC clients. Unsupported surfaces fail into CPU HDR.
        return format!("{}:color_matrix=bt709:color_primaries=bt709:color_transfer=bt709,hwdownload,format=p010le,scale=in_range=auto:out_range=tv,format=nv12,sidedata=mode=delete", apple_scale());
    }
    if options.apple_surfaces {
        // Pass VideoToolbox frames directly to the hardware encoder.
        return apple_scale();
    }
    if options.dynamic_tone_map {
        return format!("format=yuv420p10le,hwupload,libplacebo=format=yuv420p:colorspace=bt709:color_primaries=bt709:color_trc=bt709:range=tv:apply_dolbyvision=1:tonemapping=auto:peak_detect=1,hwdownload,format=yuv420p,sidedata=mode=delete,scale=-2:min(ih\\,{height})");
    }
    pipeline_filter(options.encoder, height, options.tone_map, options.gpu_tone_map)
}

fn pipeline_filter(encoder: crate::hardware::Encoder, height: i32, tone_map: bool, gpu_tone_map: bool) -> String {
    if tone_map && gpu_tone_map {
        let scale = format!("scale=-2:min(ih\\,{height})");
        if let Some(filter) = encoder.tone_map_filter(&scale) {
            return filter;
        }
    }
    video_filter(encoder, height, tone_map)
}

fn video_filter(encoder: crate::hardware::Encoder, height: i32, tone_map: bool) -> String {
    let scale = format!("scale=-2:min(ih\\,{height})");
    if tone_map {
        // Tone mapping stays on the CPU; the encoder chooses the final
        // pixel format and uploads SDR frames when required.
        encoder.filter(&format!("zscale=transfer=linear:npl=100,format=gbrpf32le,zscale=primaries=bt709,tonemap=tonemap=hable:desat=2,zscale=transfer=bt709:matrix=bt709:range=limited,sidedata=mode=delete,{scale}"))
    } else {
        encoder.filter(&scale)
    }
}

pub fn valid_segment(name: &str) -> bool {
    if let Some(segment) = name.strip_prefix("low-").or_else(|| name.strip_prefix("high-")) {
        return valid_plain_segment(segment);
    }
    valid_plain_segment(name)
}

fn valid_plain_segment(name: &str) -> bool {
    name.starts_with("seg-") && (name.len() == 13 && name.ends_with(".ts")
        || name.len() == 14 && name.ends_with(".m4s"))
        && name.as_bytes()[4..10].iter().all(u8::is_ascii_digit)
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn resumed_subtitles_drop_old_cues_and_clip_overlapping_ones() {
        let raw = "WEBVTT\n\n00:00.000 --> 00:01.000\nOld\n\nid\n00:01.000 --> 00:04.000 line:90%\nOverlap\n\n00:05.000 --> 00:06.000\nLater\n";
        let shifted = shift_webvtt(raw, 2000).unwrap();
        assert!(!shifted.contains("Old"));
        assert!(shifted.contains("id\n00:00:00.000 --> 00:00:02.000 line:90%\nOverlap"));
        assert!(shifted.contains("00:00:03.000 --> 00:00:04.000\nLater"));
        assert_eq!(vtt_timestamp("01:02:03.456"), Some(3_723_456));
        assert!(shift_webvtt("WEBVTT\n\ninvalid\ntext", 1000).is_err());
        assert!(shift_webvtt("WEBVTT\n\n00:01.000 --> 00:03.000\n<00:02.000>Text", 1000).is_err());
    }

    #[tokio::test]
    async fn cache_budget_counts_both_variants_and_subtitles() {
        let temp = tempfile::tempdir().unwrap();
        let dir = temp.path();
        tokio::fs::write(dir.join("low-seg-000001.ts"), [0; 20]).await.unwrap();
        tokio::fs::write(dir.join("high-seg-000001.ts"), [0; 30]).await.unwrap();
        tokio::fs::write(dir.join("subtitles.vtt"), [0; 10]).await.unwrap();
        assert!(within_cache_budget(dir, 60).await);
        assert!(!within_cache_budget(dir, 59).await);
        assert!(!within_cache_budget(&dir.join("missing"), 60).await);
        tokio::fs::create_dir(dir.join("unexpected")).await.unwrap();
        assert!(!within_cache_budget(dir, 1000).await);
    }

    #[tokio::test]
    async fn fallback_discards_partial_output_before_publication() {
        let options = HlsOptions {
            height: 360, bitrate: 800_000, copy_video: false,
            encoder: crate::hardware::Encoder::Nvenc, hevc: true, adaptive: false, tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        assert!(can_retry_in_software(options, false));
        assert!(!can_retry_in_software(options, true));
        assert!(!can_retry_in_software(HlsOptions {
            encoder: crate::hardware::Encoder::Software, ..options
        }, false));
        assert!(!can_retry_in_software(HlsOptions { copy_video: true, ..options }, false));
        let temp = tempfile::tempdir().unwrap();
        let dir = temp.path();
        tokio::fs::write(dir.join("subtitles.vtt"), b"WEBVTT").await.unwrap();
        tokio::fs::write(dir.join("init.mp4"), b"partial").await.unwrap();
        tokio::fs::write(dir.join("seg-000000.m4s.tmp"), b"partial").await.unwrap();
        assert!(!playlist_ready(dir).await);
        clear_output(dir).await.unwrap();
        assert!(dir.is_dir());
        assert!(!dir.join("init.mp4").exists());
        assert!(dir.join("subtitles.vtt").is_file());
        assert!(!dir.join("seg-000000.m4s.tmp").exists());
        tokio::fs::write(dir.join("index.m3u8"), b"#EXTM3U").await.unwrap();
        assert!(playlist_ready(dir).await);
    }

    #[test]
    fn dynamic_hdr_pipeline_can_fall_back_to_static_software() {
        let options = HlsOptions {
            height: 720, bitrate: 3_000_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: true, adaptive: false,
            tone_map: true, gpu_tone_map: false, dynamic_tone_map: true, apple_decode: false, apple_surfaces: false,
            audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        let graph = output_filter(options, 720);
        assert!(graph.contains("libplacebo=") && graph.contains("apply_dolbyvision=1"));
        assert!(graph.contains("hwdownload,format=yuv420p"));
        let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
        assert!(command.as_std().get_args().any(|arg| arg == "vulkan=tm"));
        assert!(can_retry_in_software(options, false));
        assert!(!can_retry_in_software(options, true));
        let fallback = fallback_options(options);
        assert!(output_filter(fallback, 720).contains("zscale=transfer=linear"));
        assert!(!can_retry_in_software(fallback, false));
    }

    #[test]
    fn gpu_tone_mapping_uses_backend_specific_filters_and_bounded_fallback() {
        use crate::hardware::Encoder;
        for (encoder, filter) in [(Encoder::Vaapi, "tonemap_vaapi"), (Encoder::Qsv, "vpp_qsv=tonemap=1"), (Encoder::Nvenc, "tonemap_opencl")] {
            let options = HlsOptions {
                height: 720, bitrate: 3_000_000, copy_video: false,
                encoder, hevc: true, adaptive: false, tone_map: true, gpu_tone_map: true, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false,
                audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
            };
            let graph = pipeline_filter(encoder, 720, true, true);
            assert!(graph.contains(filter) && graph.contains("format=p010le,hwupload"));
            assert!(!graph.contains("zscale=transfer=linear"));
            let hybrid = fallback_options(options);
            assert_eq!(hybrid.encoder, encoder);
            assert!(!hybrid.gpu_tone_map);
            assert!(pipeline_filter(encoder, 720, true, false).contains("zscale=transfer=linear"));
            let cpu = fallback_options(hybrid);
            assert_eq!(cpu.encoder, Encoder::Software);
            assert!(!can_retry_in_software(cpu, false));
            assert!(!can_retry_in_software(options, true));
        }
    }

    #[test]
    fn hdr_filter_matches_encoder_memory_requirements() {
        use crate::hardware::Encoder;
        for encoder in [Encoder::Software, Encoder::Vaapi, Encoder::Qsv, Encoder::Nvenc, Encoder::VideoToolbox] {
            let filter = video_filter(encoder, 720, true);
            assert!(filter.contains("tonemap=tonemap=hable"));
            assert!(filter.contains("transfer=bt709:matrix=bt709:range=limited"));
            let suffix = match encoder {
                Encoder::Software => "format=yuv420p",
                Encoder::Vaapi | Encoder::Qsv => "format=nv12,hwupload",
                Encoder::Nvenc | Encoder::VideoToolbox => "format=nv12",
            };
            assert!(filter.ends_with(suffix));
        }
    }

    #[tokio::test]
    async fn pq_and_hlg_sources_produce_bt709_hls() {
        if !matches!(std::process::Command::new("ffmpeg").arg("-version").output(),
            Ok(output) if output.status.success()) {
            return;
        }
        let temp = tempfile::tempdir().unwrap();
        for transfer in ["smpte2084", "arib-std-b67"] {
            let input = temp.path().join(format!("{transfer}.mkv"));
            let dir = temp.path().join(transfer);
            tokio::fs::create_dir(&dir).await.unwrap();
            let filter = format!("format=yuv420p10le,setparams=range=limited:color_primaries=bt2020:color_trc={transfer}:colorspace=bt2020nc");
            let status = Command::new("ffmpeg")
                .kill_on_drop(true)
                .args(["-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=1", "-vf"])
                .arg(filter)
                .args(["-c:v", "libx265", "-threads", "2", "-x265-params", "pools=1:frame-threads=1"])
                .stderr(Stdio::null())
                .arg(&input).status().await.unwrap();
            assert!(status.success());
            let options = HlsOptions {
                height: 360, bitrate: 800_000, copy_video: false,
                encoder: crate::hardware::Encoder::Software, hevc: false, adaptive: false,
                tone_map: true, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
            };
            let status = tokio::time::timeout(Duration::from_secs(30),
                hls_command(&input, &dir, options).status()).await.unwrap().unwrap();
            assert!(status.success(), "HDR conversion failed for {transfer}");
            let output = Command::new("ffprobe").args(["-v", "error", "-select_streams", "v:0",
                "-show_entries", "stream=color_space,color_transfer,color_primaries,color_range", "-of", "default=nw=1"])
                .arg(dir.join("index.m3u8")).output().await.unwrap();
            assert!(output.status.success());
            let metadata = String::from_utf8_lossy(&output.stdout);
            for expected in ["color_space=bt709", "color_transfer=bt709", "color_primaries=bt709", "color_range=tv"] {
                assert!(metadata.lines().any(|line| line == expected), "{transfer}: {metadata}");
            }
        }
    }

    // Real-device acceptance test. Deliberately run hls_command directly:
    // the production fallback must not turn a failed GPU test into a pass.
    // Require hardware surfaces explicitly in the decoder probe, so an
    // accidental software decode cannot satisfy the hwdownload filter.
    #[tokio::test]
    #[ignore = "requires native macOS, VideoToolbox and a short 8-bit SDR clip"]
    async fn apple_video_matrix() {
        use crate::hardware::Encoder;
        assert!(cfg!(target_os = "macos"), "run this test natively on macOS");
        let input = PathBuf::from(std::env::var_os("LARTHECA_TEST_SDR_SAMPLE")
            .expect("set LARTHECA_TEST_SDR_SAMPLE to a short 8-bit SDR H.264/HEVC clip"));
        let (info, hdr) = crate::probe::probe_with_hdr(Path::new("ffprobe"), &input).await.unwrap();
        assert!(!hdr.is_hdr(), "SDR sample required");
        let video = info.streams.iter().find(|s| s.kind == crate::pb::StreamKind::Video as i32).unwrap();
        assert!(matches!(video.codec.as_str(), "h264" | "hevc"));
        assert!(video.height >= 480 && (4_000..=20_000).contains(&info.duration_ms));
        let mut decoder = Command::new("ffmpeg");
        decoder.kill_on_drop(true).stdin(Stdio::null())
            .args(["-v", "error", "-hwaccel:V:0", "videotoolbox",
                "-hwaccel_output_format:V:0", "videotoolbox_vld", "-i"])
            .arg(&input)
            .args(["-map", "0:V:0", "-an", "-vf", "hwdownload,format=nv12",
                "-frames:v", "16", "-f", "null", "-"]);
        assert!(tokio::time::timeout(Duration::from_secs(30), decoder.status())
            .await.unwrap().unwrap().success(), "VideoToolbox hardware surface test failed");
        let temp = tempfile::tempdir().unwrap();
        for hevc in [false, true] {
            for adaptive in [false, true] {
                let codec = if hevc { "hevc" } else { "h264" };
                let dir = temp.path().join(format!("{codec}-{adaptive}"));
                tokio::fs::create_dir(&dir).await.unwrap();
                let options = HlsOptions {
                    height: 480, bitrate: 1_500_000, copy_video: false,
                    encoder: Encoder::VideoToolbox, hevc, adaptive,
                    tone_map: false, gpu_tone_map: false, dynamic_tone_map: false,
                    apple_decode: true, apple_surfaces: true, audio_stream_index: None, subtitle_stream_index: None,
                    bitmap_subtitle_index: None, start_position_ms: 0,
                };
                let mut cmd = hls_command(&input, &dir, options);
                cmd.stderr(Stdio::inherit());
                assert!(tokio::time::timeout(Duration::from_secs(90), cmd.status())
                    .await.unwrap().unwrap().success(), "{codec} adaptive={adaptive}");
                assert!(publish_playlist_if_ready(&dir, options).await);
                if adaptive {
                    assert_eq!(adaptive_alignment(&dir, true).await, Alignment::Aligned);
                }
                let playlists: &[(&str, i32)] = if adaptive {
                    &[("low.m3u8", 360), ("high.m3u8", 480)]
                } else {
                    &[("index.m3u8", 480)]
                };
                for (playlist, height) in playlists {
                    let output = Command::new("ffprobe").kill_on_drop(true)
                        .args(["-v","error","-select_streams","v:0","-show_entries","stream=codec_name,height,pix_fmt","-of","default=nw=1"])
                        .arg(dir.join(playlist)).output().await.unwrap();
                    assert!(output.status.success());
                    let metadata = String::from_utf8_lossy(&output.stdout);
                    for expected in [format!("codec_name={codec}"), format!("height={height}"), "pix_fmt=yuv420p".into()] {
                        assert!(metadata.lines().any(|line| line == expected), "{codec}: {playlist}: {metadata}");
                    }
                    assert!(Command::new("ffmpeg").kill_on_drop(true)
                        .args(["-v","error","-i"]).arg(dir.join(playlist))
                        .args(["-map","0:v:0","-an","-f","null","-"]).status().await.unwrap().success());
                }
            }
        }
    }

    #[tokio::test]
    #[ignore = "requires a real GPU, compatible drivers and a short HDR sample"]
    async fn hardware_video_matrix() {
        use crate::hardware::Encoder;
        let backend = std::env::var("LARTHECA_TEST_GPU_BACKEND").expect("set LARTHECA_TEST_GPU_BACKEND");
        let encoder = match backend.as_str() {
            "vaapi" => Encoder::Vaapi,
            "qsv" => Encoder::Qsv,
            "nvenc" => Encoder::Nvenc,
            "videotoolbox" => Encoder::VideoToolbox,
            _ => panic!("test backend must be vaapi, qsv, nvenc or videotoolbox"),
        };
        let height: i32 = std::env::var("LARTHECA_TEST_OUTPUT_HEIGHT")
            .unwrap_or_else(|_| "480".to_owned())
            .parse()
            .expect("LARTHECA_TEST_OUTPUT_HEIGHT must be 480, 720 or 1080");
        assert!(matches!(height, 480 | 720 | 1080), "unsupported test output height");
        let pipeline = std::env::var("LARTHECA_TEST_HDR_PIPELINE")
            .unwrap_or_else(|_| "gpu".to_owned());
        assert!(pipeline == "gpu" || (pipeline == "hybrid" && encoder == Encoder::VideoToolbox),
            "hybrid test is supported only with VideoToolbox");
        let gpu_tone_map = pipeline == "gpu";
        let bitrate = match height {
            480 => 1_500_000,
            720 => 3_000_000,
            _ => 6_000_000,
        };
        let input = PathBuf::from(std::env::var_os("LARTHECA_TEST_HDR_SAMPLE")
            .expect("set LARTHECA_TEST_HDR_SAMPLE to a short HDR10 or HLG clip"));
        let (info, hdr) = crate::probe::probe_with_hdr(Path::new("ffprobe"), &input).await.unwrap();
        assert!((4_000..=20_000).contains(&info.duration_ms), "use a 4-20 second clip");
        assert!(info.streams.iter().any(|s| s.kind == crate::pb::StreamKind::Video as i32 && s.height >= height),
            "sample must be at least {height}p");
        assert!(encoder.supports_tone_map(hdr), "sample HDR metadata is not compatible with {backend}: {hdr:?}");
        if encoder == Encoder::VideoToolbox {
            assert!(cfg!(target_os = "macos"), "run Apple HDR testing natively on macOS");
            assert!(info.streams.iter().find(|s| s.kind == crate::pb::StreamKind::Video as i32).is_some_and(|s| s.codec == "hevc"), "Apple HDR sample must be HEVC");
            let input_probe = Command::new("ffprobe")
                .kill_on_drop(true)
                .args(["-v", "error", "-select_streams", "v:0", "-show_entries",
                    "stream=pix_fmt", "-of", "default=nw=1:nk=1"])
                .arg(&input).output().await.unwrap();
            assert!(input_probe.status.success());
            let pixel_format = String::from_utf8_lossy(&input_probe.stdout);
            assert_eq!(pixel_format.trim(), "yuv420p10le", "Apple HDR sample must be 10-bit 4:2:0 HEVC");
        }
        let temp = tempfile::tempdir().unwrap();
        for hevc in [false, true] {
            for adaptive in [false, true] {
                let codec = if hevc { "hevc" } else { "h264" };
                let dir = temp.path().join(format!("{codec}-{adaptive}"));
                tokio::fs::create_dir(&dir).await.unwrap();
                let options = HlsOptions {
                    height,
                    bitrate,
                    copy_video: false,
                    encoder,
                    hevc,
                    adaptive,
                    tone_map: true,
                    gpu_tone_map,
                    dynamic_tone_map: false, apple_decode: false, apple_surfaces: false,
                    audio_stream_index: None,
                    subtitle_stream_index: None,
                    bitmap_subtitle_index: None,
                    start_position_ms: 0,
                };
                let mut cmd = hls_command(&input, &dir, options);
                cmd.stderr(Stdio::inherit());
                let started = std::time::Instant::now();
                let status = tokio::time::timeout(Duration::from_secs(180), cmd.status())
                    .await.expect("HDR command timed out").unwrap();
                let elapsed = started.elapsed().as_secs_f64();
                assert!(status.success(), "{backend}/{pipeline}: {codec}, adaptive={adaptive}");
                println!(
                    "HDR matrix backend={backend} pipeline={pipeline} codec={codec} adaptive={adaptive} height={height} elapsed={elapsed:.2}s speed={:.2}x",
                    info.duration_ms as f64 / 1000.0 / elapsed.max(0.001)
                );
                assert!(publish_playlist_if_ready(&dir, options).await);
                if adaptive {
                    assert_eq!(adaptive_alignment(&dir, true).await, Alignment::Aligned);
                }
                let playlists = if adaptive {
                    vec![("low.m3u8", 360), ("high.m3u8", height)]
                } else {
                    vec![("index.m3u8", height)]
                };
                for (playlist, height) in playlists {
                    let output = Command::new("ffprobe").kill_on_drop(true)
                        .args(["-v", "error", "-select_streams", "v:0", "-show_entries",
                            "stream=codec_name,height,pix_fmt,color_space,color_transfer,color_primaries,color_range",
                            "-of", "default=nw=1"])
                        .arg(dir.join(playlist)).output().await.unwrap();
                    assert!(output.status.success());
                    let metadata = String::from_utf8_lossy(&output.stdout);
                    for expected in [format!("codec_name={codec}"), format!("height={height}"),
                        "color_space=bt709".into(), "color_transfer=bt709".into(),
                        "color_primaries=bt709".into(), "color_range=tv".into()] {
                        assert!(metadata.lines().any(|line| line == expected), "{backend}: {playlist}: {metadata}");
                    }
                    if encoder == Encoder::VideoToolbox {
                        assert!(metadata.lines().any(|line| line == "pix_fmt=yuv420p"), "expected 8-bit SDR output: {metadata}");
                    }
                    // Decode actual video, not just container headers.
                    let status = Command::new("ffmpeg").kill_on_drop(true)
                        .args(["-v", "error", "-i"]).arg(dir.join(playlist))
                        .args(["-map", "0:v:0", "-an", "-f", "null", "-"])
                        .status().await.unwrap();
                    assert!(status.success(), "GPU output failed decoding: {playlist}");
                }
            }
        }
    }

    // Real native load test: exercise the exact HLS command, with no
    // production retry/fallback. Admission limits and HTTP delivery are separate.
    #[tokio::test]
    #[ignore = "requires native macOS and a 20-120 second 4K HDR clip"]
    async fn apple_hdr_concurrent_load() {
        use crate::hardware::Encoder;
        use std::time::Instant;

        assert!(cfg!(target_os = "macos"), "run natively on macOS");
        let input = PathBuf::from(std::env::var_os("LARTHECA_TEST_HDR_SAMPLE")
            .expect("set LARTHECA_TEST_HDR_SAMPLE"));
        let (info, hdr) = crate::probe::probe_with_hdr(Path::new("ffprobe"), &input)
            .await.unwrap();
        assert!((20_000..=120_000).contains(&info.duration_ms), "use a 20-120 second clip");
        assert!(Encoder::VideoToolbox.supports_tone_map(hdr));
        assert!(info.streams.iter().any(|s| s.kind == crate::pb::StreamKind::Video as i32
            && s.codec == "hevc" && s.height == 2160), "4K HEVC HDR input required");
        let probe = Command::new("ffprobe").kill_on_drop(true)
            .args(["-v", "error", "-select_streams", "v:0", "-show_entries",
                "stream=pix_fmt", "-of", "default=nw=1:nk=1"])
            .arg(&input).output().await.unwrap();
        assert!(probe.status.success());
        assert_eq!(String::from_utf8_lossy(&probe.stdout).trim(), "yuv420p10le");

        let max_sessions: usize = std::env::var("LARTHECA_TEST_MAX_SESSIONS")
            .unwrap_or_else(|_| "4".into()).parse().expect("invalid session limit");
        assert!(matches!(max_sessions, 1 | 2 | 4 | 8), "use 1, 2, 4 or 8 sessions");
        let codec = std::env::var("LARTHECA_TEST_LOAD_CODEC").unwrap_or_else(|_| "h264".into());
        assert!(matches!(codec.as_str(), "h264" | "hevc"));
        let adaptive = match std::env::var("LARTHECA_TEST_LOAD_ADAPTIVE")
            .unwrap_or_else(|_| "1".into()).as_str() {
            "1" => true,
            "0" => false,
            _ => panic!("LARTHECA_TEST_LOAD_ADAPTIVE must be 0 or 1"),
        };
        let options = HlsOptions {
            height: 1080, bitrate: 6_000_000, copy_video: false,
            encoder: Encoder::VideoToolbox, hevc: codec == "hevc", adaptive,
            tone_map: true, gpu_tone_map: true, dynamic_tone_map: false,
            apple_decode: false, apple_surfaces: false, audio_stream_index: None,
            subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        let seconds = info.duration_ms as f64 / 1000.0;
        let temp = tempfile::tempdir().unwrap();
        let mut failed = false;

        for count in [1, 2, 4, 8].into_iter().filter(|n| *n <= max_sessions) {
            let group = temp.path().join(format!("sessions-{count}"));
            tokio::fs::create_dir(&group).await.unwrap();
            let batch_started = Instant::now();
            let mut jobs = Vec::new();
            for index in 0..count {
                let dir = group.join(index.to_string());
                tokio::fs::create_dir(&dir).await.unwrap();
                let mut cmd = hls_command(&input, &dir, options);
                let log = std::fs::File::create(dir.join("ffmpeg.stderr")).unwrap();
                cmd.stderr(Stdio::from(log));
                let started = Instant::now();
                match cmd.spawn() {
                    Ok(child) => jobs.push((index, dir, child, started, None::<f64>, None::<bool>, 0.0_f64)),
                    Err(err) => {
                        eprintln!("LOAD spawn failed session={index}: {err}");
                        failed = true;
                    }
                }
            }

            let mut next_sample = Instant::now();
            let mut peak_cpu = 0.0_f64;
            let mut peak_rss = 0_u64;
            let mut samples = 0_u64;
            while jobs.iter().any(|j| j.5.is_none()) {
                for (_, dir, child, started, ready, result, elapsed) in &mut jobs {
                    if result.is_some() { continue; }
                    if ready.is_none() && publish_playlist_if_ready(dir, options).await {
                        *ready = Some(started.elapsed().as_secs_f64());
                    }
                    match child.try_wait() {
                        Ok(Some(status)) => {
                            *elapsed = started.elapsed().as_secs_f64();
                            if status.success() && ready.is_none() && publish_playlist_if_ready(dir, options).await {
                                *ready = Some(*elapsed);
                            }
                            *result = Some(status.success());
                        }
                        Ok(None) if started.elapsed() > Duration::from_secs(240) => {
                            let _ = child.kill().await;
                            *elapsed = started.elapsed().as_secs_f64();
                            *result = Some(false);
                        }
                        Ok(None) => {}
                        Err(_) => {
                            let _ = child.kill().await;
                            *elapsed = started.elapsed().as_secs_f64();
                            *result = Some(false);
                        }
                    }
                }
                if Instant::now() >= next_sample {
                    let pids = jobs.iter().filter(|j| j.5.is_none())
                        .filter_map(|j| j.2.id()).map(|pid| pid.to_string())
                        .collect::<Vec<_>>().join(",");
                    if !pids.is_empty() {
                        let mut ps = Command::new("/bin/ps");
                        ps.kill_on_drop(true).args(["-p", &pids, "-o", "pid=", "-o", "%cpu=", "-o", "rss="]);
                        if let Ok(Ok(out)) = tokio::time::timeout(Duration::from_secs(2), ps.output()).await {
                            if out.status.success() {
                                let mut cpu = 0.0;
                                let mut rss = 0_u64;
                                let mut rows = 0;
                                for line in String::from_utf8_lossy(&out.stdout).lines() {
                                    let columns = line.split_whitespace().collect::<Vec<_>>();
                                    if let [pid, percent, kib] = columns.as_slice() {
                                        if pid.parse::<u32>().is_ok() {
                                            if let (Ok(c), Ok(m)) = (percent.parse::<f64>(), kib.parse::<u64>()) {
                                                cpu += c;
                                                rss += m;
                                                rows += 1;
                                            }
                                        }
                                    }
                                }
                                if rows > 0 {
                                    samples += 1;
                                    peak_cpu = peak_cpu.max(cpu);
                                    peak_rss = peak_rss.max(rss);
                                }
                            }
                        }
                    }
                    next_sample = Instant::now() + Duration::from_secs(1);
                }
                if jobs.iter().any(|j| j.5.is_none()) {
                    tokio::time::sleep(Duration::from_millis(100)).await;
                }
            }
            let wall = batch_started.elapsed().as_secs_f64();
            let mut valid = 0;
            let mut realtime = 0;
            let mut min_speed = f64::INFINITY;

            // Check output only after the whole batch has completed, so the
            // validation decoder cannot compete with timed FFmpeg processes.
            for (index, dir, _, _, ready, result, elapsed) in &jobs {
                let speed = seconds / elapsed.max(0.001);
                let mut ok = *result == Some(true) && ready.is_some();
                if ok && adaptive {
                    ok = adaptive_alignment(dir, true).await == Alignment::Aligned;
                }
                let playlists = if adaptive {
                    vec![("low.m3u8", 360), ("high.m3u8", 1080)]
                } else {
                    vec![("index.m3u8", 1080)]
                };
                for (playlist, height) in playlists {
                    if !ok { break; }
                    let path = dir.join(playlist);
                    let raw = tokio::fs::read_to_string(&path).await.unwrap_or_default();
                    let durations = raw.lines().filter_map(|line| line.strip_prefix("#EXTINF:"))
                        .filter_map(|v| v.split_once(',')?.0.parse::<f64>().ok()).collect::<Vec<_>>();
                    ok = raw.lines().any(|line| line == "#EXT-X-ENDLIST")
                        && durations.len() >= 2
                        && durations.iter().all(|d| d.is_finite() && *d > 0.0)
                        && (durations.iter().sum::<f64>() - seconds).abs() <= 0.5;
                    if !ok { break; }
                    let mut probe = Command::new("ffprobe");
                    probe.kill_on_drop(true).args(["-v", "error", "-select_streams", "v:0",
                        "-show_entries", "stream=codec_name,height,pix_fmt,color_space,color_transfer,color_primaries,color_range",
                        "-of", "default=nw=1"]).arg(&path);
                    let output = tokio::time::timeout(Duration::from_secs(30), probe.output()).await;
                    ok = match output {
                        Ok(Ok(out)) if out.status.success() => {
                            let metadata = String::from_utf8_lossy(&out.stdout);
                            [format!("codec_name={codec}"), format!("height={height}"),
                                "pix_fmt=yuv420p".into(), "color_space=bt709".into(),
                                "color_transfer=bt709".into(), "color_primaries=bt709".into(),
                                "color_range=tv".into()].iter()
                                .all(|expected| metadata.lines().any(|line| line == expected.as_str()))
                        }
                        _ => false,
                    };
                    if !ok { break; }
                    let mut decode = Command::new("ffmpeg");
                    decode.kill_on_drop(true).args(["-nostdin", "-v", "error", "-xerror", "-i"])
                        .arg(&path).args(["-map", "0:v:0", "-an", "-f", "null", "-"]);
                    ok = matches!(tokio::time::timeout(Duration::from_secs(90), decode.status()).await,
                        Ok(Ok(status)) if status.success());
                }
                let first = ready.map(|v| format!("{v:.2}s")).unwrap_or_else(|| "none".into());
                println!("LOAD session={index} count={count} codec={codec} adaptive={adaptive} ready={first} elapsed={elapsed:.2}s speed={speed:.2}x valid={ok}");
                if ok {
                    valid += 1;
                    min_speed = min_speed.min(speed);
                    if speed >= 1.0 { realtime += 1; }
                } else {
                    failed = true;
                    let log_path = dir.join("ffmpeg.stderr");
                    if let Ok(meta) = tokio::fs::metadata(&log_path).await {
                        if meta.len() <= 64 * 1024 {
                            eprintln!("{}", tokio::fs::read_to_string(&log_path).await.unwrap_or_default());
                        }
                    }
                }
            }
            println!("LOAD SUMMARY count={count} codec={codec} adaptive={adaptive} valid={valid}/{count} realtime={realtime}/{count} min_speed={:.2}x aggregate_speed={:.2}x wall={wall:.2}s samples={samples} peak_cpu_pct={peak_cpu:.1} peak_rss_mib={:.1}",
                if valid > 0 { min_speed } else { 0.0 },
                seconds * valid as f64 / wall.max(0.001), peak_rss as f64 / 1024.0);
            tokio::fs::remove_dir_all(&group).await.unwrap();
            if valid != count { failed = true; break; }
            // Do not increase pressure further if the current batch cannot
            // keep every session above real time. This is a capacity result,
            // not a codec failure.
            if realtime != count {
                println!("LOAD capacity threshold reached; higher concurrency skipped");
                break;
            }
        }
        assert!(!failed, "one or more concurrent HLS sessions failed validation");
    }

    #[tokio::test]
    #[ignore = "requires Vulkan/libplacebo and a real compatible HDR10+ or Dolby Vision 8 sample"]
    async fn dynamic_hdr_video_smoke() {
        let input = PathBuf::from(std::env::var_os("LARTHECA_TEST_HDR_SAMPLE")
            .expect("set LARTHECA_TEST_HDR_SAMPLE"));
        let (info, hdr) = crate::probe::probe_with_hdr(Path::new("ffprobe"), &input).await.unwrap();
        assert!((1_000..=20_000).contains(&info.duration_ms), "use a short clip");
        assert!(hdr.dynamic_candidate(), "sample must contain compatible dynamic HDR metadata: {hdr:?}");
        let temp = tempfile::tempdir().unwrap();
        let options = HlsOptions {
            height: 480, bitrate: 1_500_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: true, adaptive: false,
            tone_map: true, gpu_tone_map: false, dynamic_tone_map: true, apple_decode: false, apple_surfaces: false,
            audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None,
            start_position_ms: 0,
        };
        let mut command = hls_command(&input, temp.path(), options);
        command.stderr(Stdio::inherit());
        assert!(tokio::time::timeout(Duration::from_secs(90), command.status()).await.unwrap().unwrap().success());
        let output = Command::new("ffprobe").kill_on_drop(true)
            .args(["-v", "error", "-select_streams", "v:0", "-show_entries",
                "stream=codec_name,color_space,color_transfer,color_primaries,color_range", "-of", "default=nw=1"])
            .arg(temp.path().join("index.m3u8")).output().await.unwrap();
        assert!(output.status.success());
        let metadata = String::from_utf8_lossy(&output.stdout);
        for expected in ["codec_name=hevc", "color_space=bt709", "color_transfer=bt709", "color_primaries=bt709", "color_range=tv"] {
            assert!(metadata.lines().any(|line| line == expected), "{metadata}");
        }
        // This verifies delivery and signaling, not artistic color accuracy.
        let status = Command::new("ffmpeg").kill_on_drop(true)
            .args(["-v","error","-i"]).arg(temp.path().join("index.m3u8"))
            .args(["-map","0:v:0","-an","-f","null","-"]).status().await.unwrap();
        assert!(status.success());
    }

    #[test]
    fn native_transcode_directory_must_be_absolute_and_non_root() {
        assert!(validate_transcode_dir(PathBuf::from("/")).is_err());
        assert!(validate_transcode_dir(PathBuf::from("cache")).is_err());
        assert_eq!(validate_transcode_dir(PathBuf::from("/tmp/lartheca/cache")).unwrap(),
            PathBuf::from("/tmp/lartheca/cache"));
    }

    #[test]
    fn startup_timeout_only_applies_before_publication() {
        assert!(!startup_expired(Duration::from_secs(59), false));
        assert!(startup_expired(Duration::from_secs(60), false));
        assert!(!startup_expired(Duration::from_secs(600), true));
    }

    #[test]
    fn apple_surface_paths_have_ordered_fallbacks() {
        use crate::hardware::Encoder;
        let sdr = HlsOptions {
            height: 480, bitrate: 1_500_000, copy_video: false,
            encoder: Encoder::VideoToolbox, hevc: true, adaptive: false,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false,
            apple_decode: true, apple_surfaces: true, audio_stream_index: None,
            subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        assert!(output_filter(sdr, 480).starts_with("scale_vt="));
        assert!(!output_filter(sdr, 480).contains("hwdownload"));
        let args = hls_command(Path::new("/media/in.mkv"), Path::new("/transcode/test"), sdr);
        assert!(args.as_std().get_args().any(|a| a == "videotoolbox_vld"));
        let scaled_on_cpu = fallback_options(sdr);
        assert!(scaled_on_cpu.apple_decode && !scaled_on_cpu.apple_surfaces);
        assert!(!output_filter(scaled_on_cpu, 480).contains("scale_vt"));
        let hdr = HlsOptions { tone_map: true, gpu_tone_map: true, apple_decode: false, apple_surfaces: false, ..sdr };
        let graph = output_filter(hdr, 480);
        assert!(graph.contains("color_transfer=bt709,hwdownload,format=p010le"));
        assert!(graph.ends_with("format=nv12,sidedata=mode=delete"));
        let cpu_hdr = fallback_options(hdr);
        assert!(!cpu_hdr.gpu_tone_map && cpu_hdr.encoder == Encoder::VideoToolbox);
        assert!(output_filter(cpu_hdr, 480).contains("zscale=transfer=linear"));
        assert!(!can_retry_in_software(hdr, true));
    }

    #[test]
    fn apple_decode_and_adaptive_encode_have_independent_fallbacks() {
        use crate::hardware::Encoder;
        let options = HlsOptions {
            height: 480, bitrate: 1_500_000, copy_video: false,
            encoder: Encoder::VideoToolbox, hevc: true, adaptive: true,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: true, apple_surfaces: false,
            audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
        let args: Vec<_> = command.as_std().get_args().map(|arg| arg.to_string_lossy()).collect();
        let decode = args.iter().position(|arg| arg == "-hwaccel:V:0").unwrap();
        assert!(decode < args.iter().position(|arg| arg == "-i").unwrap());
        assert_eq!(args.iter().filter(|arg| arg.as_ref() == "hevc_videotoolbox").count(), 2);
        assert_eq!(args.iter().filter(|arg| arg.as_ref() == "-allow_sw").count(), 2);
        let hybrid = fallback_options(options);
        assert!(!hybrid.apple_decode);
        assert_eq!(hybrid.encoder, Encoder::VideoToolbox);
        let cpu = fallback_options(hybrid);
        assert_eq!(cpu.encoder, Encoder::Software);
        assert!(!can_retry_in_software(cpu, false));
        assert!(!can_retry_in_software(options, true));
    }

    #[test]
    fn videotoolbox_hls_requires_hardware_encoding() {
        let options = HlsOptions {
            height: 720, bitrate: 3_000_000, copy_video: false,
            encoder: crate::hardware::Encoder::VideoToolbox, hevc: true, adaptive: false,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false,
            audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
        let args: Vec<_> = command.as_std().get_args().map(|arg| arg.to_string_lossy()).collect();
        assert!(args.windows(2).any(|pair| pair[0] == "-allow_sw" && pair[1] == "0"));
        assert!(args.iter().any(|arg| arg == "hevc_videotoolbox"));
    }

    #[test]
    fn command_uses_playable_video_and_codec_specific_options() {
        for encoder in [crate::hardware::Encoder::Software, crate::hardware::Encoder::Nvenc] {
            let options = HlsOptions {
                height: 360, bitrate: 800_000, copy_video: false,
                encoder, hevc: true, adaptive: false, tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: Some(4), subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 12345,
            };
            let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
            let args: Vec<_> = command.as_std().get_args().map(|arg| arg.to_string_lossy()).collect();
            assert!(args.iter().any(|arg| arg == "0:V:0"));
            assert!(args.iter().any(|arg| arg == "0:4"));
            let seek = args.iter().position(|arg| arg == "-ss").unwrap();
            let input = args.iter().position(|arg| arg == "-i").unwrap();
            assert_eq!(args[seek + 1], "12.345");
            assert!(seek < input);
            assert!(args.iter().any(|arg| arg == "hvc1"));
            assert!(args.iter().any(|arg| arg == "fmp4"));
            assert_eq!(args.iter().any(|arg| arg == "-x265-params"), encoder == crate::hardware::Encoder::Software);
        }
    }

    #[tokio::test]
    async fn software_hls_outputs_playable_segments() {
        if !matches!(std::process::Command::new("ffmpeg").arg("-version").output(),
            Ok(output) if output.status.success()) {
            return;
        }
        let temp = tempfile::tempdir().unwrap();
        let input = temp.path().join("input.mkv");
        let status = Command::new("ffmpeg")
            .args(["-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=1",
                "-c:v", "libx264", "-threads", "2"])
            .arg(&input).status().await.unwrap();
        assert!(status.success());
        for hevc in [false, true] {
            let dir = temp.path().join(if hevc { "hevc" } else { "h264" });
            tokio::fs::create_dir(&dir).await.unwrap();
            let options = HlsOptions {
                height: 360, bitrate: 800_000, copy_video: false,
                encoder: crate::hardware::Encoder::Software, hevc, adaptive: false, tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
            };
            let status = tokio::time::timeout(Duration::from_secs(30),
                hls_command(&input, &dir, options).status()).await.unwrap().unwrap();
            assert!(status.success());
            let playlist = tokio::fs::read_to_string(dir.join("index.m3u8")).await.unwrap();
            assert!(playlist.contains("#EXT-X-ENDLIST"));
            let segment = if hevc { "seg-000000.m4s" } else { "seg-000000.ts" };
            assert!(playlist.contains(segment));
            assert!(dir.join(segment).is_file());
            if hevc {
                assert!(playlist.contains("#EXT-X-MAP:URI=\"init.mp4\""));
                assert!(dir.join("init.mp4").is_file());
            }
            let probe = Command::new("ffprobe").args(["-v", "error", "-select_streams", "v:0",
                "-show_entries", "stream=codec_name", "-of", "csv=p=0"])
                .arg(dir.join("index.m3u8")).output().await.unwrap();
            assert!(probe.status.success());
            let expected = if hevc { "hevc" } else { "h264" };
            assert!(String::from_utf8_lossy(&probe.stdout).lines().any(|line| line == expected));
        }
    }

    #[test]
    fn bitmap_subtitles_use_a_single_overlay_graph() {
        let options = HlsOptions {
            height: 360, bitrate: 800_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: false, adaptive: false,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None,
            subtitle_stream_index: None, bitmap_subtitle_index: Some(4), start_position_ms: 0,
        };
        let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
        let args: Vec<_> = command.as_std().get_args().map(|arg| arg.to_string_lossy()).collect();
        assert!(args.iter().any(|arg| arg.starts_with("[0:V:0][0:4]overlay=")));
        assert!(args.iter().any(|arg| arg == "[burned]"));
        assert!(!args.iter().any(|arg| arg == "-vf"));
    }

    #[tokio::test]
    async fn pgs_bitmap_is_visible_in_encoded_hls() {
        if !matches!(std::process::Command::new("ffmpeg").arg("-version").output(),
            Ok(output) if output.status.success()) {
            return;
        }
        // Minimal PGS display set: a white rectangle from second 1 to 3.
        // Generate the fixture rather than depending on copyrighted media.
        fn segment(out: &mut Vec<u8>, pts: u32, kind: u8, data: &[u8]) {
            out.extend_from_slice(b"PG");
            out.extend_from_slice(&pts.to_be_bytes());
            out.extend_from_slice(&pts.to_be_bytes());
            out.push(kind);
            out.extend_from_slice(&(data.len() as u16).to_be_bytes());
            out.extend_from_slice(data);
        }
        let mut pgs = Vec::new();
        segment(&mut pgs, 90_000, 0x16, &[1,64,0,240,16,0,0,128,0,0,1,0,0,0,0,0,140,0,180]);
        segment(&mut pgs, 90_000, 0x17, &[1,0,0,0,0,0,1,64,0,240]);
        segment(&mut pgs, 90_000, 0x14, &[0,0,0,16,128,128,0,1,235,128,128,255]);
        let mut object = vec![0,0,0,192,0,3,76,0,40,0,20];
        for _ in 0..20 {
            object.extend_from_slice(&[1; 40]);
            object.extend_from_slice(&[0,0]);
        }
        segment(&mut pgs, 90_000, 0x15, &object);
        segment(&mut pgs, 90_000, 0x80, &[]);
        segment(&mut pgs, 270_000, 0x16, &[1,64,0,240,16,0,1,0,0,0,0]);
        segment(&mut pgs, 270_000, 0x80, &[]);
        let temp = tempfile::tempdir().unwrap();
        let subtitle = temp.path().join("sample.sup");
        let input = temp.path().join("input.mkv");
        tokio::fs::write(&subtitle, pgs).await.unwrap();
        assert!(Command::new("ffmpeg").kill_on_drop(true)
            .args(["-v","error","-f","lavfi","-i","color=black:s=320x240:r=25:d=4","-i"])
            .arg(&subtitle).args(["-map","0:v","-map","1:s","-c:v","libx264","-threads","2","-c:s","copy"])
            .arg(&input).status().await.unwrap().success());
        let dir = temp.path().join("hls");
        tokio::fs::create_dir(&dir).await.unwrap();
        let options = HlsOptions {
            height: 360, bitrate: 800_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: false, adaptive: false,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None,
            subtitle_stream_index: None, bitmap_subtitle_index: Some(1), start_position_ms: 0,
        };
        assert!(tokio::time::timeout(Duration::from_secs(30), hls_command(&input, &dir, options).status())
            .await.unwrap().unwrap().success());
        let frame = Command::new("ffmpeg").kill_on_drop(true).args(["-v","error","-i"])
            .arg(dir.join("index.m3u8"))
            .args(["-ss","2","-frames:v","1","-f","rawvideo","-pix_fmt","gray","-"])
            .output().await.unwrap();
        assert!(frame.status.success());
        assert_eq!(frame.stdout.len(), 320 * 240);
        assert!(frame.stdout.iter().filter(|pixel| **pixel > 150).count() > 500);
    }

    #[test]
    fn adaptive_alignment_checks_shared_prefix_and_final_count() {
        assert_eq!(compare_durations(&[4.0, 4.0], &[4.0], false), Alignment::Aligned);
        assert_eq!(compare_durations(&[4.0, 4.0], &[4.0], true), Alignment::Misaligned);
        assert_eq!(compare_durations(&[4.0], &[4.04], false), Alignment::Misaligned);
        assert_eq!(compare_durations(&[4.0], &[], false), Alignment::Pending);
        assert_eq!(compare_durations(&[4.0, 1.0], &[4.0, 1.0], true), Alignment::Aligned);
    }

    #[test]
    fn adaptive_hardware_commands_use_two_requested_encoders() {
        use crate::hardware::Encoder;
        for encoder in [Encoder::Vaapi, Encoder::Qsv, Encoder::Nvenc] {
            for hevc in [false, true] {
                let options = HlsOptions {
                    height: 720, bitrate: 3_000_000, copy_video: false,
                    encoder, hevc, adaptive: true, tone_map: true, gpu_tone_map: true, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false,
                    audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
                };
                let command = hls_command(Path::new("/media/input.mkv"), Path::new("/transcode/test"), options);
                let args: Vec<_> = command.as_std().get_args().map(|arg| arg.to_string_lossy()).collect();
                assert_eq!(args.iter().filter(|arg| arg.as_ref() == encoder.codec(hevc)).count(), 2);
                assert!(!args.iter().any(|arg| arg == "-preset" || arg == "-x265-params"));
                assert_eq!(args.iter().filter(|arg| arg.as_ref() == "-force_key_frames").count(), 2);
            }
        }
    }

    #[tokio::test]
    async fn adaptive_hls_has_aligned_variants() {
        if !matches!(std::process::Command::new("ffmpeg").arg("-version").output(),
            Ok(output) if output.status.success()) {
            return;
        }
        let temp = tempfile::tempdir().unwrap();
        let input = temp.path().join("input.mkv");
        let dir = temp.path().join("hls");
        tokio::fs::create_dir(&dir).await.unwrap();
        let status = Command::new("ffmpeg").kill_on_drop(true)
            .args(["-v", "error", "-f", "lavfi", "-i", "testsrc2=size=854x480:rate=25:duration=5",
                "-c:v", "libx264", "-threads", "2"]).arg(&input).status().await.unwrap();
        assert!(status.success());
        let options = HlsOptions {
            height: 480, bitrate: 1_500_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: false, adaptive: true,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        assert!(!publish_playlist_if_ready(&dir, options).await);
        assert!(tokio::time::timeout(Duration::from_secs(30), hls_command(&input, &dir, options).status()).await.unwrap().unwrap().success());
        assert!(publish_playlist_if_ready(&dir, options).await);
        let master = tokio::fs::read_to_string(dir.join("index.m3u8")).await.unwrap();
        assert!(master.contains("low.m3u8") && master.contains("high.m3u8"));
        let low = tokio::fs::read_to_string(dir.join("low.m3u8")).await.unwrap();
        let high = tokio::fs::read_to_string(dir.join("high.m3u8")).await.unwrap();
        assert_eq!(low.lines().filter(|l| l.starts_with("#EXTINF:")).collect::<Vec<_>>(),
            high.lines().filter(|l| l.starts_with("#EXTINF:")).collect::<Vec<_>>());
        assert!(low.contains("low-seg-000000.ts") && high.contains("high-seg-000000.ts"));
    }

    #[tokio::test]
    async fn adaptive_hevc_has_aligned_fragmented_variants() {
        if !matches!(std::process::Command::new("ffmpeg").arg("-version").output(),
            Ok(output) if output.status.success()) {
            return;
        }
        let temp = tempfile::tempdir().unwrap();
        let input = temp.path().join("input.mkv");
        let dir = temp.path().join("hls");
        tokio::fs::create_dir(&dir).await.unwrap();
        let status = Command::new("ffmpeg").kill_on_drop(true)
            .args(["-v", "error", "-f", "lavfi", "-i", "testsrc2=size=854x480:rate=25:duration=5",
                "-c:v", "libx264", "-threads", "2"]).arg(&input).status().await.unwrap();
        assert!(status.success());
        let options = HlsOptions {
            height: 480, bitrate: 1_500_000, copy_video: false,
            encoder: crate::hardware::Encoder::Software, hevc: true, adaptive: true,
            tone_map: false, gpu_tone_map: false, dynamic_tone_map: false, apple_decode: false, apple_surfaces: false, audio_stream_index: None, subtitle_stream_index: None, bitmap_subtitle_index: None, start_position_ms: 0,
        };
        assert!(!publish_playlist_if_ready(&dir, options).await);
        assert!(tokio::time::timeout(Duration::from_secs(30), hls_command(&input, &dir, options).status()).await.unwrap().unwrap().success());
        assert!(publish_playlist_if_ready(&dir, options).await);
        let master = tokio::fs::read_to_string(dir.join("index.m3u8")).await.unwrap();
        assert!(master.contains("low.m3u8") && master.contains("high.m3u8"));
        let low = tokio::fs::read_to_string(dir.join("low.m3u8")).await.unwrap();
        let high = tokio::fs::read_to_string(dir.join("high.m3u8")).await.unwrap();
        assert_eq!(low.lines().filter(|l| l.starts_with("#EXTINF:")).collect::<Vec<_>>(),
            high.lines().filter(|l| l.starts_with("#EXTINF:")).collect::<Vec<_>>());
        assert!(low.contains("low-seg-000000.m4s") && high.contains("high-seg-000000.m4s"));
        for name in ["low", "high"] {
            let playlist = tokio::fs::read_to_string(dir.join(format!("{name}.m3u8"))).await.unwrap();
            assert!(playlist.contains(&format!("#EXT-X-MAP:URI=\"{name}-init.mp4\"")));
            let probe = Command::new("ffprobe").args(["-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,codec_tag_string,height", "-of", "default=nw=1"])
                .arg(dir.join(format!("{name}-init.mp4"))).output().await.unwrap();
            assert!(probe.status.success());
            let metadata = String::from_utf8_lossy(&probe.stdout);
            assert!(metadata.lines().any(|l| l == "codec_name=hevc"));
            assert!(metadata.lines().any(|l| l == "codec_tag_string=hvc1"));
            let height = if name == "low" { "height=360" } else { "height=480" };
            assert!(metadata.lines().any(|l| l == height));
        }
    }

    #[test]
    fn only_generated_segment_names_are_allowed() {
        assert!(valid_segment("seg-000001.ts"));
        assert!(valid_segment("low-seg-000001.ts"));
        assert!(valid_segment("high-seg-000001.ts"));
        assert!(valid_segment("low-seg-000001.m4s"));
        assert!(valid_segment("high-seg-000001.m4s"));
        assert!(!valid_segment("low-high-seg-000001.m4s"));
        assert!(valid_hls_asset("low-init.mp4"));
        assert!(valid_hls_asset("high-init.mp4"));
        assert!(!valid_hls_asset("../high-init.mp4"));
        assert!(!valid_segment("other-seg-000001.ts"));
        assert!(!valid_hls_asset("../low.m3u8"));
        assert!(valid_segment("seg-000001.m4s"));
        assert!(!valid_segment("seg-000001.m4s.tmp"));
        assert!(!valid_segment("seg-00000x.m4s"));
        for name in ["../secret.ts", "seg-00001.ts", "index.m3u8", "seg-000001.ts.tmp"] {
            assert!(!valid_segment(name));
        }
    }
}
