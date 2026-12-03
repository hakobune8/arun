// Browser scenarios for the Linux package test. No owner acceptance is submitted.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || '../web/node_modules/playwright');
const [mode, origin, output] = process.argv.slice(2);
const browser = await chromium.launch({args: ['--no-sandbox']});
try {
  const page = await browser.newPage({locale: 'en-US'});
  const index = '/api/rdad/projects';
  const ids = ['project-1', 'project-2'];
  async function request(path, method = 'GET') {
    return page.evaluate(async ([path, method]) => {
      const response = await fetch(path, {method, cache: 'no-store',
        ...(method === 'POST' ? {headers: {'Content-Type': 'application/json'}, body: '{}'} : {})});
      return {status: response.status, text: await response.text()};
    }, [path, method]);
  }
  async function read(path) {
    const r = await request(path);
    assert.equal(r.status, 200, path + ': ' + r.text.slice(0, 500));
    return JSON.parse(r.text);
  }
  const login = await page.goto(origin + '/auth/login');
  assert.equal(login.status(), 200, 'OAuth login: ' + (await page.locator('body').innerText()).slice(0, 300));
  const auth = await read('/api/auth/session');
  assert.equal(auth.user?.login, 'owner', 'OAuth session: ' + JSON.stringify(auth));
  await page.goto(origin + '/');
  if (mode.startsWith('retired-')) {
    if (mode === 'retired-setup') {
      await page.getByRole('heading', {name: 'Project setup required'}).waitFor();
    } else {
      await page.locator('[data-project-id="project-1"]').waitFor();
    }
    const statuses = {};
    for (const path of ['/api/runs', '/api/orchestrate', '/api/orchestrates', '/api/schedules',
      '/api/schedules/schedule-0102030405060708/run', '/api/storage/cleanup', '/api/profiles']) {
      statuses[path] = {};
      for (const method of ['GET', 'POST', 'OPTIONS']) {
        const r = await request(path, method);
        statuses[path][method] = r.status;
        assert.equal(r.status, 404, method + ' ' + path);
      }
    }
    writeFileSync(output, JSON.stringify(statuses, null, 2) + '\n');
  } else {
    if (mode === 'enroll') {
      const first = await read(index);
      assert.equal(first.projects.length, 0);
      assert.deepEqual(first.candidates.map(x => x.id).sort(), ids);
      for (const id of ids) {
        await page.getByTestId('project-choice').selectOption(id);
        await page.getByTestId('project-register').click();
        const card = page.locator('[data-project-id="' + id + '"]');
        await card.getByTestId('project-open').click();
        const start = page.waitForResponse(r => r.url() === origin + index + '/' + id + '/start' && r.request().method() === 'POST');
        await page.getByTestId('project-start').click();
        assert.equal((await start).status(), 200);
        await page.getByTestId('projects-back').click();
      }
    } else {
      assert.equal(mode, 'inspect');
    }
    const verified = {};
    for (const id of ids) {
      await page.locator('[data-project-id="' + id + '"]').waitFor();
      const prefix = index + '/' + id;
      let state, work;
      for (let n = 0; n < 90; n++) {
        state = await read(prefix + '/state');
        work = state.work['WP-01'];
        if (work.state === 'awaiting_acceptance') break;
        if (['blocked', 'failed', 'indeterminate', 'awaiting_proposal'].includes(work.state)) break;
        await new Promise(resolve => setTimeout(resolve, 500));
      }
      assert.equal(work.state, 'awaiting_acceptance', id + ': ' + JSON.stringify(work));
      assert.equal(state.projectId, id);
      assert.equal(state.phase, 'first-phase');
      assert.equal(state.goal, id);
      assert.equal(work.attempts.length, 1);
      const attempt = work.attempts[0];
      const request = state.requests[work.requestId];
      assert.equal(request.state, 'pending');
      assert.equal(request.target.candidateSHA, attempt.candidateSHA);
      assert.match(request.target.candidateSHA, /^[0-9a-f]{40}$/);
      assert.equal(attempt.verification.status, 'Pass');
      assert.equal(request.target.manifestSHA256, attempt.verification.manifest_sha256);
      assert.match(request.target.manifestSHA256, /^[0-9a-f]{64}$/);
      const artifact = request.target.artifacts.find(a => a.path === 'arun-beta-welcome.txt');
      assert.ok(artifact);
      const response = await read(prefix + '/artifact?' + new URLSearchParams({
        request: work.requestId, manifest: request.target.manifestSHA256, digest: artifact.sha256}));
      assert.equal(response.format, 'text');
      assert.equal(response.text, 'ARUN 2.0 Beta ' + id + '\n');
      assert.equal(createHash('sha256').update(response.text).digest('hex'), artifact.sha256);
      verified[id] = {goal: state.goal, phase: state.phase, planSHA256: state.planSHA256,
        state: work.state, attempts: work.attempts.length, execution: attempt.id,
        request: work.requestId, candidate: attempt.candidateSHA, manifest: request.target.manifestSHA256,
        artifact: artifact.sha256, text: response.text, ledger: state.ledger,
        events: state.events.map(e => [e.sequence, e.at, e.action, e.actor])};
    }
    const last = await read(index);
    assert.deepEqual(last.projects.map(x => x.id).sort(), ids);
    assert.equal((last.candidates || []).length, 0);
    for (const key of ['planSHA256', 'request', 'candidate', 'manifest', 'artifact']) {
      assert.notEqual(verified[ids[0]][key], verified[ids[1]][key], key);
    }
    await page.screenshot({path: output.replace(/\.json$/, '.png'), fullPage: true});
    writeFileSync(output, JSON.stringify(verified, null, 2) + '\n');
  }
} finally {
  await browser.close();
}
