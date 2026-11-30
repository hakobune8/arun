#!/usr/bin/env python3
"""Build a local Linux/Web Beta candidate from the embedded Web assets."""

import argparse
import gzip
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=("amd64", "arm64"), required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if not re.fullmatch(r"2\.\d+\.\d+-beta\.\d+", args.version):
        parser.error("--version must be a 2.x Beta version, e.g. 2.0.0-beta.1")
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=True)
    product = f"arun-{args.version}-linux-{args.arch}"
    with tempfile.TemporaryDirectory(dir=out) as temporary:
        stage = Path(temporary)
        binary = stage / "arun"
        env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": args.arch, "GOWORK": "off"}
        subprocess.run([
            "go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly",
            "-ldflags", f"-s -w -buildid= -X github.com/hakobune8/arun/internal/cli.Version={args.version}",
            "-o", str(binary), "./cmd/arun",
        ], cwd=ROOT, env=env, check=True)
        files = {"bin/arun": binary}
        for name in (".env.example", "LICENSE", "NOTICE", "docs/arun-2.0-install.md",
                     "docs/arun-1.x-end-of-support.md", "docs/arun-2.0-recovery.md",
                     "scripts/beta-recovery.py", "examples/beta/init-projects.py"):
            files[name] = ROOT / name
        archive = stage / (product + ".tar.gz")
        with archive.open("wb") as stream:
            with gzip.GzipFile(filename="", mode="wb", fileobj=stream, mtime=0) as compressed:
                with tarfile.open(fileobj=compressed, mode="w|", format=tarfile.USTAR_FORMAT) as tar:
                    for name, source in sorted(files.items()):
                        info = tarfile.TarInfo(product + "/" + name)
                        info.mode = 0o755 if name == "bin/arun" else 0o644
                        info.size = source.stat().st_size
                        with source.open("rb") as content:
                            tar.addfile(info, content)
        checksum = stage / (archive.name + ".sha256")
        checksum.write_text(hashlib.sha256(archive.read_bytes()).hexdigest() + "  " + archive.name + "\n")
        archive.replace(out / archive.name)
        checksum.replace(out / checksum.name)
    print(out / archive.name)


if __name__ == "__main__":
    main()
