#!/usr/bin/env python3
"""WP-04 Linux fixture. Enroll through the production API and prepare a stopped two-project case.

seed needs the accepted Beta package at /package, two private service queues at /delivery
and an empty Linux /case. Mount this script (and the adjacent WP-03 script) read-only at
/drill, with private reports at /report. Each signer gets only its own queue mounted at
/queue, a private /secrets tmpfs and the product verifier executable at /verifier.
After backup, authority takes the stopped /case read-only and writes current grants
under /authority. No test identities or signer credentials belong in the backup.
"""
import hashlib
import http.cookiejar
import http.server
import importlib.util
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone
from urllib.parse import urlencode, urlsplit
from urllib.request import build_opener, HTTPCookieProcessor, Request
import uuid

CASE = Path('/case')
RUNTIME = CASE / 'runtime'
REPORT = Path('/report')
DELIVERY = Path('/delivery')
PROJECTS = ('project-1', 'project-2')
WP = 'WP-01'
INDEX = '/api/rdad/projects'


def insist(ok, message):
    if not ok:
        raise RuntimeError(message)


def load(path):
    return json.loads(path.read_bytes())


def put(path, data):
    tmp = path.with_suffix('.tmp')
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + '\n')
    tmp.replace(path)


def now():
    return datetime.now(timezone.utc).isoformat()


def signer():
    queue, store = Path('/queue'), Path('/secrets')
    key = store / 'signing'
    public = subprocess.check_output(['/verifier', '-init-key', key])
    tmp = queue / 'public.tmp'
    tmp.write_bytes(public)
    tmp.replace(queue / 'public')
    while True:
        for job in queue.glob('*.job'):
            result = subprocess.run(['/verifier', '-key', key, '-store', store / 'receipts'],
                                    input=job.read_bytes(), capture_output=True, timeout=35)
            temp = job.with_suffix('.sending')
            temp.write_bytes(result.stdout if result.returncode == 0 else result.stderr)
            job.unlink()
            temp.replace(job.with_suffix('.reply' if result.returncode == 0 else '.error'))
        time.sleep(.03)


def transport():
    name = (DELIVERY / 'route').read_text().strip()
    insist(name in ('approved', 'other'), 'unknown verification service')
    ticket = DELIVERY / name / str(uuid.uuid4())
    tmp = ticket.with_suffix('.sending')
    tmp.write_bytes(sys.stdin.buffer.read(32 << 20))
    tmp.replace(ticket.with_suffix('.job'))
    for _ in range(1200):
        for ext, stream in (('.reply', sys.stdout.buffer), ('.error', sys.stderr.buffer)):
            response = ticket.with_suffix(ext)
            if response.is_file():
                data = response.read_bytes()
                if name == 'other' and ext == '.reply':
                    (REPORT / 'alternate-receipt.json').write_bytes(data)
                stream.write(data)
                response.unlink()
                return int(ext == '.error')
        time.sleep(.03)
    raise RuntimeError('local verifier did not answer')


def route(name):
    tmp = DELIVERY / 'route.tmp'
    tmp.write_text(name)
    tmp.replace(DELIVERY / 'route')


def harness():
    path = Path(__file__).with_name('test-beta-clean-install.py')
    spec = importlib.util.spec_from_file_location('beta_clean_install', path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def login(origin, fixture, role):
    fixture.actor = role
    # Chromium treats loopback as a secure context for the production Secure cookie.
    class LoopbackCookies(http.cookiejar.DefaultCookiePolicy):
        def return_ok_secure(self, cookie, request):
            return urlsplit(request.full_url).hostname == '127.0.0.1' or super().return_ok_secure(cookie, request)

    opener = build_opener(HTTPCookieProcessor(http.cookiejar.CookieJar(LoopbackCookies())))
    with opener.open(origin + '/auth/login', timeout=10):
        pass

    def call(path, body=None):
        request = Request(origin + path, headers={'Origin': origin, 'Content-Type': 'application/json'},
                          data=None if body is None else json.dumps(body).encode())
        with opener.open(request, timeout=30) as reply:
            return json.load(reply)

    insist(call('/api/auth/session')['user']['login'] == role, 'incorrect fixture identity')
    return call


def wait_for(read, project, matches):
    state = {}
    for _ in range(240):
        state = read(f'{INDEX}/{project}/state')
        if matches(state, state['work'][WP]):
            return state
        time.sleep(.125)
    raise RuntimeError(f"{project} did not reach expected state: {state.get('work')}")


def verify_artifact(call, project, state):
    w = state['work'][WP]
    attempt, = w['attempts']
    request = state['requests'][w['requestId']]
    target = request['target']
    v = attempt['verification']
    insist(v['status'] == 'Pass' and attempt['candidateSHA'] == target['candidateSHA'] and
           v['manifest_sha256'] == target['manifestSHA256'], 'verification binding changed')
    artifact, = target['artifacts']
    query = urlencode({'request': request['id'], 'digest': artifact['sha256'], 'manifest': target['manifestSHA256']})
    response = call(f'{INDEX}/{project}/artifact?' + query)
    insist(response['format'] == 'text' and response['text'] == f'ARUN 2.0 Beta {project}\n' and
           hashlib.sha256(response['text'].encode()).hexdigest() == artifact['sha256'], 'artifact mismatch')
    return request


def seed():
    h = harness()
    class Provider(h.Provider):
        def do_GET(self):
            if urlsplit(self.path).path == '/user' and self.headers.get('Authorization') == 'Bearer local-token':
                self.reply({'login': self.server.actor, 'name': 'Recovery fixture identity'})
            else:
                super().do_GET()

    repos = CASE / 'repositories'
    repos.mkdir()
    env = os.environ.copy()
    env.update(HOME='/tmp/fixture-home', GIT_CONFIG_NOSYSTEM='1', GIT_TERMINAL_PROMPT='0')
    Path(env['HOME']).mkdir(exist_ok=True)
    src = [repos / name for name in ('alpha', 'beta')]
    for path in src:
        h.clone_fixture(path, env)
    subprocess.run([sys.executable, '/package/examples/beta/init-projects.py', '--root', RUNTIME,
                    '--owner', 'owner', '--repo', src[0], '--repo', src[1]], env=env, check=True)
    approved = (DELIVERY / 'approved/public').read_text().strip()
    other = (DELIVERY / 'other/public').read_text().strip()
    insist(len(bytes.fromhex(approved)) == 32 and len(bytes.fromhex(other)) == 32 and approved != other,
           'two distinct installed Ed25519 verifiers required')
    for i, project in enumerate(PROJECTS):
        path = RUNTIME / (project + '.json')
        grant = load(path)
        grant['independentVerifier'] = {'executable': '/usr/bin/python3',
            'args': ['/drill/test-beta-recovery-fixture.py', 'transport'], 'targetOS': 'linux', 'publicKey': approved}
        p = grant['plan']
        p['packages'][0]['capabilities'] = ['verifier:' + approved]
        p['delegates'] = [{'actor': 'reviewer', 'wp': WP, 'operations': ['view' if i == 0 else 'decide'],
                           'expires': p['expires']}]
        put(path, grant)
    port = h.free_port()
    origin = f'http://127.0.0.1:{port}'
    report = {'startedAt': now(), 'approvedVerifier': approved, 'alternateVerifier': other, 'projects': {}, 'overviews': {}}
    with http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider) as fixture:
        fixture.callback = origin + '/auth/callback'
        threading.Thread(target=fixture.serve_forever, daemon=True).start()
        oauth = f'http://127.0.0.1:{fixture.server_port}'
        env.update(ARUN_AUTH_REQUIRED='true', ARUN_RDAD_PROJECTS=str(RUNTIME / 'catalog.json'),
                   GITHUB_OAUTH_CLIENT_ID='fixture', GITHUB_OAUTH_CLIENT_SECRET=secrets.token_hex(32),
                   ARUN_SESSION_SECRET=secrets.token_hex(32), GITHUB_OAUTH_CALLBACK_URL=fixture.callback,
                   GITHUB_OAUTH_AUTHORIZE_URL=oauth+'/authorize', GITHUB_OAUTH_TOKEN_URL=oauth+'/token',
                   GITHUB_OAUTH_USER_URL=oauth+'/user', GITHUB_OAUTH_SCOPE='read:user')
        with h.serve('/package/bin/arun', port, env, REPORT/'server.log'):
            owner = login(origin, fixture, 'owner')
            reviewer = login(origin, fixture, 'reviewer')
            for project in PROJECTS:
                route('approved' if project == PROJECTS[0] else 'other')
                entry = owner(INDEX, {'id': project})
                insist(entry['id'] == project, 'registration mismatch')
                owner(f'{INDEX}/{project}/start', {'key': 'drill-start-' + project})
                if project == PROJECTS[1]:
                    held = wait_for(owner, project, lambda s,w: w['state']=='verifying' and
                                    'signature' in w.get('reason','') and not s.get('requests'))
                    attempt, = held['work'][WP]['attempts']
                    insist(not attempt.get('verification'), 'untrusted verification was installed')
                    report['signatureHold'] = {'state': 'verifying', 'reason': held['work'][WP]['reason'],
                        'candidate': attempt['candidateSHA'], 'execution': attempt['id'], 'ledger': held['ledger'],
                        'requests': len(held.get('requests') or {}), 'time': now()}
                    route('approved')
                state = wait_for(owner, project, lambda s,w: w['state'] == 'awaiting_acceptance')
                request = verify_artifact(owner, project, state)
                if project == PROJECTS[0]:
                    owner(f'{INDEX}/{project}/decide', {'requestId': request['id'], 'action': 'approve',
                          'target': request['target'], 'reason': 'WP-04 復元試料の合成判断'})
                else:
                    previous = report['signatureHold']
                    a, = state['work'][WP]['attempts']
                    insist((a['id'],a['candidateSHA']) == (previous['execution'],previous['candidate']) and
                           len(state['requests']) == 1, 'trusted retry duplicated or replaced the pending work')
                snapshot = owner(f'{INDEX}/{project}/state')
                overview = owner(f'{INDEX}/{project}/overview')
                insist(overview['owner'] == 'owner' and overview['planVersion'] == snapshot['planVersion'] and
                       all(overview['budget'][key] == snapshot['ledger'][key]
                           for key in ('spent', 'reserved', 'remaining')), 'overview differs from state')
                report['projects'][project] = snapshot
                report['overviews'][project] = overview
                insist(snapshot['ledger']['reserved'] == 0 and snapshot['ledger']['spent'] == 1, 'ledger drift')
            report['ownerList'] = owner(INDEX)
            report['reviewerList'] = reviewer(INDEX)
            rows = {x['id']: x for x in report['reviewerList']['projects']}
            insist(set(rows) == set(PROJECTS) and not rows[PROJECTS[0]].get('decisions') and
                   len(rows[PROJECTS[1]]['decisions']) == 1, 'backup-time reviewer projection changed')
        fixture.shutdown()
    report['stoppedAt'] = now()
    put(REPORT/'seed.json', report)


def authority():
    # Run AFTER checkpoint. Current ACLs come from the operator, outside the backed-up data.
    output = Path('/authority')
    for name in ('catalog.json', 'project-1.json', 'project-2.json'):
        data = load(RUNTIME / name)
        if name == 'project-2.json':
            delegation, = data['plan']['delegates']
            insist(delegation['actor'] == 'reviewer' and delegation['operations'] == ['decide'], 'unexpected rights')
            delegation['revoked'] = True
        put(output / name, data)


if __name__ == '__main__':
    os.umask(0o077)
    sys.exit({'signer': signer, 'transport': transport, 'seed': seed, 'authority': authority}[sys.argv[1]]())
