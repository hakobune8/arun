#!/usr/bin/env python3
"""Create a fresh ARUN 2.0 catalog and an example grant per local Git repository."""

import argparse
import hashlib
import json
import os
from datetime import datetime, timedelta, timezone
from pathlib import Path
import re
import subprocess

ARTIFACT = "arun-beta-welcome.txt"


def git(repo, *args):
    return subprocess.check_output(
        ["git", "-C", str(repo), *args], text=True, stderr=subprocess.PIPE
    ).strip()


def overlaps(a, b):
    return a == b or a in b.parents or b in a.parents


def write_json(path, value):
    with path.open("x", encoding="utf-8") as file:
        json.dump(value, file, ensure_ascii=False, indent=2)
        file.write("\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", required=True, type=Path, help="new 2.0 configuration and state directory")
    parser.add_argument("--owner", required=True, help="GitHub login authorized to register and start these projects")
    parser.add_argument("--repo", required=True, type=Path, action="append", help="existing Git worktree (repeat per project)")
    args = parser.parse_args()
    root = args.root.resolve()
    owner = args.owner.strip()
    if not owner:
        parser.error("specify a GitHub login with --owner")
    if root.exists():
        parser.error("--root must be a new directory; choose a fresh path for 2.0")
    projects = []
    repositories = []
    common_dirs = set()
    grants = []
    expires = (datetime.now(timezone.utc) + timedelta(days=7)).replace(microsecond=0).isoformat()
    for index, path in enumerate(args.repo, start=1):
        try:
            repo = Path(git(path, "rev-parse", "--show-toplevel")).resolve()
            base = git(repo, "rev-parse", "--verify", "HEAD^{commit}")
            common_dir = (repo / git(repo, "rev-parse", "--git-common-dir")).resolve(strict=True)
            existing = git(repo, "ls-tree", "--name-only", base, "--", ARTIFACT)
        except (OSError, subprocess.CalledProcessError) as err:
            parser.error(f"provide a local Git worktree with a commit: {path} ({err})")
        if not re.fullmatch(r"[a-f0-9]{40}", base):
            parser.error(f"the Native adapter requires a SHA-1 repository: {repo}")
        if overlaps(root, repo) or any(overlaps(repo, other) for other in repositories):
            parser.error("choose separate repositories and keep the 2.0 directory outside them")
        if existing:
            parser.error(f"{repo}: the example artifact {ARTIFACT} already exists at HEAD")
        if common_dir in common_dirs:
            parser.error(f"choose separate Git repositories; worktrees share {common_dir}")
        repositories.append(repo)
        common_dirs.add(common_dir)
        project = f"project-{index}"
        content = f"ARUN 2.0 Beta {project}\n"
        projects.append({"id": project, "name": f"{repo.name} ({project})", "config": str(root / f"{project}.json")})
        grants.append({
            "repository": str(repo), "directory": str(root / project),
            "plan": {
                "goal": project, "phase": "first-phase", "version": "1", "owner": owner,
                "expires": expires, "operations": ["build", "verify", "decide"], "budget": 1,
                "packages": [{
                    "id": "WP-01", "baseSHA": base, "humanGate": True,
                    "contract": {"version": "welcome-v1", "target_os": "linux", "conditions": [{
                        "id": "welcome", "path": ARTIFACT, "sha256": hashlib.sha256(content.encode()).hexdigest(),
                    }]},
                    "attempts": [{"units": 1, "meter": "files", "edits": [{"path": ARTIFACT, "content": content}]}],
                }],
            },
        })
    os.umask(0o077)
    root.mkdir(mode=0o700, parents=True)
    (root / "registry").mkdir(mode=0o700)
    for entry, grant in zip(projects, grants):
        Path(grant["directory"]).mkdir(mode=0o700)
        write_json(Path(entry["config"]), grant)
    # Publish the catalog last so a partial setup cannot start a phase.
    write_json(root / "catalog.json", {"directory": str(root / "registry"), "registrars": [owner], "projects": projects})
    print(root / "catalog.json")


if __name__ == "__main__":
    main()
