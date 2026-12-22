#!/usr/bin/env bash
# Synthetic HEVC Main10 HDR acceptance test, no production fallback.
# Measures processing wall time, not visual tone-mapping fidelity.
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
fixtures="$(mktemp -d /tmp/lartheca-apple-hdr.XXXXXXXX)"
trap 'rm -rf -- "$fixtures"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
ffmpeg -version | sed -n '1p'
filters="$(ffmpeg -hide_banner -filters 2>/dev/null)"
has_filter() {
    printf '%s\n' "$filters" | awk -v name="$1" '$2 == name { found=1 } END { exit !found }'
}

requested="${LARTHECA_TEST_HDR_PIPELINE:-both}"
case "$requested" in
    both) pipelines=(gpu hybrid) ;;
    gpu|hybrid) pipelines=("$requested") ;;
    *) echo "LARTHECA_TEST_HDR_PIPELINE must be both, gpu or hybrid." >&2; exit 1 ;;
esac
available=()
skipped=0
for pipeline in "${pipelines[@]}"; do
    missing=""
    if [ "$pipeline" = gpu ]; then
        if ! has_filter scale_vt; then missing="scale_vt"; fi
    else
        for filter in zscale tonemap; do
            if ! has_filter "$filter"; then missing="$missing $filter"; fi
        done
    fi
    if [ -n "$missing" ]; then
        echo "SKIP: $pipeline pipeline requires missing FFmpeg filter(s): $missing" >&2
        skipped=$((skipped + 1))
    else
        available+=("$pipeline")
    fi
done
if [ "$skipped" -eq "${#pipelines[@]}" ]; then
    echo "No requested HDR pipeline can run with this FFmpeg." >&2
    exit 2
fi

# An optional real 4-20s 10-bit HEVC HDR clip replaces synthetic fixtures.
# The matrix still verifies input HDR metadata and the output properties.
sample_override="${LARTHECA_TEST_HDR_SAMPLE:-}"
failed=0
run_matrix() {
    local sample="$1" label="$2" pipeline
    for pipeline in "${available[@]}"; do
        echo "=== Apple HDR $label: $pipeline (no software encoder fallback) ==="
        if (cd "$root/stream-rust" &&
            LARTHECA_TEST_GPU_BACKEND=videotoolbox \
            LARTHECA_TEST_HDR_SAMPLE="$sample" \
            LARTHECA_TEST_HDR_PIPELINE="$pipeline" \
            LARTHECA_TEST_OUTPUT_HEIGHT=1080 \
            cargo test --locked hardware_video_matrix -- --ignored --nocapture); then
            echo "PASS: $label / $pipeline"
        else
            echo "FAIL: $label / $pipeline" >&2
            failed=1
        fi
    done
}

if [ -n "$sample_override" ]; then
    if [ ! -f "$sample_override" ]; then
        echo "LARTHECA_TEST_HDR_SAMPLE must be a readable regular file." >&2
        exit 1
    fi
    # Cargo runs from stream-rust, so resolve the caller's relative path now.
    sample_override="$(cd "$(dirname "$sample_override")" && pwd -P)/$(basename "$sample_override")"
    run_matrix "$sample_override" supplied
else
    for transfer in smpte2084 arib-std-b67; do
        sample="$fixtures/$transfer.mkv"
        echo "Generating synthetic 3840x2160 HEVC Main10 $transfer fixture..."
        if has_filter zscale; then
            # Convert a moving SDR pattern into BT.2020/PQ or HLG.
            source='testsrc2=size=3840x2160:rate=25:duration=6'
            fixture_filter="format=yuv420p10le,zscale=primariesin=bt709:transferin=bt709:matrixin=bt709:rangein=limited:primaries=bt2020:transfer=$transfer:matrix=bt2020nc:range=limited:npl=1000,format=yuv420p10le"
        else
            # Generate native 10-bit HDR signal code values directly, rather
            # than relabeling SDR. A static grayscale ramp spans limited-range
            # luma (64..940); neutral chroma is 512. Not a performance reference.
            for filter in geq loop setpts; do
                if ! has_filter "$filter"; then
                    echo "Missing fixture filter: $filter; supply LARTHECA_TEST_HDR_SAMPLE instead." >&2
                    exit 1
                fi
            done
            echo "Using synthetic HDR grayscale code-value ramp (no zscale; not a calibrated or representative benchmark)."
            source='nullsrc=size=3840x2160:rate=25:duration=0.04'
            fixture_filter="format=yuv420p10le,geq=lum='64+876*X/(W-1)':cb=512:cr=512,loop=loop=149:size=1:start=0,setpts=N/(25*TB)"
        fi
        ffmpeg -nostdin -hide_banner -loglevel error -f lavfi \
            -i "$source" -vf "$fixture_filter" -frames:v 150 \
            -c:v libx265 -preset ultrafast -threads 2 -pix_fmt yuv420p10le \
            -x265-params "pools=2:frame-threads=2:colorprim=bt2020:transfer=$transfer:colormatrix=bt2020nc" \
            -color_primaries bt2020 -color_trc "$transfer" -colorspace bt2020nc -color_range tv \
            "$sample"
        metadata="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name,profile,width,height,pix_fmt,color_space,color_transfer,color_primaries,color_range -of default=nw=1 "$sample")"
        for expected in codec_name=hevc 'profile=Main 10' width=3840 height=2160 pix_fmt=yuv420p10le color_space=bt2020nc "color_transfer=$transfer" color_primaries=bt2020 color_range=tv; do
            if ! printf '%s\n' "$metadata" | grep -Fxq "$expected"; then
                echo "Invalid generated HDR fixture: expected $expected" >&2
                exit 1
            fi
        done
        run_matrix "$sample" "$transfer"
    done
fi
if [ "$failed" -ne 0 ]; then
    echo "At least one Apple HDR pipeline failed; see separate results above." >&2
    exit 1
fi
if [ "$skipped" -ne 0 ]; then
    echo "Available Apple HDR pipelines passed, but $skipped requested pipeline(s) were skipped." >&2
    exit 2
fi
echo "Apple HDR matrix passed for requested pipeline(s): $requested."
