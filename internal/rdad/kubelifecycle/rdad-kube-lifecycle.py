#!/usr/bin/python3
# Copyright 2026 ARUN Authors
# SPDX-License-Identifier: Apache-2.0
"""Observe or cancel a registered Linux worker using the operator's Kubernetes context."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile


# Opening a pidfd before checking /proc prevents a recycled PID from receiving
# the signal. A Pod name alone is insufficient: check the downward API UID too.
PROCESS = """
import hashlib, json, os, signal, sys
from pathlib import Path
uid, pid, ticks, digest, operation = sys.argv[1:]
if os.environ.get("POD_UID") != uid:
    sys.exit(1)
pid = int(pid)
proc = Path("/proc") / str(pid)
try:
    fd = os.pidfd_open(pid)
    fields = (proc / "stat").read_text().rsplit(") ", 1)[1].split()
    if fields[19] != ticks or fields[0] in ("Z", "X"):
        status = "terminated"
    else:
        with open(proc / "exe", "rb") as f:
            h = hashlib.sha256()
            for block in iter(lambda: f.read(1024 * 1024), b""):
                h.update(block)
        if h.hexdigest() != digest:
            sys.exit(1)
        if operation == "cancel":
            signal.pidfd_send_signal(fd, signal.SIGTERM)
        status = "live"
except (FileNotFoundError, ProcessLookupError):
    status = "terminated"
print(json.dumps({"state": status, "operation": operation}))
"""

IDENTITY = ('engine', 'worker', 'wp', 'executionID', 'generation', 'jobSHA256')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def protected(path, directory=False):
    s = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(kind(s.st_mode) and s.st_uid in (0, os.geteuid()) and not s.st_mode & 0o022,
            'operator-owned registry or file required')
    return path


def read(path):
    return json.loads(protected(path).read_bytes())


def archive(folder, observation):
    data = json.dumps(observation, sort_keys=True, separators=(',', ':')).encode()
    digest = hashlib.sha256(data).hexdigest()
    dest = folder / (digest + '.json')
    if dest.exists():
        require(protected(dest).read_bytes() == data, 'conflicting observation')
        return digest
    with tempfile.NamedTemporaryFile(dir=folder, delete=False) as tmp:
        tmp.write(data)
        tmp.flush()
        os.fsync(tmp.fileno())
    try:
        try:
            os.link(tmp.name, dest)
        except FileExistsError:
            require(protected(dest).read_bytes() == data, 'conflicting observation')
    finally:
        os.unlink(tmp.name)
    return digest


def observe(args, req):
    operation = req['operation']
    execution = req['executionID']
    require(operation in ('observe', 'cancel') and re.fullmatch(r'exec-[a-f0-9]{32}', execution),
            'invalid lifecycle request')
    registry = protected(args.registry, directory=True)
    folder = protected(registry / execution, directory=True)
    assignment = read(folder / 'assignment.json')
    require(all(req[k] == assignment[k] for k in IDENTITY), 'dispatch identity changed')
    binding = assignment['binding']
    prior = req.get('binding')
    require(not prior or prior == binding, 'process binding differs')
    require(type(binding['pid']) is int and binding['pid'] > 0 and binding['podUID'] and
            re.fullmatch(r'[0-9]+', binding['startTicks']) and
            re.fullmatch(r'[0-9a-f]{64}', binding['executableSHA256']), 'invalid registered process')
    name, container = assignment['pod'], assignment['container']
    require(all(re.fullmatch(r'[a-z0-9][-.a-z0-9]*', x) for x in (name, container)), 'invalid Pod or container')
    kubectl = [str(args.kubectl), '--kubeconfig', str(args.kubeconfig), '--context', args.context,
               '--namespace', args.namespace, '--request-timeout=5s']

    def kube(*argv):
        return subprocess.check_output(kubectl + list(argv), timeout=8, stderr=subprocess.DEVNULL)

    raw = kube('get', 'pod', name, '--ignore-not-found', '-o', 'json')
    pod = json.loads(raw) if raw.strip() else {}
    uid = pod.get('metadata', {}).get('uid')
    original_container = assignment['containerID']
    require(isinstance(original_container, str) and bool(original_container), 'running container ID required')
    status = next((c for c in pod.get('status', {}).get('containerStatuses', [])
                   if c['name'] == container), {})
    current_container = status.get('containerID')
    facts = {'pod': name, 'namespace': args.namespace, 'container': container, 'observedPodUID': uid,
             'registeredContainerID': original_container, 'observedContainerID': current_container}
    if uid != binding['podUID'] or (current_container and current_container != original_container):
        state = 'lost'
    elif current_container != original_container:
        return {'state': 'unknown'}
    elif 'terminated' in status.get('state', {}):
        state = 'terminated'
        facts['containerTermination'] = status['state']['terminated']
    else:
        require(pod['spec']['serviceAccountName'] == assignment['worker'], 'worker identity differs')
        spec = next(c for c in pod['spec']['containers'] if c['name'] == container)
        require(any(e.get('name') == 'POD_UID' and
                    e.get('valueFrom', {}).get('fieldRef', {}).get('fieldPath') == 'metadata.uid'
                    for e in spec.get('env', [])), 'downward API Pod UID required')
        # A cancellation can arrive before the first observation. Bind it live
        # first and require the controller to echo that binding before signalling.
        action = operation if prior else 'observe'
        reply = json.loads(kube('exec', name, '-c', container, '--', '/usr/bin/python3', '-I', '-B', '-c',
                                PROCESS, uid, str(binding['pid']), binding['startTicks'],
                                binding['executableSHA256'], action))
        state = reply['state']
        require(state in ('live', 'terminated'), 'invalid process observation')
        facts['process'] = reply
    if state != 'live' and not prior:
        return {'state': 'unknown'}
    at = datetime.now(timezone.utc).isoformat()
    result = {k: req[k] for k in ('worker', 'executionID', 'generation', 'jobSHA256')}
    result.update(state=state, binding=binding)
    if state in ('terminated', 'lost') and (folder / 'usage.json').exists():
        usage = read(folder / 'usage.json')
        require(all(usage[k] == assignment[k] for k in IDENTITY) and usage['binding'] == binding and
                type(usage['units']) is int and usage['units'] >= 0, 'usage belongs to another attempt')
        meter = protected(folder / 'usage-evidence.json').read_bytes()
        require(hashlib.sha256(meter).hexdigest() == usage['evidenceSHA256'], 'meter evidence differs')
        result['units'] = usage['units']
        facts['usageEvidenceSHA256'] = usage['evidenceSHA256']
    # Identical live polls use the same evidence object. The
    # controller stores the timestamps of the observations used for transitions.
    result['evidenceSHA256'] = archive(folder, dict(request=req, result=dict(result), facts=facts))
    result['observedAt'] = at
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--registry', type=Path, required=True)
    parser.add_argument('--kubectl', type=Path, required=True)
    parser.add_argument('--kubeconfig', type=Path, required=True)
    parser.add_argument('--context', required=True)
    parser.add_argument('--namespace', required=True)
    args = parser.parse_args()
    os.umask(0o077)
    try:
        require(all(p.is_absolute() for p in (args.registry, args.kubectl, args.kubeconfig)), 'absolute paths required')
        raw = sys.stdin.buffer.read(65537)
        require(len(raw) <= 65536, 'oversize lifecycle request')
        request = json.loads(raw)
        result = observe(args, request)
    except (KeyError, ValueError, OSError, StopIteration, subprocess.SubprocessError) as err:
        # API unavailability and missing assignments do not prove process loss.
        print(type(err).__name__, file=sys.stderr)
        result = {'state': 'unknown'}
    print(json.dumps(result))


if __name__ == '__main__':
    main()
