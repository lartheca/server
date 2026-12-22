#!/usr/bin/env bash
# Native load acceptance. No automatic changes to production session limits.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd -P)"
if [ "$(uname -s)" != Darwin ]; then
    echo "This load test requires native macOS." >&2
    exit 1
fi
for executable in ffmpeg ffprobe cargo protoc; do
    command -v "$executable" >/dev/null 2>&1 || { echo "Missing $executable" >&2; exit 1; }
done
limit="${LARTHECA_TEST_MAX_SESSIONS:-4}"
codec="${LARTHECA_TEST_LOAD_CODEC:-h264}"
adaptive="${LARTHECA_TEST_LOAD_ADAPTIVE:-1}"
case "$limit" in 1|2|4|8) ;; *) echo "Session limit must be 1, 2, 4 or 8." >&2; exit 1 ;; esac
case "$codec" in h264|hevc) ;; *) echo "Codec must be h264 or hevc." >&2; exit 1 ;; esac
case "$adaptive" in 0|1) ;; *) echo "Adaptive must be 0 or 1." >&2; exit 1 ;; esac
filters="$(ffmpeg -hide_banner -filters 2>/dev/null)"
has_filter() {
    printf '%s\n' "$filters" | awk -v name="$1" '$2 == name { found=1 } END { exit !found }'
}
if ! has_filter scale_vt; then
    echo "FFmpeg needs scale_vt for this native acceptance test." >&2
    exit 1
fi
fixtures="$(mktemp -d /tmp/lartheca-apple-load.XXXXXXXX)"
trap 'rm -rf -- "$fixtures"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
sample="${LARTHECA_TEST_HDR_SAMPLE:-}"
if [ -n "$sample" ]; then
    if [ ! -f "$sample" ]; then
        echo "Supply a readable 20-120 second 4K HDR sample." >&2
        exit 1
    fi
    sample="$(cd "$(dirname "$sample")" && pwd -P)/$(basename "$sample")"
else
    if ! has_filter zscale; then
        echo "Use ffmpeg-full for moving synthetic HDR fixtures or supply a real 20-120s clip." >&2
        exit 2
    fi
    sample="$fixtures/pq.mkv"
    echo "Generating a 30s moving 4K HEVC Main10 PQ fixture (synthetic, not a calibrated reference)..."
    ffmpeg -nostdin -hide_banner -loglevel error -f lavfi \
        -i 'testsrc2=size=3840x2160:rate=25:duration=30' \
        -vf 'format=yuv420p10le,zscale=primariesin=bt709:transferin=bt709:matrixin=bt709:rangein=limited:primaries=bt2020:transfer=smpte2084:matrix=bt2020nc:range=limited:npl=1000,format=yuv420p10le' \
        -c:v libx265 -preset ultrafast -threads 2 -pix_fmt yuv420p10le \
        -x265-params 'pools=2:frame-threads=2:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc' \
        -color_primaries bt2020 -color_trc smpte2084 -colorspace bt2020nc -color_range tv \
        "$sample"
fi
echo "Load test: codec=$codec adaptive=$adaptive maximum_sessions=$limit"
echo "CPU is sampled process CPU (100% = one logical core); RSS is summed process memory, not GPU/unified memory."
echo "Avoid other playback or encoding during this test. Outputs are temporary."
(cd "$root/stream-rust" &&
    LARTHECA_TEST_HDR_SAMPLE="$sample" \
    LARTHECA_TEST_MAX_SESSIONS="$limit" \
    LARTHECA_TEST_LOAD_CODEC="$codec" \
    LARTHECA_TEST_LOAD_ADAPTIVE="$adaptive" \
    cargo test --locked apple_hdr_concurrent_load -- --ignored --nocapture)
