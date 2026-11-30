#!/usr/bin/env python3
"""Prepare exact Linux/Web Beta archives and publish one explicitly selected prerelease."""

import argparse
import hashlib
import os
from pathlib import Path
import re
import subprocess
import sys


def check(ok, message):
    if not ok:
        raise ValueError(message)


def output(*args):
    return subprocess.check_output(args, text=True).strip()


def approved_target():
    tag = os.environ["RELEASE_TAG"]
    commit = os.environ["APPROVED_COMMIT"]
    check(os.environ["GITHUB_REF"] == "refs/heads/main", "dispatch must use the main branch")
    check(re.fullmatch(r"v2\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-beta\.(0|[1-9][0-9]*)", tag), "invalid Beta tag")
    check(re.fullmatch("[0-9a-f]{40}", commit) and commit == os.environ["GITHUB_SHA"], "invalid workflow commit")
    check(output("git", "rev-parse", "HEAD") == commit and
          output("git", "rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}") == commit,
          "checkout, approved commit and version tag must match")
    version = tag[1:]
    check(f"VERSION ?= {version}" in Path("Makefile").read_text().splitlines() and
          f'var Version = "{version}"' in Path("internal/cli/version.go").read_text().splitlines(),
          "tag differs from the product version")
    archives = {}
    for arch in ("amd64", "arm64"):
        expected = os.environ.get(arch.upper() + "_SHA256", "")
        if expected:
            check(re.fullmatch("[0-9a-f]{64}", expected), f"invalid {arch} archive SHA-256")
            archives[arch] = expected
    check(archives, "select at least one archive by SHA-256")
    return tag, commit, archives


def verify_archives(directory, version, archives):
    files = []
    for arch, expected in archives.items():
        name = f"arun-{version}-linux-{arch}.tar.gz"
        archive = directory / name
        checksum = directory / (name + ".sha256")
        check(archive.is_file() and not archive.is_symlink() and hashlib.sha256(archive.read_bytes()).hexdigest() == expected,
              f"{arch} archive differs from the approved SHA-256")
        check(checksum.is_file() and not checksum.is_symlink() and checksum.read_bytes() == f"{expected}  {name}\n".encode(),
              f"{arch} checksum file differs from the approved SHA-256")
        files.extend([str(archive), str(checksum)])
    return files


def verify_remote(repo, tag, commit):
    def ref(path):
        return output("gh", "api", f"repos/{repo}/git/{path}", "--jq", '.object.type + " " + .object.sha').split()
    check(ref("ref/heads/main") == ["commit", commit], "main moved after the dispatch")
    kind, target = ref("ref/tags/" + tag)
    if kind == "tag":
        kind, target = ref("tags/" + target)
    check((kind, target) == ("commit", commit), "remote tag differs from the approved commit")
    existing = output("gh", "api", "--paginate", f"repos/{repo}/releases?per_page=100", "--jq", ".[].tag_name")
    check(tag not in existing.splitlines(), "a release or draft already exists for this version")


def run(mode, directory):
    tag, commit, archives = approved_target()
    version = tag[1:]
    if mode == "build":
        directory.mkdir(mode=0o700)
        for arch in archives:
            subprocess.run([sys.executable, "scripts/package-beta.py", "--arch", arch, "--version", version,
                            "--output", str(directory)], check=True)
    files = verify_archives(directory, version, archives)
    if mode == "publish":
        repo = os.environ["GITHUB_REPOSITORY"]
        check(repo == "hakobune8/arun", "unexpected repository")
        verify_remote(repo, tag, commit)
        subprocess.run(["gh", "release", "create", tag, "--repo", repo, "--target", commit, "--verify-tag",
                        "--prerelease", "--latest=false", "--title", f"ARUN {tag}", "--notes", "Linux/Web Beta.",
                        *files], check=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["build", "publish"])
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        run(args.mode, args.directory)
    except (ValueError, KeyError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"Distribution stopped: {error}")
