#!/usr/bin/env bash
# Generate disposable SDR fixtures and run the real Apple hardware matrix.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd -P)"
if [ "$(uname -s)" != Darwin ]; then
    echo "This acceptance test requires native macOS, not Docker." >&2
    exit 1
fi
for executable in ffmpeg ffprobe cargo protoc; do
    command -v "$executable" >/dev/null 2>&1 || { echo "Missing $executable" >&2; exit 1; }
done
fixtures="$(mktemp -d /tmp/lartheca-apple-test.XXXXXXXX)"
trap 'rm -rf -- "$fixtures"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
ffmpeg -version | sed -n '1p'
filters="$(ffmpeg -hide_banner -filters 2>/dev/null)"
if ! printf '%s\n' "$filters" | awk '$2 == "scale_vt" { found=1 } END { exit !found }'; then
    echo "The installed FFmpeg lacks scale_vt. Update or rebuild FFmpeg with VideoToolbox filters." >&2
    exit 1
fi
for codec in h264 hevc; do
    sample="$fixtures/$codec.mkv"
    encoder=libx264
    if [ "$codec" = hevc ]; then encoder=libx265; fi
    echo "Generating 8-bit SDR $codec fixture..."
    ffmpeg -nostdin -hide_banner -loglevel error -f lavfi \
        -i 'testsrc2=size=854x480:rate=25:duration=5' \
        -c:v "$encoder" -threads 2 -pix_fmt yuv420p \
        -color_primaries bt709 -color_trc bt709 -colorspace bt709 -color_range tv \
        "$sample"
    echo "Testing VideoToolbox with $codec input (no production fallback)..."
    (cd "$root/stream-rust" &&
        LARTHECA_TEST_SDR_SAMPLE="$sample" cargo test --locked apple_video_matrix -- --ignored --nocapture)
done
echo "Apple SDR hardware matrix passed for H.264 and HEVC inputs."
