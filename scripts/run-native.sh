#!/usr/bin/env bash
# Run both existing server processes directly on macOS, not in Docker.
set -euo pipefail
umask 077

root="$(cd "$(dirname "$0")/.." && pwd -P)"
if [ "$(uname -s)" != Darwin ]; then
    echo "run-native is currently supported on macOS only." >&2
    exit 1
fi

for executable in cargo go protoc ffmpeg ffprobe curl; do
    if ! command -v "$executable" >/dev/null 2>&1; then
        echo "Missing $executable. See README: native macOS prerequisites." >&2
        exit 1
    fi
done

if command -v docker >/dev/null 2>&1 &&
    [ "$(docker inspect -f '{{.State.Running}}' lartheca 2>/dev/null || true)" = true ]; then
    echo "Stop the lartheca Docker container before starting native mode." >&2
    exit 1
fi

port="${LARTHECA_IROH_PORT:-7700}"
case "$port" in
    ''|*[!0-9]*) echo "Invalid LARTHECA_IROH_PORT" >&2; exit 1 ;;
esac
if [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
    echo "Invalid LARTHECA_IROH_PORT" >&2
    exit 1
fi

state="${LARTHECA_NATIVE_STATE_DIR:-$root/../dev/native}"
media="${LARTHECA_NATIVE_MEDIA_DIR:-$root/../dev/media}"
mkdir -p "$state" "$media"
state="$(cd "$state" && pwd -P)"
media="$(cd "$media" && pwd -P)"

# Share an exclusive lock with the offline importer.
lock="$state/.native.lock"
if ! mkdir "$lock" 2>/dev/null; then
    echo "Native state is already in use (or has a stale lock): $lock" >&2
    exit 1
fi
run_dir=""
cache_dir=""

# Short, private paths avoid macOS Unix-socket path-length limits.
engine_pid=""
api_pid=""
cleanup() {
    # A second Ctrl-C must not interrupt cleanup while the child processes
    # are shutting down, otherwise the shared native lock remains on disk.
    trap '' INT TERM
    if [ -n "$api_pid" ]; then
        kill -TERM "$api_pid" 2>/dev/null || true
        wait "$api_pid" 2>/dev/null || true
    fi
    if [ -n "$engine_pid" ]; then
        kill -TERM "$engine_pid" 2>/dev/null || true
        wait "$engine_pid" 2>/dev/null || true
    fi
    if [ -n "$run_dir" ]; then rm -rf -- "$run_dir"; fi
    # Only remove the unique cache created by this invocation, after both
    # processes have exited. Never sweep the configured cache root.
    if [ -n "$cache_dir" ]; then rm -rf -- "$cache_dir"; fi
    rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$state/config" "$state/transcode"
run_dir="$(mktemp -d /tmp/lartheca-native.XXXXXXXX)"
cache_dir="$(mktemp -d "$state/transcode/run.XXXXXXXX")"

# Do not inherit Docker-specific filesystem paths from a developer shell.
export LARTHECA_CONFIG_DIR="$state/config"
export LARTHECA_MEDIA_DIR="$media"
export LARTHECA_TRANSCODE_DIR="$cache_dir"
export LARTHECA_MIGRATIONS_DIR="$root/migrations"
export LARTHECA_ENGINE_SOCKET="$run_dir/engine.sock"
export LARTHECA_API_SOCKET="$run_dir/api.sock"
export LARTHECA_HTTP_ADDR="127.0.0.1:$port"
export LARTHECA_IROH_PORT="$port"
export LARTHECA_TRANSCODING="${LARTHECA_TRANSCODING:-true}"
export LARTHECA_UPLOADS_ENABLED="${LARTHECA_UPLOADS_ENABLED:-true}"
unset LARTHECA_READY_FD

echo "Building native engine and API..."
(cd "$root/stream-rust" && cargo build --release --locked --target-dir "$root/stream-rust/target")
(cd "$root/server-go" && CGO_ENABLED=0 go build -o "$run_dir/lartheca" ./cmd/lartheca)

echo "Native state: $state"
echo "Media: $media"
echo "Temporary HLS cache: $cache_dir"
echo "Hardware detection: automatic unless explicitly overridden"
"$root/stream-rust/target/release/lartheca-engine" &
engine_pid=$!

# Wait for the engine listener before starting the API, just as s6 does.
for ((i=0; i<120; i++)); do
    if ! kill -0 "$engine_pid" 2>/dev/null; then
        echo "Engine exited during startup." >&2
        exit 1
    fi
    [ ! -S "$LARTHECA_ENGINE_SOCKET" ] || break
    sleep 1
done
if [ ! -S "$LARTHECA_ENGINE_SOCKET" ]; then
    echo "Engine startup timed out." >&2
    exit 1
fi

"$run_dir/lartheca" &
api_pid=$!
healthy=false
for ((i=0; i<120; i++)); do
    if ! kill -0 "$engine_pid" 2>/dev/null || ! kill -0 "$api_pid" 2>/dev/null; then
        echo "A server process exited during startup." >&2
        exit 1
    fi
    if curl -fsS --max-time 1 "http://127.0.0.1:$port/api/v1/health" >/dev/null 2>&1 &&
        [ -S "$LARTHECA_API_SOCKET" ]; then
        healthy=true
        break
    fi
    sleep 1
done
if [ "$healthy" != true ]; then
    echo "API startup timed out." >&2
    exit 1
fi

echo "Native Lartheca started; Ctrl-C stops both processes."
while kill -0 "$engine_pid" 2>/dev/null && kill -0 "$api_pid" 2>/dev/null; do
    sleep 1
done
echo "A server process exited; stopping its peer." >&2
exit 1
