// Driven by TestProjectBrowser. Each run owns its real server, Git repos and grants.
import assert from 'node:assert/strict'
import { readFile, rename, writeFile } from 'node:fs/promises'
import { text } from 'node:stream/consumers'
import { chromium } from 'playwright'

const { origin, entries, width, stateA, observe } = JSON.parse(await text(process.stdin))
const projectsURL = origin + '/api/rdad/projects'
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE_PATH })
const viewport = width === 390 ? { width, height: 844 } : { width: 1440, height: 1000 }
const unexpected = []

async function login(invitation, actor = invitation) {
  const context = await browser.newContext({ viewport, locale: 'ja-JP' })
  const page = await context.newPage()
  await page.route(url => !['127.0.0.1', 'localhost'].includes(url.hostname), route => route.abort())
  page.on('pageerror', error => unexpected.push(error.message))
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (/^\/api\/(?:runs|orchestrate|orchestrates|schedules|agents|storage|audit)(?:\/|$)/.test(path)) unexpected.push(path)
  })
  await page.goto(entries[invitation])
  await page.getByTestId('project-list').waitFor()
  // Chromium handles Secure session cookies on loopback. Issue each API
  // request in that signed-in page, including the direct-detail checks.
  async function request(method, url, data) {
    const { status, body } = await page.evaluate(async ({ method, url, data }) => {
      const response = await fetch(url, {
        method,
        headers: data === undefined ? {} : { 'Content-Type': 'application/json' },
        body: data === undefined ? undefined : JSON.stringify(data),
      })
      return { status: response.status, body: await response.text() }
    }, { method, url, data })
    return { status: () => status, text: () => body, json: () => JSON.parse(body) }
  }
  const api = { get: url => request('GET', url), post: (url, { data }) => request('POST', url, data) }
  assert.equal((await json(api, origin + '/api/auth/session')).user.login, actor)
  return { page, api }
}

async function json(api, url) {
  const response = await api.get(url)
  assert.equal(response.status(), 200, await response.text())
  return response.json()
}

const card = (page, id) => page.locator('[data-testid="project-card"][data-project-id="' + id + '"]')

async function listWithStates(api, desired) {
  const deadline = Date.now() + 15_000
  let rows
  do {
    rows = (await json(api, projectsURL)).projects
    if (rows.map(row => row.status).sort().join(',') === [...desired].sort().join(',')) return rows
    await new Promise(resolve => setTimeout(resolve, 100))
  } while (Date.now() < deadline)
  assert.fail('Unexpected project states: ' + JSON.stringify(rows))
}

async function clickAndRead(page, action, url) {
  const [response] = await Promise.all([
    page.waitForResponse(r => r.request().method() === 'POST' && r.url() === url),
    action.click(),
  ])
  assert.equal(response.status(), 200, await response.text())
  return response
}

async function replayOperation(api, url, data) {
  let replay = await api.post(url, { data })
  const deadline = Date.now() + 5_000
  while (replay.status() === 409 && (await replay.json()).error === 'RDAD controller is executing another operation' && Date.now() < deadline) {
    // A worker can briefly own the writer lease. The payload stays identical.
    await new Promise(resolve => setTimeout(resolve, 100))
    replay = await api.post(url, { data })
  }
  assert.equal(replay.status(), 200, await replay.text())
  return replay.json()
}

async function checkLayout(page) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), true, 'horizontal overflow')
}

function artifactURL(project, req, digest) {
  return projectsURL + '/' + project + '/artifact?' + new URLSearchParams({
    request: req.id, manifest: req.target.manifestSHA256, digest,
  })
}

async function readVerifiedArtifact(page, project, req, expectedText) {
  const proof = page.getByTestId('project-detail')
  const artifact = req.target.artifacts.find(item => item.path === 'result.txt')
  assert.ok(artifact)
  assert.equal(await proof.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), req.target.manifestSHA256)
  const preview = proof.getByTestId('rdad-artifact-preview').filter({ hasText: artifact.path })
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url() === artifactURL(project, req, artifact.sha256)),
    preview.click(),
  ])
  assert.equal(response.status(), 200)
  assert.deepEqual(await response.json(), { format: 'text', digest: artifact.sha256, text: expectedText })
  assert.equal(await proof.getByTestId('rdad-artifact-text').textContent(), expectedText)
  return artifact
}

async function registerAndStart({ page, api }) {
  const { candidates, projects } = await json(api, projectsURL)
  assert.deepEqual(projects, [])
  assert.equal(candidates.length, observe ? 3 : 2)
  for (const { id } of candidates) {
    await page.getByTestId('project-choice').selectOption(id)
    const registered = await clickAndRead(page, page.getByTestId('project-register'), projectsURL)
    assert.equal((await registered.json()).id, id)
    await card(page, id).waitFor()
    const replay = await api.post(projectsURL, { data: { id } })
    assert.deepEqual(await replay.json(), await registered.json())
    assert.equal(replay.status(), 200)
    const listed = (await json(api, projectsURL)).projects
    if (listed.length === 2) console.log('Two projects registered and read back at ' + new Date().toISOString())
    const row = listed.find(p => p.id === id)
    assert.equal(row.status, 'not_started')
    assert.deepEqual(row.decisions, [])
    await card(page, id).getByTestId('project-open').click()
    const startURL = projectsURL + '/' + id + '/start'
    const started = await clickAndRead(page, page.getByTestId('project-start'), startURL)
    const snapshot = await replayOperation(api, startURL, started.request().postDataJSON())
    assert.equal(snapshot.phase, id)
    assert.ok(snapshot.work['WP-01'].attempts.length <= 1)
    await page.getByTestId('projects-back').click()
    await page.getByTestId('project-list').waitFor()
  }
}

async function verifyBrowsers({ page, api }) {
  const { page: readerPage, api: reader } = await login('reader')
  assert.equal((await reader.post(projectsURL, { data: { id: 'b' } })).status(), 403)
  const visible = await json(reader, projectsURL)
  assert.deepEqual(visible.projects.map(row => row.id), ['a'])
  assert.deepEqual(visible.candidates, [])
  await card(readerPage, 'a').waitFor()
  assert.equal(await card(readerPage, 'b').count(), 0)
  assert.equal(await readerPage.getByTestId('my-decision-count').innerText(), '0')
  assert.ok([403, 404].includes((await reader.get(projectsURL + '/b/state')).status()))
  await readerPage.goto(origin + '/#projects/b')
  await readerPage.getByRole('alert').waitFor()
  assert.equal(await readerPage.getByTestId('project-detail').count(), 0)
  assert.doesNotMatch(await readerPage.locator('body').innerText(), /Project B/)

  const state = id => json(api, projectsURL + '/' + id + '/state')
  const rows = await listWithStates(api, ['decision_required', 'decision_required'])
  assert.deepEqual(rows.map(row => [row.id, row.completed, row.total, row.decisions.length]), [['a', 0, 1, 0], ['b', 0, 1, 1]])
  await page.reload()
  await card(page, 'b').getByTestId('project-decision').waitFor()
  assert.equal(await card(page, 'a').getByTestId('project-decision').count(), 0)
  assert.equal(await page.getByTestId('my-decision-count').innerText(), '1')
  await checkLayout(page)
  const request = async id => Object.values((await state(id)).requests).find(r => r.state === 'pending')
  const reqA = await request('a')
  const reqB = await request('b')
  assert.equal(reqA.wp, reqB.wp)
  const answer = r => ({ requestId: r.id, target: r.target, action: 'approve', reason: 'scope check' })
  const viewOnly = await api.post(projectsURL + '/a/decide', { data: answer(reqA) })
  assert.equal(viewOnly.status(), 403)
  const wrongProject = await api.post(projectsURL + '/b/decide', { data: answer(reqA) })
  assert.ok([403, 409].includes(wrongProject.status()))
  assert.equal((await request('a')).id, reqA.id)
  assert.equal((await request('b')).id, reqB.id)

  // Fault-inject only this run's synthetic, quiescent phase record. Publish
  // the invalid fixture and its original contents with atomic replacement.
  const original = await readFile(stateA)
  async function replaceState(bytes) {
    const tmp = stateA + '.browser-fixture'
    await writeFile(tmp, bytes, { mode: 0o600, flag: 'wx' })
    await rename(tmp, stateA)
  }
  await replaceState('invalid fixture JSON')
  try {
    await listWithStates(api, ['unavailable', 'decision_required'])
    await page.reload()
    await card(page, 'a').getByText(/Status unavailable|取得失敗/).waitFor()
    await card(page, 'b').getByTestId('project-decision').waitFor()
    assert.equal(await page.getByTestId('my-decision-count').innerText(), '1')
  } finally {
    await replaceState(original)
  }

  await card(page, 'b').getByTestId('project-decision').click()
  const detail = page.getByTestId('project-detail')
  await detail.getByTestId('rdad-request').waitFor()
  assert.equal(await detail.getAttribute('data-project-id'), 'b')
  const artifact = await readVerifiedArtifact(page, 'b', reqB, 'Project B\n')
  for (const url of [artifactURL('a', reqB, artifact.sha256), artifactURL('b', reqB, reqA.target.artifacts[0].sha256)]) {
    const response = await api.get(url)
    assert.ok([400, 403, 404, 409].includes(response.status()), 'unbound artifact returned ' + response.status())
    assert.doesNotMatch(await response.text(), /Project [AB]/)
  }
  await checkLayout(page)
  const field = detail.getByTestId('rdad-reason')
  const approve = detail.getByTestId('rdad-approve')
  assert.equal(await field.inputValue(), '')
  assert.equal(await approve.isEnabled(), true)
  const reason = width === 1440 ? '' : 'Browser decision at width ' + viewport.width
  for (const action of ['return', 'reject']) {
    assert.equal(await detail.getByTestId('rdad-' + action).isDisabled(), true)
  }
  if (reason) {
    await field.fill(reason)
    for (const action of ['return', 'reject']) {
      assert.equal(await detail.getByTestId('rdad-' + action).isEnabled(), true)
    }
  }
  const decisionURL = projectsURL + '/b/decide'
  const submitted = await clickAndRead(page, approve, decisionURL)
  const initial = (await submitted.json()).requests[reqB.id].decision
  await page.reload()
  await page.getByTestId('rdad-request').getByRole('status').filter({ hasText: 'reviewer' }).waitFor()
  if (reason) await page.getByTestId('rdad-request').getByText(reason, { exact: true }).waitFor()
  const replayed = await replayOperation(api, decisionURL, submitted.request().postDataJSON())
  const reloaded = await state('b')
  assert.deepEqual(reloaded.requests[reqB.id].decision, initial)
  assert.deepEqual(replayed.requests[reqB.id].decision, initial)
  assert.equal(initial.actor, 'reviewer')
  assert.equal(initial.action, 'approve')
  assert.equal(initial.reason, reason)
  assert.equal(reloaded.events.filter(e => e.requestId === reqB.id && e.action === 'gate_decided').length, 1)
  await page.getByTestId('projects-back').click()
  await card(page, 'b').waitFor()
  assert.equal(await page.getByTestId('my-decision-count').innerText(), '0')
  assert.equal((await request('a')).id, reqA.id)
  assert.equal((await state('b')).work['WP-01'].attempts.length, 1)
  console.log(JSON.stringify({ viewport, results: 'registration, start replay, scoped reads, partial state, denial, approved and reloaded',
    project: 'b', wp: reqB.wp, candidate: reqB.target.candidateSHA, manifest: reqB.target.manifestSHA256 }))
}

try {
  const owner = await login('owner')
  await registerAndStart(owner)
  const reviewer = observe ? await login('reviewer') : await login('participant', 'reviewer')
  if (observe) {
    const rows = await listWithStates(reviewer.api, ['in_progress', 'decision_required', 'stopped'])
    assert.equal(rows.reduce((n, row) => n + row.decisions.length, 0), 1)
    const pending = rows.find(row => row.decisions.length)
    const stopped = rows.find(row => row.status === 'stopped')
    const state = await json(reviewer.api, projectsURL + '/' + pending.id + '/state')
    await reviewer.page.reload()
    const stoppedCard = card(reviewer.page, stopped.id)
    const language = reviewer.page.getByRole('combobox', { name: /UI language|表示言語/ })
    await language.selectOption('ja')
    await stoppedCard.getByText(/あなた（reviewer）はオーナーの対応を待ってください/).waitFor()
    const recovery = await stoppedCard.innerText()
    assert.match(recovery, /uninstalled/)
    assert.match(recovery, /owner が運用担当者に利用できる実行環境を確認/)
    assert.match(recovery, /計画を用意して、改めて承認を受ける/)
    await card(reviewer.page, pending.id).getByTestId('project-decision').click()
    await readVerifiedArtifact(reviewer.page, pending.id, state.requests[pending.decisions[0].requestId], pending.name + '\n')
  } else {
    await reviewer.page.context().clearCookies()
    await reviewer.page.goto(entries.participant)
    await reviewer.page.getByTestId('project-list').waitFor()
    assert.equal((await json(reviewer.api, origin + '/api/auth/session')).user.login, 'reviewer')
    await verifyBrowsers(reviewer)
  }
  assert.deepEqual(unexpected, [])
} finally {
  await browser.close()
}
