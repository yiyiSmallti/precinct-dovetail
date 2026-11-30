"""Validate an attested precinct-cli release and list the unpublished archives."""

import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile


PROVIDERS = {"dingtalk", "feishu", "github", "gitlab", "tmeet", "wecom"}
CHECKSUM_LINE = re.compile(r"([0-9a-f]{64})  (precinct-([a-z]+)-cli-([\w.+-]+)\.tgz)", re.ASCII)


def select(downloads, index):
    published = {
        (plugin["name"], version["version"]): version
        for plugin in json.loads(index.read_text())["plugins"]
        for version in plugin["versions"]
    }
    remaining = PROVIDERS.copy()
    filenames = {"SHA256SUMS"}
    new_packages = []
    for line in (downloads / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        match = CHECKSUM_LINE.fullmatch(line)
        if not match:
            raise ValueError(f"invalid checksum entry: {line!r}")
        digest, filename, provider, version = match.groups()
        if provider not in remaining:
            raise ValueError(f"unexpected or repeated CLI provider: {provider}")
        remaining.remove(provider)
        filenames.add(filename)
        archive = downloads / filename
        checksum = hashlib.sha256()
        with archive.open("rb") as file:
            for chunk in iter(lambda: file.read(1 << 20), b""):
                checksum.update(chunk)
        if checksum.hexdigest() != digest:
            raise ValueError(f"checksum mismatch for {filename}")
        name = f"@precinct/{provider}-cli"
        with tarfile.open(archive, "r:gz") as tar:
            member = tar.getmember("package/package.json")
            if not member.isfile() or member.size > 1 << 20:
                raise ValueError(f"invalid package.json in {filename}")
            manifest = json.load(tar.extractfile(member))
        if (manifest.get("name"), manifest.get("version")) != (name, version):
            raise ValueError(f"package.json does not match {filename}")

        existing = published.get((name, version))
        if existing is None:
            new_packages.append(archive)
        elif (existing["sha256"], existing["size"]) != (digest, archive.stat().st_size):
            raise ValueError(f"{name}@{version} is published with different contents; bump its version")
    if remaining or {file.name for file in downloads.iterdir()} != filenames:
        raise ValueError("the release must contain exactly one archive per CLI and SHA256SUMS")
    return new_packages


if __name__ == "__main__":
    try:
        for package in select(Path(sys.argv[1]), Path(sys.argv[2])):
            print(package.resolve())
    except (KeyError, OSError, ValueError, tarfile.TarError) as exc:
        sys.exit(f"CLI market: {exc}")
