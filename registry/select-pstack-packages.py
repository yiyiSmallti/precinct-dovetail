"""Validate an attested precinct-pstack release and list the archive if it is unpublished."""

import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile


NAME = "@precinct/pstack"
CHECKSUM_LINE = re.compile(r"([0-9a-f]{64})  (precinct-pstack-([0-9][\w.+-]*)\.tgz)", re.ASCII)


def select(downloads, index, tag):
    published = {
        (plugin["name"], version["version"]): version
        for plugin in json.loads(index.read_text())["plugins"]
        for version in plugin["versions"]
    }
    lines = (downloads / "SHA256SUMS").read_text(encoding="ascii").splitlines()
    if len(lines) != 1:
        raise ValueError("SHA256SUMS must list exactly one pstack archive")
    match = CHECKSUM_LINE.fullmatch(lines[0])
    if not match:
        raise ValueError(f"invalid checksum entry: {lines[0]!r}")
    digest, filename, version = match.groups()
    if tag != f"v{version}":
        raise ValueError(f"release {tag} does not match archive version {version}")
    if {file.name for file in downloads.iterdir()} != {"SHA256SUMS", filename}:
        raise ValueError("the release must contain exactly the pstack archive and SHA256SUMS")
    archive = downloads / filename
    checksum = hashlib.sha256()
    with archive.open("rb") as file:
        for chunk in iter(lambda: file.read(1 << 20), b""):
            checksum.update(chunk)
    if checksum.hexdigest() != digest:
        raise ValueError(f"checksum mismatch for {filename}")
    with tarfile.open(archive, "r:gz") as tar:
        member = tar.getmember("package/package.json")
        if not member.isfile() or member.size > 1 << 20:
            raise ValueError(f"invalid package.json in {filename}")
        manifest = json.load(tar.extractfile(member))
    if (manifest.get("name"), manifest.get("version")) != (NAME, version):
        raise ValueError(f"package.json does not match {filename}")

    existing = published.get((NAME, version))
    if existing is None:
        return [archive]
    if (existing["sha256"], existing["size"]) != (digest, archive.stat().st_size):
        raise ValueError(f"{NAME}@{version} is published with different contents; bump its version")
    return []


if __name__ == "__main__":
    try:
        for package in select(Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]):
            print(package.resolve())
    except (KeyError, OSError, ValueError, tarfile.TarError) as exc:
        sys.exit(f"pstack market: {exc}")
