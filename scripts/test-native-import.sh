#!/usr/bin/env bash
# Test only disposable state; never inspect a real container.
set -euo pipefail
umask 077
root="$(cd "$(dirname "$0")/.." && pwd -P)"
command -v sqlite3 >/dev/null 2>&1 || { echo "sqlite3 required" >&2; exit 1; }
fixture="$(mktemp -d)"
trap 'rm -rf -- "$fixture"' EXIT
mkdir -p "$fixture/bin" "$fixture/source/uploads" "$fixture/Media with 'quote'"
cat > "$fixture/bin/docker" <<'STUB'
#!/usr/bin/env bash
case "$3" in
    '{{.State.Running}}') echo "${TEST_RUNNING:-false}" ;;
    '{{range .Config.Env}}{{println .}}{{end}}') printf '%s\n' "${TEST_DOCKER_ENV:-}" ;;
    *) exit 1 ;;
esac
STUB
chmod 700 "$fixture/bin/docker"
export PATH="$fixture/bin:$PATH"
export LARTHECA_DOCKER_CONFIG_DIR="$fixture/source"
export LARTHECA_NATIVE_MEDIA_DIR="$fixture/Media with 'quote'"
export LARTHECA_NATIVE_STATE_DIR="$fixture/native"
unset LARTHECA_DATABASE_URL
db="$fixture/source/lartheca.db"
sqlite3 -batch -bail "$db" <<'SQL'
PRAGMA foreign_keys=ON;
CREATE TABLE schema_migrations(version TEXT PRIMARY KEY);
INSERT INTO schema_migrations VALUES ('0001_init'),('0002_access'),('0003_appearance'),('0004_appearance_assets'),('0005_library_configuration');
CREATE TABLE library_paths(library_id TEXT,path TEXT,PRIMARY KEY(library_id,path));
CREATE TABLE media_files(id TEXT PRIMARY KEY,path TEXT UNIQUE);
CREATE TABLE profile_progress(profile_id TEXT,media_item_id TEXT,position INTEGER);
INSERT INTO library_paths VALUES ('library','/media/Movies');
INSERT INTO media_files VALUES ('file','/media/Movies/a.mkv');
INSERT INTO profile_progress VALUES ('profile','item',12345);
SQL
printf '%032d' 1 > "$fixture/source/iroh.key"
printf '%032d' 2 > "$fixture/source/provider-vault.key"

import() { bash "$root/scripts/import-docker-native.sh"; }
reject() {
    if import >/dev/null 2>&1; then
        echo "Expected importer refusal" >&2
        exit 1
    fi
}
export TEST_RUNNING=true
reject
export TEST_RUNNING=false
export TEST_DOCKER_ENV='LARTHECA_DATABASE_URL=sqlite:/other.db'
reject
unset TEST_DOCKER_ENV
touch "$fixture/source/uploads/pending.json"
reject
rm "$fixture/source/uploads/pending.json"
sqlite3 "$db" "INSERT INTO schema_migrations VALUES ('9999_unknown');"
reject
sqlite3 "$db" "DELETE FROM schema_migrations WHERE version='9999_unknown';"
sqlite3 "$db" "UPDATE media_files SET path='/media/../escape';"
reject
sqlite3 "$db" "UPDATE media_files SET path='/media/Movies/a.mkv';"
mkdir -p "$fixture/native/.native.lock"
reject
rmdir "$fixture/native/.native.lock"
# Simulate a stopped process with committed changes still in the WAL.
python3 - "$db" <<'PY'
import os
import sqlite3
import sys
conn = sqlite3.connect(sys.argv[1])
conn.execute("PRAGMA journal_mode=WAL")
conn.execute("PRAGMA wal_autocheckpoint=0")
conn.execute("UPDATE profile_progress SET position=54321")
conn.commit()
os._exit(0)
PY
test -s "$db-wal"
# Completed and pending journals are copied with remapped paths and no
# changes to the source journal or media bytes.
command -v python3 >/dev/null 2>&1 || { echo "python3 required" >&2; exit 1; }
python3 - "$fixture/source/uploads" <<'PY'
import json
import sys
from pathlib import Path
folder = Path(sys.argv[1])
for i, state in enumerate(("complete", "pending", "complete", "complete"), 1):
    uid = f"00000000-0000-0000-0000-{i:012d}"
    record = dict(id=uid, library_id=uid, owner=uid, device=uid,
                  filename="a.mkv", size=10, offset=10 if i == 1 else 4,
                  state=state, indexed=i == 1, root="/media/Movies",
                  temp="/media/Movies/.lartheca-upload-" + uid + ".part",
                  digest="a" * 64, touched="2026-01-01T00:00:00Z")
    if i == 3:
        del record["indexed"]  # Legacy journal, before indexing state existed.
    elif i == 4:
        record["indexed"] = None  # Go treats null as the zero value.
    (folder / (uid + ".json")).write_text(json.dumps(record))
PY
import
copied="$fixture/native/config/lartheca.db"
media="$(cd "$LARTHECA_NATIVE_MEDIA_DIR" && pwd -P)"
[ "$(sqlite3 "$copied" 'SELECT path FROM library_paths;')" = "$media/Movies" ]
[ "$(sqlite3 "$copied" 'SELECT path FROM media_files;')" = "$media/Movies/a.mkv" ]
[ "$(sqlite3 "$copied" 'SELECT position FROM profile_progress;')" = 54321 ]
[ "$(sqlite3 "$db" 'SELECT path FROM media_files;')" = /media/Movies/a.mkv ]
cmp "$fixture/source/iroh.key" "$fixture/native/config/iroh.key"
cmp "$fixture/source/provider-vault.key" "$fixture/native/config/provider-vault.key"
python3 - "$fixture/source/uploads" "$fixture/native/config/uploads" "$media" <<'PY'
import json
import sys
from pathlib import Path
source, dest, media = map(Path, sys.argv[1:])
for path in source.glob("*.json"):
    original = json.loads(path.read_text())
    actual = json.loads((dest / path.name).read_text())
    assert original["root"] == "/media/Movies"
    expected = dict(original, root=str(media / "Movies"),
                    temp=str(media / "Movies" / Path(original["temp"]).name))
    if expected.get("indexed") is None:
        expected["indexed"] = False
    assert actual == expected
assert len(list(dest.glob("*.json"))) == 4
PY
reject
[ "$(sqlite3 "$copied" 'SELECT path FROM media_files;')" = "$media/Movies/a.mkv" ]
echo "Native import regression checks passed."
