"""Deliver completed synthetic jobs to the controller, including delayed results."""
import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

root, control = map(Path, sys.argv[1:])
mode = (control / "mode").read_text().strip()
job = json.load(sys.stdin)
original = job["Request"]["commit"]
wire = lambda v: json.dumps(v, separators=(",", ":")).encode() + b"\n"

def another_commit():
    # This independent fixture job has the same files and a distinct root commit.
    with tempfile.TemporaryDirectory() as tmp:
        def git(*args, data=None):
            return subprocess.run(["git", "-C", tmp, *args], input=data, stdout=subprocess.PIPE, check=True).stdout
        git("init", "--bare", "-q")
        git("index-pack", "--stdin", data=base64.b64decode(job["Pack"]))
        tree = git("rev-parse", original + "^{tree}").decode().strip()
        new = git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                  "commit-tree", tree, "-m", "separate synthetic candidate").decode().strip()
        names = git("rev-list", "--objects", "--no-object-names", tree)
        job["Pack"] = base64.b64encode(git("pack-objects", "--stdout", data=(new+"\n").encode()+names)).decode()
        job["Request"]["commit"] = new

if mode == "candidate":
    another_commit()
elif mode == "contract":
    job["Contract"]["version"] += "-other"
elif mode not in ("valid", "replay", "repeat", "failure"):
    sys.exit("unknown delivery mode")

if mode == "replay":
    response = (control / "valid-receipt.json").read_bytes()
else:
    proc = subprocess.run([sys.executable, str(root / "lab.py"), "work"], input=wire(job),
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if proc.returncode:
        (control / "transport-error.txt").write_bytes(proc.stderr[-1500:])
        sys.exit(proc.returncode)
    response = proc.stdout
    with tempfile.NamedTemporaryFile(dir=control, delete=False) as temp:
        temp.write(response)
    os.replace(temp.name, control / (mode + "-receipt.json"))

payload = json.loads(base64.b64decode(json.loads(response)["Payload"]))
with (control / "deliveries.jsonl").open("ab") as out:
    out.write(wire({"mode":mode, "requested":original, "reported":payload["Result"]["manifest"]["commit"],
                    "jobID":payload["JobID"], "manifest":payload["Result"]["manifest_sha256"],
                    "response":hashlib.sha256(response).hexdigest()}))
sys.stdout.buffer.write(response)
