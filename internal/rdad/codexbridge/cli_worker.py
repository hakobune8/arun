#!/usr/bin/env python3
"""Run one approved text-edit job with the pinned Linux CLI and a loopback TLS provider."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile

CLI_SHA256 = "28c24ad7fb3bf29c95cd66a12e72d2219f06170efefae8b02002ceb50e2866b9"
CLI_VERSION = "codex-cli 0.172.0"
MAX_JOB = 16 << 20
MODEL = "gpt-6.2-sol"


def check(condition, message):
    if not condition:
        raise ValueError(message)


def run(raw, binary, ca, port):
    check(0 < port <= 65535 and len(raw) <= MAX_JOB, "invalid provider port or job size")
    check(binary.is_absolute() and binary.is_file() and ca.is_absolute() and ca.is_file(),
          "missing pinned binary or local trust root")
    with binary.open("rb") as f:
        # Python 3.10 is supported by the pinned worker image.
        digest = hashlib.sha256()
        for chunk in iter(lambda: f.read(1 << 20), b""):
            digest.update(chunk)
    check(digest.hexdigest() == CLI_SHA256, "unexpected Codex executable")
    job = json.loads(raw)
    request = job["request"]
    execution = request["execution_id"]
    check(job["protocol"] == 1 and job["engine"] == "codex"
          and re.fullmatch(r"exec-[0-9a-f]{32}", execution), "invalid ARUN job")
    job_sha = hashlib.sha256(raw).hexdigest()
    # Only the approved edits and job identity enter the provider prompt.
    envelope = {"jobSHA256": job_sha, "executionID": execution,
                "nonce": secrets.token_hex(16), "edits": request["edits"]}
    prompt = ("Return only a JSON object with an edits array. Apply the task for each listed "
              "path. Each returned edit has path and content or delete. Use no tools.\nARUN_JOB "
              + json.dumps(envelope, ensure_ascii=False, separators=(",", ":")))
    with tempfile.TemporaryDirectory(prefix="arun-cli-") as work:
        root = Path(work)
        for name in ("home", "codex", "workspace", "tmp"):
            (root / name).mkdir(mode=0o700)
        config = (f'model = "{MODEL}"\nmodel_provider = "loopback"\n'
                  'approval_policy = "never"\nsandbox_mode = "read-only"\nweb_search = "disabled"\n'
                  '[features]\nshell_tool = false\nunified_exec = false\n'
                  '[analytics]\nenabled = false\n[feedback]\nenabled = false\n'
                  '[model_providers.loopback]\nname = "Local worker provider"\nwire_api = "responses"\n'
                  f'base_url = "https://127.0.0.1:{port}/v1"\n'
                  'request_max_retries = 0\nstream_max_retries = 0\nsupports_websockets = false\n')
        (root / "codex/config.toml").write_text(config)
        env = {"HOME": str(root / "home"), "CODEX_HOME": str(root / "codex"),
               "TMPDIR": str(root / "tmp"), "PATH": "/usr/bin:/bin", "LANG": "C.UTF-8",
               "NO_PROXY": "127.0.0.1", "SSL_CERT_FILE": str(ca),
               "CODEX_CA_CERTIFICATE": str(ca)}
        version = subprocess.check_output([binary, "--version"], cwd=root / "workspace",
                                          env=env, stderr=subprocess.DEVNULL, timeout=10)
        check(version.decode().strip() == CLI_VERSION, "unexpected Codex version")
        result = subprocess.run([binary, "exec", "--ephemeral", "--skip-git-repo-check", "--json", "-"],
                                input=prompt.encode(), env=env, cwd=root / "workspace",
                                capture_output=True, timeout=90)
    check(result.returncode == 0, f"Codex exec exited {result.returncode}")
    events = [json.loads(line) for line in result.stdout.splitlines() if line.strip()]
    items = [e["item"] for e in events if e.get("type") in ("item.started", "item.completed")]
    for item in items:
        advisory = (item.get("type") == "error" and item.get("message", "").startswith(
            "Code Mode is unavailable because failed to spawn code-mode host"))
        check(advisory or item.get("type") in ("agent_message", "reasoning"),
              "unexpected tool or CLI item")
    turns = [e["usage"] for e in events if e.get("type") == "turn.completed"]
    messages = [e["item"]["text"] for e in events if e.get("type") == "item.completed"
                and e["item"].get("type") == "agent_message"]
    check(len(turns) == len(messages) == 1, "expected exactly one completed turn and message")
    edits = json.loads(messages[0])["edits"]
    check(isinstance(edits, list) and edits, "missing CLI edits")
    allowed = {e["path"] for e in request["edits"]}
    check(all(e["path"] in allowed for e in edits), "CLI returned a foreign path")
    turn = turns[0]
    return {"jobSHA256": job_sha, "executionID": execution, "edits": edits,
            "usage": {"inputTokens": turn["input_tokens"], "outputTokens": turn["output_tokens"],
                      "cachedInputTokens": turn["cached_input_tokens"]},
            "cliVersion": CLI_VERSION, "cliSHA256": CLI_SHA256,
            "cliOutputSHA256": hashlib.sha256(result.stdout).hexdigest(),
            "finalMessageSHA256": hashlib.sha256(messages[0].encode()).hexdigest(),
            "turnCompleted": turn, "exit": result.returncode}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--ca", required=True, type=Path)
    parser.add_argument("--port", required=True, type=int)
    args = parser.parse_args()
    try:
        answer = run(sys.stdin.buffer.read(MAX_JOB + 1), args.binary, args.ca, args.port)
        print(json.dumps(answer, ensure_ascii=False, separators=(",", ":")))
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError) as error:
        print("Codex worker:", str(error) if type(error) is ValueError else type(error).__name__,
              file=sys.stderr)
        sys.exit(1)
