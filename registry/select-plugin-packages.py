"""Validate the Alcove plugins this repository built and list the unpublished archives."""

import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile


PLUGINS = {"daily", "cloister", "browser", "computer-use"}
CHECKSUM_LINE = re.compile(r"([0-9a-f]{64})  (precinct-([a-z]+(?:-[a-z]+)*)-([0-9][\w.+-]*)\.tgz)", re.ASCII)


def select(downloads, index):
    published = {
        (plugin["name"], version["version"]): version
        for plugin in json.loads(index.read_text())["plugins"]
        for version in plugin["versions"]
    }
    remaining = PLUGINS.copy()
    filenames = {"SHA256SUMS"}
    new_packages = []
    for line in (downloads / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        match = CHECKSUM_LINE.fullmatch(line)
        if not match:
            raise ValueError(f"invalid checksum entry: {line!r}")
        digest, filename, plugin, version = match.groups()
        if plugin not in remaining:
            raise ValueError(f"unexpected or repeated plugin: {plugin}")
        remaining.remove(plugin)
        filenames.add(filename)
        archive = downloads / filename
        checksum = hashlib.sha256()
        with archive.open("rb") as file:
            for chunk in iter(lambda: file.read(1 << 20), b""):
                checksum.update(chunk)
        if checksum.hexdigest() != digest:
            raise ValueError(f"checksum mismatch for {filename}")
        name = f"@precinct/{plugin}"
        with tarfile.open(archive, "r:gz") as tar:
            member = tar.getmember("package/package.json")
            if not member.isfile() or member.size > 1 << 20:
                raise ValueError(f"invalid package.json in {filename}")
            manifest = json.load(tar.extractfile(member))
        if (manifest.get("name"), manifest.get("version")) != (name, version):
            raise ValueError(f"package.json does not match {filename}")

        # Builds are not byte-for-byte reproducible: a version already in the index is left as published.
        if (name, version) not in published:
            new_packages.append(archive)
    if remaining or {file.name for file in downloads.iterdir()} != filenames:
        raise ValueError("the build must contain exactly one archive per plugin and SHA256SUMS")
    return new_packages


if __name__ == "__main__":
    try:
        for package in select(Path(sys.argv[1]), Path(sys.argv[2])):
            print(package.resolve())
    except (KeyError, OSError, ValueError, tarfile.TarError) as exc:
        sys.exit(f"Alcove plugin market: {exc}")
