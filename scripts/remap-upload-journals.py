#!/usr/bin/env python3
"""Remap only upload journal paths in an offline staging directory."""
import json
import re
import sys
from pathlib import Path

ID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
DIGEST = re.compile(r"[0-9a-fA-F]{64}")


def remap(record, journal_id, media):
    if not isinstance(record, dict) or record.get("id") != journal_id:
        raise ValueError("invalid upload identity")
    for key in ("library_id", "owner", "device"):
        if not isinstance(record.get(key), str) or not ID.fullmatch(record[key]):
            raise ValueError("invalid upload reference")
    digest = record.get("digest")
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        raise ValueError("invalid upload digest")
    size, offset = record.get("size"), record.get("offset")
    if type(size) is not int or type(offset) is not int or not 1 <= size <= 100 << 30 or not 0 <= offset <= size:
        raise ValueError("invalid upload size or offset")
    state = record.get("state")
    if state not in ("pending", "complete") or (state == "complete" and offset != size):
        raise ValueError("invalid upload state")
    # Older journals predate the indexed field. Go decodes absent/null
    # booleans as false in a fresh uploadRecord. Preserve that behavior;
    # never assume that an old completed upload was already indexed.
    if record.get("indexed") is None:
        record["indexed"] = False
    elif type(record["indexed"]) is not bool:
        raise ValueError("invalid indexing state (expected a boolean)")
    name = record.get("filename")
    if not isinstance(name, str) or not name or name in (".", "..") or any(c in name for c in "/\\:") or any(ord(c) < 32 for c in name):
        raise ValueError("invalid media filename")
    root = record.get("root")
    if not isinstance(root, str) or not root.startswith("/media/"):
        raise ValueError("upload root is not under /media/")
    parts = root[len("/media/"):].split("/")
    if any(p in ("", ".", "..") or "\x00" in p for p in parts):
        raise ValueError("noncanonical upload root")
    temp_name = ".lartheca-upload-" + journal_id + ".part"
    if record.get("temp") != root + "/" + temp_name:
        raise ValueError("invalid temporary upload path")
    target = media.joinpath(*parts)
    if target.resolve() != target:
        raise ValueError("upload root resolves through a symlink")
    record["root"] = str(target)
    record["temp"] = str(target / temp_name)
    return record


def main():
    source, destination, media = map(Path, sys.argv[1:])
    count = 0
    for path in sorted(source.glob("*.json")):
        try:
            if path.is_symlink() or not path.is_file() or not ID.fullmatch(path.stem):
                raise ValueError("invalid journal filename or type")
            with path.open("rb") as file:
                raw = file.read(8193)
            if len(raw) > 8192:
                raise ValueError("journal exceeds size limit")
            record = remap(json.loads(raw), path.stem, media)
            encoded = json.dumps(record, ensure_ascii=False).encode("utf-8")
            if len(encoded) > 8192:
                raise ValueError("remapped journal exceeds size limit")
            with (destination / path.name).open("xb") as file:
                file.write(encoded)
            count += 1
        except (OSError, ValueError, TypeError, RecursionError) as err:
            print(f"Cannot import upload journal {path.name}: {err}", file=sys.stderr)
            return 1
    print(f"Preserved {count} upload journal(s) in native configuration.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
