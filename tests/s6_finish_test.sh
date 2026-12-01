#!/bin/sh
# Crash-loop policy of the s6 "finish" scripts (ADR-0003). The scripts are run
# with /run redirected to a temporary directory and a fake "halt".
set -u
repo=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0

for svc in api engine; do
  script="$tmp/$svc.finish"
  sed "s#/run/#$tmp/run/#g" "$repo/docker/s6-rc.d/$svc/finish" > "$script"

  reset() {
    rm -rf "$tmp/run"
    mkdir -p "$tmp/run/lartheca" "$tmp/run/s6/basedir/bin" "$tmp/run/s6-linux-init-container-results"
    printf '#!/bin/sh\ntouch "%s"\n' "$tmp/run/halted" > "$tmp/run/s6/basedir/bin/halt"
    chmod +x "$tmp/run/s6/basedir/bin/halt"
  }
  # crash <code> <signal> <seconds the service had been running>
  crash() {
    echo $(( $(date +%s) - $3 )) > "$tmp/run/lartheca/$svc.started"
    sh "$script" "$1" "$2" 2>/dev/null
  }
  expect() { # <description> <halted: yes|no>
    got=no
    [ -e "$tmp/run/halted" ] && got=yes
    if [ "$got" != "$2" ]; then
      echo "FAIL $svc: $1 (halted=$got, want $2)"
      fail=1
    fi
  }

  reset; for _ in 1 2 3 4; do crash 1 0 1; done; expect "4 quick crashes" no
  crash 1 0 1; expect "5 quick crashes" yes

  reset; for _ in 1 2 3 4 5; do crash 256 11 1; done; expect "5 segfaults" yes
  code=$(cat "$tmp/run/s6-linux-init-container-results/exitcode" 2>/dev/null)
  [ "$code" = 139 ] || { echo "FAIL $svc: segfault exit code '$code', want 139"; fail=1; }

  reset; for _ in 1 2 3 4 5; do crash 1 0 3600; done; expect "crashes after long healthy runs" no

  reset; for _ in 1 2 3 4 5; do crash 256 15 1; done; expect "SIGTERM is a requested stop" no

  reset; for _ in 1 2 3 4 5; do crash 1 0 1; done; rm -f "$tmp/run/halted"
  crash 1 0 1; expect "counter starts over after a halt" no

  grep -q "$svc.started" "$repo/docker/s6-rc.d/$svc/run" ||
    { echo "FAIL $svc: run script does not record its start time"; fail=1; }
done

[ "$fail" -eq 0 ] && echo "s6 finish scripts: ok"
exit "$fail"
