#!/usr/bin/env python3
"""Back up and remap a stopped Docker SQLite database without opening it."""
import os
import shutil
import sqlite3
import sys
import tempfile
from pathlib import Path

KNOWN = {"0001_init", "0002_access", "0003_appearance", "0004_appearance_assets", "0005_library_configuration", "0006_profile_language"}


def require_integrity(db):
    if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
        raise ValueError("database integrity check failed")


def copy_regular(source, dest):
    if source.is_symlink() or not source.is_file():
        raise ValueError(f"not a regular file: {source.name}")
    shutil.copyfile(source, dest)
    os.chmod(dest, 0o600)


def migrate(source, target, media):
    if target.exists() or target.is_symlink():
        raise ValueError("destination database already exists")
    # Docker must remain stopped throughout the import. WAL may contain
    # committed transactions. Never omit it or copy SHM: SQLite reconstructs
    # its shared-memory index on the writable snapshot.
    with tempfile.TemporaryDirectory(prefix=".sqlite-snapshot-", dir=target.parent) as tmp:
        snapshot = Path(tmp) / "source.db"
        copy_regular(source, snapshot)
        for suffix in ("-wal", "-journal"):
            sidecar = Path(str(source) + suffix)
            if sidecar.exists() or sidecar.is_symlink():
                copy_regular(sidecar, Path(str(snapshot) + suffix))
        print("Opening private SQLite snapshot...", flush=True)
        src = sqlite3.connect(snapshot)
        try:
            require_integrity(src)
            dest = sqlite3.connect(target)
            try:
                src.backup(dest)
                dest.execute("PRAGMA journal_mode=DELETE")
                dest.execute("PRAGMA foreign_keys=ON")
                versions = {row[0] for row in dest.execute("SELECT version FROM schema_migrations")}
                if not versions <= KNOWN:
                    raise ValueError("unsupported newer database schema")
                print("Remapping catalogue paths in native copy...", flush=True)
                for table in ("library_paths", "media_files"):
                    for (path,) in dest.execute(f"SELECT path FROM {table}"):
                        if not isinstance(path, str) or not path.startswith("/media/"):
                            raise ValueError("catalogue path outside /media/")
                        if any(p in ("", ".", "..") or "\x00" in p for p in path[7:].split("/")):
                            raise ValueError("noncanonical catalogue path")
                with dest:
                    for table in ("library_paths", "media_files"):
                        dest.execute(f"UPDATE {table} SET path = ? || substr(path, 7)", (str(media),))
                    require_integrity(dest)
                    if dest.execute("PRAGMA foreign_key_check").fetchone() is not None:
                        raise ValueError("imported database has invalid foreign keys")
            finally:
                dest.close()
        finally:
            src.close()
    os.chmod(target, 0o600)


def main():
    source, target, media = map(Path, sys.argv[1:])
    try:
        migrate(source, target, media)
    except (OSError, sqlite3.Error, ValueError) as err:
        print(f"SQLite import failed: {err}", file=sys.stderr)
        return 1
    print("Native SQLite copy verified.", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
