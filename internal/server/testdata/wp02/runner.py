#!/usr/bin/python3
import hashlib, json, os, subprocess, sys
from pathlib import Path

suite = "TestWP02DecisionEvidence"
tests = {suite + "/" + name for name in ("approve", "return", "reject", "stale-expired-and-foreign")}
src = Path("/candidate")
test = Path("/check/gate_decision_evidence_test.go")
assert os.uname().sysname == "Linux" and os.geteuid() != 0
assert os.statvfs(src).f_flag & os.ST_RDONLY
assert hashlib.sha256(test.read_bytes()).hexdigest() == "0f24f106a2defdd736546bd048ba7fe18bc17fc39fcc9b59e5a13350a74439c5"
overlay = Path("/tmp/overlay.json")
overlay.write_text(json.dumps({"Replace": {str(src/"internal/rdad/wp02_protected_test.go"): str(test)}}))
proc = subprocess.run(["/go-root/bin/go","test","-json","-vet=off","-count=1","-timeout=65s","-overlay",str(overlay),"-run","^"+suite+"$","./internal/rdad"], cwd=src, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=160)
seen = {}
details = []
for line in proc.stdout.decode(errors="replace").splitlines():
    try: event = json.loads(line)
    except ValueError:
        details.append(line); continue
    if event.get("Test") in tests | {suite} and event.get("Action") in ("pass","fail","skip"):
        seen[event["Test"]] = event["Action"]
    if "Output" in event: details.append(event["Output"].strip())
code = proc.returncode if proc.returncode else (0 if all(seen.get(t)=="pass" for t in tests | {suite}) else 2)
print(json.dumps({"exitCode":code, "observed":seen, "diagnostic":"\n".join(details)[-4096:]}))
sys.exit(code)
