#!/usr/bin/env bash
# Offline, non-destructive import of the default SQLite Docker installation.
set -euo pipefail
umask 077

fail() { echo "$*" >&2; exit 1; }
root="$(cd "$(dirname "$0")/.." && pwd -P)"
command -v sqlite3 >/dev/null 2>&1 || fail "sqlite3 is required."
command -v docker >/dev/null 2>&1 || fail "Docker CLI is required to verify that the source container is stopped."
running="$(docker inspect -f '{{.State.Running}}' lartheca 2>/dev/null)" ||
    fail "Cannot verify source container. Stop (do not remove) the lartheca container first."
[ "$running" = false ] || fail "Stop the lartheca Docker container before importing."

# This tool supports the default SQLite database only, not a custom DSN.
if [ -n "${LARTHECA_DATABASE_URL:-}" ]; then
    fail "Unset LARTHECA_DATABASE_URL; only the default SQLite installation is supported."
fi
env_lines="$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' lartheca)"
if printf '%s\n' "$env_lines" | grep -q '^LARTHECA_DATABASE_URL=.'; then
    fail "Custom database URLs are not supported by this importer."
fi
unset env_lines

source="${LARTHECA_DOCKER_CONFIG_DIR:-$root/../dev/config}"
state="${LARTHECA_NATIVE_STATE_DIR:-$root/../dev/native}"
media="${LARTHECA_NATIVE_MEDIA_DIR:-$root/../dev/media}"

[ -d "$source" ] || fail "Docker configuration directory is missing."
[ -d "$media" ] || fail "Native media directory is missing."
mkdir -p "$state"
source="$(cd "$source" && pwd -P)"
state="$(cd "$state" && pwd -P)"
media="$(cd "$media" && pwd -P)"
[ "$source" != "$state" ] && [ "$source" != "$state/config" ] ||
    fail "Source and destination must be separate."
[ "$media" != / ] || fail "Media directory cannot be the filesystem root."
case "$state/" in "$source/"*) fail "Native state cannot be inside the Docker configuration directory." ;; esac
case "$source/" in "$state/"*) fail "Docker configuration cannot be inside native state." ;; esac

lock="$state/.native.lock"
mkdir "$lock" 2>/dev/null || fail "Native state is in use (or has a stale lock): $lock"
stage=""
cleanup() {
    if [ -n "$stage" ]; then rm -rf -- "$stage"; fi
    rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Refuse even a partially initialized native installation.
if [ -e "$state/config" ] || [ -L "$state/config" ]; then
    fail "Native config already exists. Move it aside manually after stopping native mode; nothing was overwritten."
fi
for file in lartheca.db iroh.key provider-vault.key; do
    [ -f "$source/$file" ] && [ ! -L "$source/$file" ] ||
        fail "Missing or non-regular source file: $file"
done
for key in iroh.key provider-vault.key; do
    [ "$(wc -c < "$source/$key" | tr -d '[:space:]')" = 32 ] || fail "Invalid source key length: $key"
done

stage="$(mktemp -d "$state/.import.XXXXXXXX")"
# SQLite's backup API includes committed WAL data. Never copy a live DB file
# or its WAL by hand. The source is opened read-only.
(cd "$stage" && sqlite3 -batch -bail -readonly "$source/lartheca.db" '.backup lartheca.db')
db="$stage/lartheca.db"
[ "$(sqlite3 -batch -bail "$db" 'PRAGMA integrity_check;')" = ok ] ||
    fail "Source database integrity check failed."

# Known schema versions only: a newer schema could contain additional paths.
unknown="$(sqlite3 -batch -bail "$db" "SELECT count(*) FROM schema_migrations WHERE version NOT IN ('0001_init','0002_access','0003_appearance','0004_appearance_assets','0005_library_configuration');")"
[ "$unknown" = 0 ] || fail "Unsupported newer database schema."
invalid="$(sqlite3 -batch -bail "$db" "
SELECT count(*) FROM (
    SELECT path FROM library_paths UNION ALL SELECT path FROM media_files
) WHERE substr(path,1,7) <> '/media/' OR length(path) <= 7
    OR instr(path, '//') > 0 OR instr(path || '/', '/../') > 0
    OR instr(path || '/', '/./') > 0 OR substr(path,-1) = '/';")"
[ "$invalid" = 0 ] || fail "Catalogue contains paths outside the supported canonical /media/ layout."

# Encode the absolute host path as hex, so quotes or spaces in directory names
# cannot alter SQL syntax. Only the leading /media prefix is replaced.
media_hex="$(printf '%s' "$media" | od -An -v -tx1 | tr -d '[:space:]')"
sqlite3 -batch -bail "$db" "
PRAGMA foreign_keys=ON;
BEGIN IMMEDIATE;
UPDATE library_paths SET path=CAST(X'$media_hex' AS TEXT) || substr(path,7);
UPDATE media_files SET path=CAST(X'$media_hex' AS TEXT) || substr(path,7);
COMMIT;"
[ "$(sqlite3 -batch -bail "$db" 'PRAGMA integrity_check;')" = ok ] ||
    fail "Imported database integrity check failed."
[ -z "$(sqlite3 -batch -bail "$db" 'PRAGMA foreign_key_check;')" ] ||
    fail "Imported database has invalid foreign keys."

# Preserve identity and vault together with the database, without exposing keys.
cp "$source/iroh.key" "$source/provider-vault.key" "$stage/"
chmod 600 "$stage/iroh.key" "$stage/provider-vault.key" "$db"
mkdir "$stage/uploads"
if [ -L "$source/uploads" ]; then
    fail "Upload journal directory must not be a symlink."
fi
if [ -d "$source/uploads" ]; then
    if [ -n "$(find "$source/uploads" -name '*.json' -print -quit)" ]; then
        command -v python3 >/dev/null 2>&1 || fail "python3 is required to import existing upload journals (brew install python)."
        python3 "$root/scripts/remap-upload-journals.py" "$source/uploads" "$stage/uploads" "$media"
    fi
fi

# Ensure no process restarted the Docker source during the copy.
[ "$(docker inspect -f '{{.State.Running}}' lartheca 2>/dev/null)" = false ] ||
    fail "Docker source restarted during import."
[ ! -e "$state/config" ] && [ ! -L "$state/config" ] ||
    fail "Native config appeared during import."
mv "$stage" "$state/config"
stage=""
echo "Native SQLite import completed. The Docker configuration is unchanged."
echo "Run make run-native. Never run both instances with the copied identity."
