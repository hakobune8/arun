#!/usr/bin/env python3
"""Build Web assets from a sealed proposal with the installed macOS toolchain."""

import argparse
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import tarfile
import tempfile


STATIC = Path("internal/server/static")
SOURCE = PurePosixPath("web/src")
SAFE_PART = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.-]*")
PROFILE = """(version 1)
(deny default)
(import "dyld-support.sb")
(allow mach-bootstrap)
(allow file-read-metadata)
(allow file-read* file-map-executable
  (subpath "/System/Library") (subpath "/usr/lib") (subpath "/private/preboot/Cryptexes/OS")
  (subpath "/opt/homebrew/opt") (subpath "/opt/homebrew/Cellar")
  (literal (param "NODE")) (subpath (param "WORK")))
(allow process-exec (literal (param "NODE")))
(allow file-read* file-write* (subpath (param "WORK")) (literal "/dev/null"))
(allow file-read-data (literal "/dev/urandom"))
(allow sysctl-read)
(allow signal (target self))
"""


def git(repo, *args):
    return subprocess.check_output(
        ["git", "--no-replace-objects", "-C", repo, *args],
        env={"PATH": os.environ["PATH"], "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
             "GIT_TERMINAL_PROMPT": "0", "GIT_NO_LAZY_FETCH": "1"},
    )


def apply_source(work, edits):
    seen = set()
    for edit in edits:
        name = edit["path"]
        path = PurePosixPath(name)
        if not path.is_relative_to(SOURCE) or str(path) != name or len(path.parts) < 3 or name.casefold() in seen or any(
            not SAFE_PART.fullmatch(part) or part.endswith(".") for part in path.parts
        ):
            raise ValueError("the Web builder accepts only unique paths under web/src")
        seen.add(name.casefold())
        destination = work / path
        if set(edit) == {"path", "delete"} and edit["delete"] is True:
            destination.unlink()
        elif set(edit) <= {"path", "content", "delete"} and isinstance(edit.get("content"), str) and edit["content"] and not edit.get("delete"):
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(edit["content"], encoding="utf-8")
        else:
            raise ValueError("invalid source edit")


def static_files(work):
    files = {}
    for path in (work / STATIC).rglob("*"):
        if path.is_symlink() or not (path.is_file() or path.is_dir()):
            raise ValueError("the Web build emitted an unsupported file type")
        if path.is_file():
            files[path.relative_to(work).as_posix()] = path.read_bytes()
    return files


def web_build(work, node, modules):
    prefix = [
        "/usr/bin/sandbox-exec", "-D", f"NODE={node}", "-D", f"WORK={work}",
        "-p", PROFILE, node,
    ]
    env = {"HOME": str(work), "TMPDIR": str(work), "PATH": "/nonexistent", "LC_ALL": "C", "OPENSSL_CONF": "/dev/null"}
    for program, command in [("typescript/bin/tsc", "-b"), ("vite/bin/vite.js", "build")]:
        subprocess.run([*prefix, modules / program, command], cwd=work / "web", env=env, check=True, timeout=120)


def build_receipt(repo, toolchain, node, proposal_file):
    raw = proposal_file.read_bytes()
    source = json.loads(raw)
    base = source["baseSHA"]
    if not re.fullmatch(r"[a-f0-9]{40}", base) or git(repo, "cat-file", "-t", base) != b"commit\n":
        raise ValueError("the source proposal requires a full base commit")
    if not source.get("edits") or not source.get("model") or source["model"].get("sourceProposalSHA256"):
        raise ValueError("the input must be a sealed source proposal before the Web build")
    lock = git(repo, "show", base + ":web/package-lock.json")
    if lock != (toolchain / "package-lock.json").read_bytes():
        raise ValueError("the trusted Web toolchain lock does not match the approved base")
    modules = (toolchain / "node_modules").resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="arun-model-web-") as directory:
        work = Path(directory).resolve()
        archive = git(repo, "archive", base, "web", str(STATIC))
        with tarfile.open(fileobj=io.BytesIO(archive)) as bundle:
            if any(not (member.isfile() or member.isdir()) for member in bundle):
                raise ValueError("the approved Web tree contains an unsupported file type")
            bundle.extractall(work, filter="data")
        before = static_files(work)
        apply_source(work, source["edits"])
        build_modules = work / "web/node_modules"
        shutil.copytree(modules, build_modules, symlinks=True, ignore=shutil.ignore_patterns(".tmp", ".vite-temp"))
        web_build(work, node, build_modules)
        after = static_files(work)
        if "internal/server/static/index.html" not in after:
            raise ValueError("the Web build did not produce its entry point")
        updates = [
            {"path": name, "content": value.decode("utf-8")}
            for name, value in sorted(after.items()) if before.get(name) != value
        ]
        updates += [{"path": name, "delete": True} for name in sorted(before.keys() - after.keys())]
    if not updates:
        raise ValueError("the Web source edit did not change generated assets")
    return {"sourceProposalSHA256": hashlib.sha256(raw).hexdigest(), "baseSHA": base, "edits": updates}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", type=Path, required=True)
    parser.add_argument("--toolchain", type=Path, required=True, help="trusted Web directory with pinned installed dependencies")
    parser.add_argument("--node", type=Path, required=True)
    parser.add_argument("--proposal", type=Path, required=True)
    parser.add_argument("--receipt", type=Path, required=True)
    args = parser.parse_args()
    if not shutil.which("sandbox-exec"):
        parser.error("the macOS sandbox is required")
    receipt = build_receipt(args.repo.resolve(strict=True), args.toolchain.resolve(strict=True),
                            args.node.resolve(strict=True), args.proposal.resolve(strict=True))
    directory = args.receipt.parent.resolve(strict=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=directory) as output:
        json.dump(receipt, output, ensure_ascii=False, separators=(",", ":"))
        output.flush()
        os.fsync(output.fileno())
        os.link(output.name, directory / args.receipt.name)
        fd = os.open(directory, os.O_RDONLY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


if __name__ == "__main__":
    main()
