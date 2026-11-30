#!/usr/bin/env python3
"""Offline backup, verification and side-by-side restore for the Linux/Web Native profile."""

import argparse
import base64
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tempfile


def require(condition, message):
    if not condition:
        raise ValueError(message)


def load(path):
    return json.loads(path.read_bytes())


def dump(path, data):
    with path.open("x", encoding="utf-8") as stream:
        json.dump(data, stream, sort_keys=True, indent=2, ensure_ascii=False)
        stream.write("\n")


def checksum(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def fingerprint(data):
    return hashlib.sha256(json.dumps(data, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def identifier(value):
    require(isinstance(value, str) and re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,63}", value), "invalid project ID")
    return value


def overlap(a, b):
    a, b = Path(a).resolve(), Path(b).resolve()
    return a == b or a in b.parents or b in a.parents


@contextmanager
def new_directory(path):
    require(path.is_absolute(), "use an absolute destination")
    path.mkdir(mode=0o700, exist_ok=False)
    try:
        yield
    except BaseException:
        shutil.rmtree(path)
        raise


def inventory(root, exclude_manifest=False):
    files = {}
    directories = []
    def onerror(error):
        raise error
    for here, dirs, names in os.walk(root, onerror=onerror):
        for name in dirs + names:
            path = Path(here) / name
            rel = path.relative_to(root).as_posix()
            mode = path.lstat().st_mode
            if stat.S_ISDIR(mode):
                directories.append(rel)
            elif stat.S_ISREG(mode):
                if not (exclude_manifest and rel == "manifest.json"):
                    files[rel] = checksum(path)
            else:
                raise ValueError(f"unsupported non-regular entry: {path}")
    return {"directories": sorted(directories), "files": files}


def copy_tree(source, dest):
    before = inventory(source)
    dest.mkdir(mode=0o700)
    for rel in before["directories"]:
        (dest / rel).mkdir(mode=0o700)
    for rel, digest in before["files"].items():
        shutil.copyfile(source / rel, dest / rel)
        require(checksum(dest / rel) == digest, f"file changed during copy: {rel}")
    require(inventory(source) == before, f"source changed during copy: {source}")


def git(repo, *args, **kwargs):
    env = {"PATH": "/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
           "GIT_NO_REPLACE_OBJECTS": "1", "GIT_NO_LAZY_FETCH": "1", "GIT_TERMINAL_PROMPT": "0",
           "LC_ALL": "C"}
    return subprocess.run(["git", "-C", str(repo), *args], env=env, check=True,
                          stderr=subprocess.PIPE, **kwargs)


def base_pack(repo, commits, dest):
    with dest.open("xb") as stream:
        git(repo, "pack-objects", "--stdout", "--revs", input=("\n".join(commits) + "\n").encode(), stdout=stream)


def restore_repo(pack, commits, dest):
    dest.mkdir(mode=0o700)
    git(dest, "init", "--quiet", "--bare", "--template=")
    with pack.open("rb") as stream:
        git(dest, "index-pack", "--stdin", stdin=stream, stdout=subprocess.DEVNULL)
    for index, commit in enumerate(commits):
        require(git(dest, "cat-file", "-t", commit, stdout=subprocess.PIPE).stdout.strip() == b"commit",
                "source base commit unavailable")
        git(dest, "update-ref", f"refs/heads/base-{index + 1}", commit)
    git(dest, "symbolic-ref", "HEAD", "refs/heads/base-1")
    git(dest, "fsck", "--full", "--no-dangling", stdout=subprocess.DEVNULL)


def grant_identity(grant):
    supported = {"repository", "directory", "plan", "evidencePolicy", "independentVerifier"}
    require(not set(grant).difference(supported), "unsupported external storage, worker or automatic start")
    plan = grant["plan"]
    for wp in plan["packages"]:
        require(not wp.get("publication") and not any(c.startswith("engine:") and c != "engine:native" for c in wp.get("capabilities", [])),
                "only built-in Native and local candidates are supported")
        require(not any(a.get("proposalPaths") for a in wp["attempts"]), "external proposal input is unsupported")
    bases = sorted({wp["baseSHA"] for wp in plan["packages"]})
    require(bases and all(re.fullmatch("[0-9a-f]{40}", c) for c in bases), "invalid source base")
    verifier = grant.get("independentVerifier")
    key = verifier["publicKey"] if verifier else None
    if verifier:
        require(verifier.get("targetOS") == "linux" and re.fullmatch("[0-9a-f]{64}", key), "invalid verifier pin")
        for wp in plan["packages"]:
            require("verifier:" + key in wp.get("capabilities", []), "package verifier differs from installed key")
    # The product excludes exactly these live authorization fields from the execution plan identity.
    immutable = {k: v for k, v in plan.items() if k not in {"delegates", "revoked"}}
    return {"baseCommits": bases, "executionInputsSHA256": fingerprint(immutable), "verifierPublicKey": key}


def signed_files(evidence, key):
    independent = evidence / "independent"
    if not key:
        require(not independent.exists(), "signed evidence requires the current verifier pin")
        return {}
    require(independent.is_dir(), "missing independent verifier store")
    results = {}
    with tempfile.TemporaryDirectory() as temporary:
        scratch = Path(temporary)
        pub = scratch / "public.der"
        pub.write_bytes(bytes.fromhex("302a300506032b6570032100" + key))
        for receipt in independent.glob("*/*/receipt.json"):
            job = receipt.parent
            require(job.parent.name == key, "receipt uses a different verifier")
            envelope = load(receipt)
            raw = base64.b64decode(envelope["Payload"], validate=True)
            signature = base64.b64decode(envelope["Signature"], validate=True)
            (scratch / "payload").write_bytes(raw)
            (scratch / "signature").write_bytes(signature)
            checked = subprocess.run(["openssl", "pkeyutl", "-verify", "-pubin", "-keyform", "DER", "-inkey", str(pub),
                                      "-rawin", "-in", str(scratch / "payload"), "-sigfile", str(scratch / "signature")],
                                     capture_output=True)
            require(checked.returncode == 0, "independent verifier signature mismatch")
            payload = json.loads(raw)
            require(payload["Version"] == 1 and payload["JobID"] == job.name, "signed job binding mismatch")
            installed = inventory(job / "evidence")["files"]
            expected = {path: hashlib.sha256(base64.b64decode(blob, validate=True)).hexdigest()
                        for path, blob in payload["Files"].items()}
            require(installed == expected, "installed evidence differs from the signed payload")
            result = payload["Result"]
            results[result["manifest_sha256"]] = (result, job / "evidence")
    return results


def project_summary(directory, project, identity):
    phase_file = directory / "controller" / "phase.json"
    phase = load(phase_file)
    require(phase["projectId"] == project and phase["schema"] == 1, "state is bound to a different project or schema")
    ledger = phase["ledger"]
    require(ledger["reserved"] == 0 and ledger["remaining"] == ledger["limit"] - ledger["spent"],
            "unsettled or inconsistent budget")
    repo = directory / "native" / "candidates.git"
    require(not (repo / "objects/info/alternates").exists(), "candidate store needs external Git objects")
    git(repo, "fsck", "--full", "--no-dangling", stdout=subprocess.DEVNULL)
    lines = git(repo, "for-each-ref", "--format=%(refname) %(objectname)", stdout=subprocess.PIPE).stdout.decode().splitlines()
    refs = dict(line.split() for line in lines)
    evidence = directory / "evidence"
    signed = signed_files(evidence, identity["verifierPublicKey"])
    manifests, blobs, executions = set(), set(), []
    targets = {}
    work_states = {}
    for wp, work in phase["work"].items():
        require(work["state"] in {"accepted", "awaiting_acceptance", "verified", "rejected", "changes_requested"},
                f"work is not at a supported offline checkpoint: {wp} {work['state']}")
        work_states[wp] = work["state"]
        for attempt in work.get("attempts", []):
            execution = attempt["id"]
            candidate = attempt["candidateSHA"]
            tag = hashlib.sha256(execution.encode()).hexdigest()
            require(attempt["terminated"] and refs.get("refs/rdad/executions/" + tag) == candidate and
                    "refs/rdad/handles/" + tag in refs, f"candidate or Native handle ref mismatch: {execution}")
            handle = json.loads(git(repo, "cat-file", "blob", refs["refs/rdad/handles/" + tag], stdout=subprocess.PIPE).stdout)
            require(handle["id"] == execution and handle["base"] == attempt["baseSHA"] and
                    handle["attempt"] == attempt["number"] and handle["state"] == "stopped" and handle["candidate"] == candidate,
                    f"Native handle binding mismatch: {execution}")
            executions.append(execution)
            for result in [attempt["verification"], *attempt.get("rechecks", [])]:
                mid = result["manifest_sha256"]
                require(re.fullmatch("[0-9a-f]{64}", mid), "invalid verification digest")
                base = evidence
                if identity["verifierPublicKey"]:
                    require(mid in signed and signed[mid][0] == result, "recorded result has no matching signed receipt")
                    base = signed[mid][1]
                mfile = base / "manifests" / (mid + ".json")
                manifest = load(mfile)
                require(checksum(mfile) == mid and manifest == result["manifest"] and
                        manifest["execution_id"] == execution and manifest["commit"] == candidate,
                        "manifest, execution or candidate mismatch")
                manifests.add(mid)
                targets[(wp, candidate, mid)] = manifest
                digests = [r.get("artifact_sha256") for r in manifest["conditions"]]
                digests.extend(r["sha256"] for r in manifest.get("outputs", []))
                for value in filter(None, digests):
                    require(re.fullmatch("[0-9a-f]{64}", value) and checksum(base / "blobs" / value) == value,
                            "artifact digest mismatch")
                    blobs.add(value)
    requests = phase.get("requests", {})
    for wp, work in phase["work"].items():
        if work["state"] in {"accepted", "awaiting_acceptance", "rejected", "changes_requested"}:
            request = requests.get(work.get("requestId"))
            require(request and work.get("attempts") and request["wp"] == wp and
                    request["target"]["candidateSHA"] == work["attempts"][-1]["candidateSHA"],
                    "work and current gate are inconsistent")
    for request in requests.values():
        target = request["target"]
        manifest = targets.get((request["wp"], target["candidateSHA"], target["manifestSHA256"]))
        require(manifest and target["contractVersion"] == manifest["contract_version"] and
                target["contractSHA256"] == manifest["contract_sha256"], "gate target missing from its work evidence")
        expected = {row["path"]: row["artifact_sha256"] for row in manifest["conditions"]}
        expected.update({row["path"]: row["sha256"] for row in manifest.get("outputs", [])})
        actual = {row["path"]: row["sha256"] for row in target["artifacts"]}
        require(expected == actual and len(actual) == len(target["artifacts"]), "gate artifacts differ from verified result")
    events = phase.get("events", [])
    decided = set()
    for event in events:
        if event["action"] != "gate_decided":
            continue
        rid = event["requestId"]
        request = requests[rid]
        decision = request["decision"]
        target = request["target"]
        require(rid not in decided and event["wp"] == request["wp"] and event["decision"] == decision["action"] and
                event["actor"] == decision["actor"] and event.get("reason", "") == decision.get("reason", "") and
                event["outcome"] == request["state"], "decision history differs from its gate")
        # Older events lack these two fields; their immutable request still retains the complete target.
        if "candidateSHA" in event or "manifestSHA256" in event:
            require(event["candidateSHA"] == target["candidateSHA"] and event["manifestSHA256"] == target["manifestSHA256"],
                    "decision history points to different evidence")
        decided.add(rid)
    require(decided == {rid for rid, request in requests.items() if request.get("decision")}, "missing decision history")
    return {"projectId": project, "planSHA256": phase["planSHA256"], "phaseSHA256": checksum(phase_file),
            "ledger": ledger, "workStates": work_states, "executionIds": sorted(executions), "candidateRefs": refs,
            "manifests": sorted(manifests), "artifacts": sorted(blobs), "receiptCount": len(signed),
            "eventCount": len(events), "eventsSHA256": fingerprint(events), "decisionCount": sum(bool(r.get("decision")) for r in requests.values()),
            "pendingRequestCount": sum(r["state"] == "pending" for r in requests.values())}


def catalog_projects(catalog):
    ids = [identifier(p["id"]) for p in catalog["projects"]]
    require(ids and len(ids) == len(set(ids)), "missing or duplicate catalog entries")
    return {p["id"]: p for p in catalog["projects"]}


def original_binding(project, spec, grant):
    return {"id": project, "config": spec["config"], "repository": grant["repository"], "state": grant["directory"]}


def backup(args):
    catalog_path = protected(args.catalog.absolute())
    cat = load(catalog_path)
    registry = protected(Path(cat["directory"]), directory=True)
    require(not registry.stat().st_mode & 0o077, "source registry must be private")
    specs = catalog_projects(cat)
    require({x.stem for x in registry.glob("*.json")} == set(specs), "catalog and registered project IDs differ")
    roots = [registry, catalog_path]
    entries = {}
    for project, spec in specs.items():
        config = Path(spec["config"])
        grant = load(protected(config))
        binding = load(protected(registry / (project + ".json")))
        state_root = protected(Path(grant["directory"]), directory=True)
        require(not state_root.stat().st_mode & 0o077, "source state must be private")
        require(binding == original_binding(project, spec, grant), "registered paths differ from the current catalog or grant")
        identity = grant_identity(grant)
        entries[project] = {"binding": binding, "identity": identity}
        roots.extend([config, Path(binding["state"]), Path(binding["repository"])])
    for index, path in enumerate(roots):
        require(path.is_absolute() and path.resolve(strict=True) == path, "source paths must be canonical and available")
        require(not any(overlap(path, other) for other in roots[:index]) and not overlap(path, args.output),
                "source, backup and project resources must be separate")
    with new_directory(args.output):
        copy_tree(registry, args.output / "registry")
        (args.output / "projects").mkdir()
        for project, entry in entries.items():
            source = Path(entry["binding"]["state"])
            dest = args.output / "projects" / project
            dest.mkdir()
            summary = project_summary(source, project, entry["identity"])
            copy_tree(source, dest / "state")
            base_pack(entry["binding"]["repository"], entry["identity"]["baseCommits"], dest / "source.pack")
            require(project_summary(dest / "state", project, entry["identity"]) == summary, "copied state changed")
            require(load(registry / (project + ".json")) == entry["binding"] and
                    grant_identity(load(Path(entry["binding"]["config"]))) == entry["identity"],
                    "grant or binding changed during backup")
            entry["summary"] = summary
        require(load(catalog_path) == cat and inventory(registry) == inventory(args.output / "registry"),
                "registry changed during backup")
        manifest = {"format": 1, "registryPath": str(registry), "projects": entries, "inventory": inventory(args.output)}
        dump(args.output / "manifest.json", manifest)
        return {"manifestSHA256": checksum(args.output / "manifest.json"),
                "projects": {k: v["summary"] for k, v in entries.items()}}


def verify(args):
    root = args.backup.resolve(strict=True)
    path = root / "manifest.json"
    require(re.fullmatch("[0-9a-f]{64}", args.sha256) and checksum(path) == args.sha256,
            "backup manifest does not match the independently retained SHA-256")
    manifest = load(path)
    require(manifest.get("format") == 1 and manifest["inventory"] == inventory(root, exclude_manifest=True),
            "backup inventory mismatch")
    for project, entry in manifest["projects"].items():
        identifier(project)
        require(load(root / "registry" / (project + ".json")) == entry["binding"], "wrong registry binding")
        data = root / "projects" / project
        require(project_summary(data / "state", project, entry["identity"]) == entry["summary"], "project evidence mismatch")
        with tempfile.TemporaryDirectory() as temporary:
            restore_repo(data / "source.pack", entry["identity"]["baseCommits"], Path(temporary) / "source.git")
    return manifest


def protected(path, directory=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(info.st_mode) and not info.st_mode & 0o022 and path.resolve(strict=True) == path.absolute(),
            f"current authority requires a protected real {'directory' if directory else 'file'}: {path}")
    return path


def current_authority(directory, projects=None):
    protected(directory, directory=True)
    catalog = load(protected(directory / "catalog.json"))
    specs = catalog_projects(catalog)
    if projects is not None:
        require(set(specs) == set(projects), "current catalog and checkpoint project IDs differ")
    grants_dir = directory / "grants"
    if os.path.lexists(grants_dir):
        protected(grants_dir, directory=True)
    else:
        require("catalog" not in specs, "supply grants/<id>.json for a project named catalog")
        grants_dir = directory
    grants = {project: load(protected(grants_dir / (project + ".json"))) for project in specs}
    return catalog, grants


def restore(args):
    manifest = verify(args)
    root = args.backup.resolve(strict=True)
    authority = args.authority.absolute()
    dest = args.dest
    require(not overlap(root, dest) and not overlap(authority, dest) and not overlap(root, authority),
            "use separate backup, current authority and new destination")
    cat, grants = current_authority(authority, manifest["projects"])
    specs = catalog_projects(cat)
    require(set(specs) == set(manifest["projects"]) and cat["directory"] == manifest["registryPath"],
            "current catalog and checkpoint registrations differ")
    for project, spec in specs.items():
        entry = manifest["projects"][project]
        grant = grants[project]
        require(original_binding(project, spec, grant) == entry["binding"], "current grant belongs to a different registration")
        require(grant_identity(grant) == entry["identity"], "current execution plan or verifier pin differs from the checkpoint")
        for name in ("state", "config", "repository"):
            require(not overlap(dest, entry["binding"][name]), "destination overlaps a checkpoint source")
    require(not overlap(dest, manifest["registryPath"]), "destination overlaps the source registry")
    require(dest.is_absolute() and dest == dest.resolve(), "destination must be an absolute, canonical path")
    with new_directory(dest):
        registry = dest / "registry"
        registry.mkdir()
        for child in ("repositories", "grants", "state"):
            (dest / child).mkdir()
        new_specs = []
        for project, spec in specs.items():
            entry = manifest["projects"][project]
            source = root / "projects" / project
            state = dest / "state" / project
            repo = dest / "repositories" / project
            config = dest / "grants" / (project + ".json")
            restore_repo(source / "source.pack", entry["identity"]["baseCommits"], repo)
            copy_tree(source / "state", state)
            require(project_summary(state, project, entry["identity"]) == entry["summary"], "restored observations differ")
            grant = {**grants[project], "repository": str(repo), "directory": str(state)}
            dump(config, grant)
            spec = {**spec, "config": str(config)}
            new_specs.append(spec)
            dump(registry / (project + ".json"), original_binding(project, spec, grant))
        # The server entry point appears only after both projects have been checked.
        require(current_authority(authority) == (cat, grants),
                "current authority changed during restore")
        dump(dest / "catalog.json", {**cat, "directory": str(registry), "projects": new_specs})
    return {"catalog": str(dest / "catalog.json"), "manifestSHA256": args.sha256,
            "projects": {k: v["summary"] for k, v in manifest["projects"].items()}}


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    save = commands.add_parser("backup")
    save.add_argument("--catalog", type=Path, required=True)
    save.add_argument("--output", type=Path, required=True)
    for name in ("verify", "restore"):
        action = commands.add_parser(name)
        action.add_argument("--backup", type=Path, required=True)
        action.add_argument("--sha256", required=True, help="trusted checkpoint digest from outside the backup")
        if name == "restore":
            action.add_argument("--authority", type=Path, required=True, help="protected current catalog.json and grants/<id>.json copies")
            action.add_argument("--dest", type=Path, required=True, help="new absolute destination; must not exist")
    args = parser.parse_args()
    try:
        if args.command == "verify":
            result = verify(args)
            report = {"manifestSHA256": args.sha256, "projects": {k: v["summary"] for k, v in result["projects"].items()}}
        else:
            report = backup(args) if args.command == "backup" else restore(args)
        print(json.dumps(report, ensure_ascii=False, indent=2))
    except (ValueError, KeyError, TypeError, OSError, subprocess.SubprocessError) as error:
        print("Recovery refused: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
