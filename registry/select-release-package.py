"""Validate an attested single-package plugin release and list the archive if it is unpublished.

Usage: select-release-package.py <@scope/name> <downloads> <index.json> <tag>
The release must hold exactly SHA256SUMS and <scope>-<name>-<version>.tgz.
"""

import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile


NAME_RE = re.compile(r"@([a-z0-9][a-z0-9-]*)/([a-z0-9][a-z0-9-]*)", re.ASCII)


def select(name, downloads, index, tag):
    scope = NAME_RE.fullmatch(name)
    if not scope:
        raise ValueError(f"invalid package name {name!r}")
    stem = re.escape(f"{scope[1]}-{scope[2]}")
    checksum_line = re.compile(rf"([0-9a-f]{{64}})  ({stem}-([0-9][\w.+-]*)\.tgz)", re.ASCII)
    published = {
        (plugin["name"], version["version"]): version
        for plugin in json.loads(index.read_text())["plugins"]
        for version in plugin["versions"]
    }
    lines = (downloads / "SHA256SUMS").read_text(encoding="ascii").splitlines()
    if len(lines) != 1:
        raise ValueError(f"SHA256SUMS must list exactly one {name} archive")
    match = checksum_line.fullmatch(lines[0])
    if not match:
        raise ValueError(f"invalid checksum entry: {lines[0]!r}")
    digest, filename, version = match.groups()
    if tag != f"v{version}":
        raise ValueError(f"release {tag} does not match archive version {version}")
    if {file.name for file in downloads.iterdir()} != {"SHA256SUMS", filename}:
        raise ValueError(f"the release must contain exactly the {name} archive and SHA256SUMS")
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
    if (manifest.get("name"), manifest.get("version")) != (name, version):
        raise ValueError(f"package.json does not match {filename}")

    existing = published.get((name, version))
    if existing is None:
        return [archive]
    if (existing["sha256"], existing["size"]) != (digest, archive.stat().st_size):
        raise ValueError(f"{name}@{version} is published with different contents; bump its version")
    return []


if __name__ == "__main__":
    try:
        if len(sys.argv) != 5:
            raise ValueError("usage: select-release-package.py <@scope/name> <downloads> <index.json> <tag>")
        for package in select(sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3]), sys.argv[4]):
            print(package.resolve())
    except (KeyError, OSError, ValueError, tarfile.TarError) as exc:
        sys.exit(f"{sys.argv[1] if len(sys.argv) > 1 else 'release'} market: {exc}")
