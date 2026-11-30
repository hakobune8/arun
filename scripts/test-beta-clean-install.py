#!/usr/bin/env python3
"""WP-03 Linux package acceptance. Run on a fresh unprivileged Linux test host.

Install git, bwrap, Python 3, Node and Playwright/Chromium first. Run with
--archive X.tar.gz --checksum X.tar.gz.sha256 --report DIR/report.json.
The adjacent browser driver uses the repository's web/node_modules/playwright
or PLAYWRIGHT_MODULE. For the optional pre-change control, in a separate fresh
host use --baseline-executable /path/to/old/arun --report DIR/control.json.
"""
import argparse
import contextlib
import hashlib
import http.server
import json
import os
from pathlib import Path
import platform
import re
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
from urllib.error import URLError
from urllib.parse import parse_qs, urlencode, urlsplit
from urllib.request import urlopen


SCHEDULE = 'schedule-0102030405060708'
RUN = 'run-0102030405060708'
PRUNE = 'run-a1a2a3a4a5a6a7a8'
OLD = '2000-01-01T00:00:00Z'
BROWSER = Path(__file__).with_name('test-beta-clean-install.mjs')


def require(ok, message):
    if not ok:
        raise AssertionError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def put(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True, indent=2) + '\n')


def snapshot(root):
    return {str(p.relative_to(root)): digest(p.read_bytes())
            for p in sorted(root.rglob('*')) if p.is_file()}


def seed_legacy(root):
    # Relative paths and serialized field names match the old scheduler, storage
    # policy and orchestration records. The scheduled local repo no longer exists.
    put(root / 'schedules' / (SCHEDULE + '.json'), {
        'id': SCHEDULE, 'actor': 'old-owner', 'name': 'Due local job', 'status': 'active',
        'repo': '/nonexistent-wp03-repository', 'baseBranch': 'main', 'task': 'Read the local fixture',
        'agents': ['analyst'], 'strategy': 'sequential', 'concurrencyPolicy': 'forbid',
        'schedule': {'type': 'interval', 'interval': '24h', 'timezone': 'UTC'},
        'nextRunAt': OLD, 'createdAt': OLD, 'updatedAt': OLD, 'executions': []})
    put(root / 'orchestrates' / (RUN + '.json'), {
        'id': RUN, 'status': 'running', 'task': 'Interrupted local work',
        'createdAt': OLD, 'updatedAt': OLD, 'subtasks': []})
    put(root / 'storage' / 'policy.json', {
        'runArtifactRetention': '24h', 'archiveBeforeDelete': False})
    run = root / 'runs' / PRUNE
    put(run / 'run_state.json', {'task_id': PRUNE, 'status': 'completed',
                                 'started_at': OLD, 'finished_at': OLD})
    os.utime(run, (946684800, 946684800))
    return snapshot(root)


def legacy_status(root):
    schedule = json.loads((root / 'schedules' / (SCHEDULE + '.json')).read_text())
    record = json.loads((root / 'orchestrates' / (RUN + '.json')).read_text())
    return {'scheduleExecutions': len(schedule.get('executions') or []),
            'scheduleLastRunStatus': schedule.get('lastRunStatus'),
            'orchestrationStatus': record['status'],
            'pruneTargetExists': (root / 'runs' / PRUNE / 'run_state.json').is_file(),
            'files': snapshot(root)}


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, data):
        body = json.dumps(data).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        url = urlsplit(self.path)
        if url.path == '/authorize':
            query = parse_qs(url.query)
            require(query['redirect_uri'] == [self.server.callback], 'unexpected redirect URI')
            require(query.get('scope') == ['read:user'], 'unexpected OAuth scope')
            self.send_response(302)
            self.send_header('Location', self.server.callback + '?' + urlencode(
                {'code': 'local-code', 'state': query['state'][0]}))
            self.end_headers()
        elif url.path == '/user' and self.headers.get('Authorization') == 'Bearer local-token':
            self.reply({'id': 1, 'login': 'owner', 'name': 'Fixture owner'})
        else:
            self.send_error(404)

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('Content-Length', 0))))
        if self.path == '/token' and body.get('code') == 'local-code':
            self.reply({'access_token': 'local-token', 'token_type': 'bearer'})
        else:
            self.send_error(400)


def free_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


@contextlib.contextmanager
def serve(binary, port, env, log, check_shutdown=True):
    with log.open('ab') as output:
        p = subprocess.Popen([binary, 'serve', '--port', str(port)], env=env,
                             stdout=output, stderr=output)
        try:
            for _ in range(120):
                require(p.poll() is None, 'server failed: ' + log.read_text()[-2000:])
                try:
                    with urlopen(f'http://127.0.0.1:{port}/api/health', timeout=1) as response:
                        if json.load(response).get('status') == 'ok':
                            break
                except (URLError, TimeoutError):
                    pass
                time.sleep(.1)
            else:
                raise RuntimeError('health check timeout')
            yield
        finally:
            if p.poll() is None:
                p.send_signal(signal.SIGTERM)
                try:
                    p.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    p.kill()
                    p.wait()
            if check_shutdown:
                require(p.returncode == 0, f'server shutdown returned {p.returncode}')


def run(*args, env=None):
    return subprocess.run(args, check=True, env=env, capture_output=True,
                          text=True).stdout.strip()


def control(binary, env, log):
    legacy = Path(env['ARUN_HOME'])
    seed_legacy(legacy)
    before = legacy_status(legacy)
    with serve(binary, free_port(), env, log, check_shutdown=False):
        for _ in range(50):
            after = legacy_status(legacy)
            if (after['scheduleExecutions'] and after['orchestrationStatus'] == 'interrupted'
                    and not after['pruneTargetExists']):
                break
            time.sleep(.1)
    require(after['scheduleExecutions'] and after['orchestrationStatus'] == 'interrupted'
            and not after['pruneTargetExists'], f'control did not exercise the fixture: {after}')
    return {'binarySHA256': digest(binary.read_bytes()), 'before': before, 'after': after}


def clone_fixture(path, env):
    run('git', 'init', '--initial-branch=main', str(path), env=env)
    (path / 'README.md').write_text(path.name + '\n')
    run('git', '-C', str(path), 'add', 'README.md', env=env)
    run('git', '-C', str(path), '-c', 'user.name=WP03', '-c', 'user.email=wp03@example.test',
        'commit', '-m', 'Initial repository', env=env)
    return run('git', '-C', str(path), 'rev-parse', 'HEAD', env=env)


def retire_cli(binary, env):
    outcomes = {}
    for command in ('agent', 'checks', 'ci-fix', 'evals', 'guideline', 'issue',
                    'mcp', 'memory', 'orchestrate', 'pr', 'review', 'run', 'search'):
        p = subprocess.run([binary, command, '--help'], capture_output=True, text=True, env=env)
        require(p.returncode != 0 and 'arun serve' in p.stderr and '1.x' in p.stderr,
                'missing retirement guidance: ' + command)
        outcomes[command] = p.returncode
    return outcomes


def browser(mode, origin, output, env):
    subprocess.run(['node', BROWSER, mode, origin, output], env=env, check=True,
                   timeout=240)
    return json.loads(output.read_text())


def packaged(archive, checksum, root, env, resultdir):
    sha = digest(archive.read_bytes())
    lines = [line.split() for line in checksum.read_text().splitlines() if line.strip()]
    require(any(len(x) == 2 and x[0] == sha and x[1].lstrip('*') == archive.name for x in lines),
            'package checksum/name mismatch')
    require(shutil.which('arun') is None and not (Path(env['HOME']) / '.arun').exists()
            and not Path(env['ARUN_HOME']).exists(), 'test host must have no existing ARUN')
    dest = root / 'install'
    with tarfile.open(archive) as tar:
        top = archive.name.removesuffix('.tar.gz')
        for member in tar:
            p = Path(member.name)
            require(not p.is_absolute() and p.parts[0] == top and '..' not in p.parts
                    and (member.isfile() or member.isdir()), 'unexpected archive member')
        tar.extractall(dest)
    pkg = dest / top
    binary = pkg / 'bin/arun'
    for name in ('docs/arun-2.0-install.md', 'docs/arun-1.x-end-of-support.md'):
        require((pkg / name).stat().st_size > 0, name)
    package = re.fullmatch(r'arun-(2\.\d+\.\d+-beta\.\d+)-linux-(amd64|arm64)', top)
    require(package, 'unexpected Linux Beta archive name: ' + top)
    version = run(binary, 'version', env=env)
    require(version == 'ARUN ' + package.group(1), 'binary version differs from archive: ' + version)
    repos = [root / name for name in ('repo-one', 'repo-two')]
    heads = [clone_fixture(repo, env) for repo in repos]
    config = root / 'operator'
    run(sys.executable, pkg / 'examples/beta/init-projects.py', '--root', config,
        '--owner', 'owner', '--repo', repos[0], '--repo', repos[1], env=env)
    catalog = config / 'catalog.json'
    require(catalog.is_file(), 'missing packaged sample catalog')
    grant = {'ARUN_RDAD_PROJECTS': str(catalog)}
    legacy = Path(env['ARUN_HOME'])
    port = free_port()
    origin = f'http://127.0.0.1:{port}'
    log = resultdir / 'server.log'
    with http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider) as provider:
        provider.callback = origin + '/auth/callback'
        threading.Thread(target=provider.serve_forever, daemon=True).start()
        auth = f'http://127.0.0.1:{provider.server_port}'
        env.update(ARUN_AUTH_REQUIRED='true', GITHUB_OAUTH_CLIENT_ID='local-client',
                   GITHUB_OAUTH_CLIENT_SECRET='local-secret', ARUN_SESSION_SECRET='local-session-secret',
                   GITHUB_OAUTH_CALLBACK_URL=provider.callback, GITHUB_OAUTH_AUTHORIZE_URL=auth+'/authorize',
                   GITHUB_OAUTH_TOKEN_URL=auth+'/token', GITHUB_OAUTH_USER_URL=auth+'/user')
        with serve(binary, port, env | grant, log):
            before = browser('enroll', origin, resultdir/'first-start.json', env)
        require(not legacy.exists(), 'clean install created legacy data')
        with serve(binary, port, env | grant, log):
            after = browser('inspect', origin, resultdir/'after-restart.json', env)
        require(before == after, 'registered projects, requests or evidence changed after restart')
        require(not legacy.exists() and not (Path(env['HOME'])/'.arun').exists(), 'legacy files created')
        seed_legacy(legacy)
        untouched = legacy_status(legacy)
        statuses = {}
        # With and without a catalog, compare every byte through startup and shutdown.
        # Stay through a complete former scheduler tick with the writable store in reach.
        for mode, setting in [('setup', {}), ('catalog', grant), ('catalog-restart', grant)]:
            with serve(binary, port, env | setting, log):
                statuses[mode] = browser('retired-' + mode, origin, resultdir/(mode+'-routes.json'), env)
                if mode == 'catalog-restart':
                    require(browser('inspect', origin, resultdir/'with-old-store.json', env) == before,
                            'catalog restart with old store changed 2.0 state/evidence')
                if mode == 'setup':
                    time.sleep(31)
            require(legacy_status(legacy) == untouched, 'legacy store changed: ' + mode)
        provider.shutdown()
    commands = retire_cli(binary, env)
    require(legacy_status(legacy) == untouched, 'retired CLI changed old store')
    for path, head in zip(repos, heads):
        require(run('git', '-C', path, 'rev-parse', 'HEAD', env=env) == head and
                not run('git', '-C', path, 'status', '--porcelain', env=env), 'source changed')
    return {'archiveSHA256': sha, 'binarySHA256': digest(binary.read_bytes()), 'version': version,
            'cleanStart': before, 'afterRestart': after, 'repoHeads': heads, 'legacyBefore': untouched,
            'legacyAfter': legacy_status(legacy), 'oldStoreObservationSeconds': 31,
            'oldRoutes': statuses, 'oldCLIExitCodes': commands}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    group = p.add_mutually_exclusive_group(required=True)
    group.add_argument('--archive', type=Path)
    group.add_argument('--baseline-executable', type=Path)
    p.add_argument('--checksum', type=Path)
    p.add_argument('--report', type=Path, required=True)
    opts = p.parse_args()
    require(platform.system() == 'Linux' and os.geteuid() != 0, 'Linux, non-root required')
    opts.report.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='wp03-') as tmp:
        root = Path(tmp)
        env = {k: v for k, v in os.environ.items() if not k.startswith(('ARUN_', 'GITHUB_'))}
        env.update(HOME=str(root/'home'), ARUN_HOME=str(root/'old-store'), GIT_CONFIG_NOSYSTEM='1',
                   GIT_TERMINAL_PROMPT='0')
        Path(env['HOME']).mkdir()
        if opts.baseline_executable:
            report = control(opts.baseline_executable, env, opts.report.parent/'baseline.log')
        else:
            require(opts.checksum, '--checksum required')
            report = packaged(opts.archive, opts.checksum, root, env, opts.report.parent)
        report['platform'] = platform.platform()
        put(opts.report, report)
        print('PASS', opts.report)


if __name__ == '__main__':
    main()
