// Driven by TestProjectBrowser. Each run owns its real server, Git repos and grants.
import assert from 'node:assert/strict'
import { access, readdir, readFile, rename, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { text } from 'node:stream/consumers'
import { chromium } from 'playwright'

const { origin, entries, width, stateA, observe, proposalTrial, executionTrial, control, recoveryTargets } = JSON.parse(await text(process.stdin))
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

async function checkApprovalInViewport(page, approve, entry) {
  // Inspect the first settled layout. Clicking or focusing the button here would scroll it into view.
  await approve.waitFor({ state: 'visible' })
  await page.evaluate(async () => {
    await document.fonts.ready
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))
  })
  const box = await approve.boundingBox()
  assert.ok(box && box.width > 0 && box.height > 0)
  assert.ok(box.x >= 0 && box.y >= 0 && box.x + box.width <= viewport.width && box.y + box.height <= viewport.height,
    'Execution approval must be fully in view on entry: ' + JSON.stringify({ entry, viewport, box }))
  assert.equal(await approve.evaluate(button => {
    const rect = button.getBoundingClientRect()
    return button.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2))
  }), true, 'Execution approval must be reachable without dismissing an overlay')
  console.log(JSON.stringify({ entry, viewport, approvalButtonOnEntry: box }))
}

function artifactURL(project, req, digest) {
  return projectsURL + '/' + project + '/artifact?' + new URLSearchParams({
    request: req.id, manifest: req.target.manifestSHA256, digest,
  })
}

async function readVerifiedArtifact(page, project, req, expectedText) {
  const proof = page.getByTestId('project-detail')
  assert.equal(await proof.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), req.target.manifestSHA256)
  return readArtifactPreview(page, proof, project, req, expectedText)
}

async function readArtifactPreview(page, proof, project, req, expectedText) {
  const artifact = req.target.artifacts.find(item => item.path === 'result.txt')
  assert.ok(artifact)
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

async function readVerifiedImage(page, api, project, req) {
  const proof = page.getByTestId('rdad-request')
  const artifact = req.target.artifacts.find(item => item.path === 'contact-sheet.png')
  assert.ok(artifact)
  const url = artifactURL(project, req, artifact.sha256)
  const original = url + '&view=image'
  assert.deepEqual(await json(api, url), {format:'image', digest:artifact.sha256})
  const [response] = await Promise.all([
    page.waitForResponse(r => r.url() === original),
    proof.getByTestId('rdad-artifact-preview').filter({hasText:artifact.path}).click(),
  ])
  assert.equal(response.status(), 200)
  const headers = response.headers()
  assert.equal(headers['content-type'], 'image/png')
  assert.equal(headers['x-content-type-options'], 'nosniff')
  assert.equal(headers['cache-control'], 'no-store')
  assert.equal(headers['cross-origin-resource-policy'], 'same-origin')
  const image = proof.getByRole('img', {name:artifact.path})
  const rendered = await image.evaluate(async element => {
    await element.decode()
    const bytes = await (await fetch(element.src)).arrayBuffer()
    const hash = await crypto.subtle.digest('SHA-256', bytes)
    return {
      width: element.naturalWidth, height: element.naturalHeight, size: bytes.byteLength,
      digest: Array.from(new Uint8Array(hash), byte => byte.toString(16).padStart(2, '0')).join(''),
    }
  })
  assert.ok(rendered.size > 64 * 1024)
  assert.equal(rendered.digest, artifact.sha256)
  assert.deepEqual([rendered.width, rendered.height], [320, 200])
  const [fullSize] = await Promise.all([
    page.waitForEvent('popup'),
    proof.getByRole('link', {name:'画像を原寸で開く'}).click(),
  ])
  await fullSize.waitForURL(original)
  await fullSize.close()

  const signedVector = req.target.artifacts.find(item => item.path === 'diagram.svg')
  assert.ok(signedVector)
  assert.equal((await api.get(artifactURL(project, req, signedVector.sha256) + '&view=image')).status(), 415)
  const staleURL = new URL(original)
  staleURL.searchParams.set('manifest', '0'.repeat(64))
  assert.equal((await api.get(staleURL.href)).status(), 409)
  const unauthenticated = await browser.newContext()
  try {
    assert.equal((await unauthenticated.request.get(original)).status(), 401)
  } finally {
    await unauthenticated.close()
  }
  return artifact
}

async function registerAndStart({ page, api }, ids) {
  const { candidates } = await json(api, projectsURL)
  assert.deepEqual(candidates.filter(row => ids.includes(row.id)).map(row => row.id).sort(), [...ids].sort())
  for (const id of ids) {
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
    assert.ok((snapshot.work['WP-01'].attempts || []).length <= 1)
    await page.getByTestId('projects-back').click()
    await page.getByTestId('project-list').waitFor()
  }
}

async function replaceFixture(path, bytes) {
  const temp = path + '.browser-fixture'
  await writeFile(temp, bytes, { mode: 0o600, flag: 'wx' })
  await rename(temp, path)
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
  await card(page, 'b').getByRole('link', { name: /^(成果物を確認|Review artifact) [(]/ }).waitFor()
  const mine = /^(あなたの判断待ち|Your decision needed)$/
  await card(page, 'b').getByText(mine).waitFor()
  assert.equal(await card(page, 'a').getByText(mine).count(), 0)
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
  await replaceFixture(stateA, 'invalid fixture JSON')
  try {
    await listWithStates(api, ['unavailable', 'decision_required'])
    await page.reload()
    await card(page, 'a').getByText(/Status unavailable|取得失敗/).waitFor()
    await card(page, 'b').getByTestId('project-decision').waitFor()
    assert.equal(await page.getByTestId('my-decision-count').innerText(), '1')
  } finally {
    await replaceFixture(stateA, original)
  }

  await card(page, 'b').getByTestId('project-decision').click()
  const detail = page.getByTestId('project-detail')
  await detail.getByTestId('rdad-request').waitFor()
  await detail.getByTestId('rdad-request').getByRole('heading', { name: /^(成果物|Artifact)$/ }).waitFor()
  assert.equal(await detail.getByText(mine).filter({ visible: true }).count(), 1)
  assert.equal(await detail.getByText(/^(判断待ち|Awaiting a decision)$/).filter({ visible: true }).count(), 0)
  assert.equal(await detail.getAttribute('data-project-id'), 'b')
  const artifact = await readVerifiedArtifact(page, 'b', reqB, 'Project B\n')
  const imageArtifact = await readVerifiedImage(page, api, 'b', reqB)
  for (const url of [artifactURL('a', reqB, artifact.sha256), artifactURL('b', reqB, reqA.target.artifacts[0].sha256)]) {
    const response = await api.get(url)
    assert.ok([400, 403, 404, 409].includes(response.status()), 'unbound artifact returned ' + response.status())
    assert.doesNotMatch(await response.text(), /Project [AB]/)
  }
  assert.ok([403, 404, 409].includes((await api.get(artifactURL('a', reqB, imageArtifact.sha256) + '&view=image')).status()))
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

const wp = 'WP-01'
const projectURL = (id, operation) => projectsURL + '/' + id + '/' + operation

async function waitForWork(api, id, description, predicate) {
  const deadline = Date.now() + 30_000
  let state
  do {
    state = await json(api, projectURL(id, 'state'))
    if (predicate(state.work[wp])) return state
    await delay(100)
  } while (Date.now() < deadline)
  assert.fail(id + ' did not reach ' + description + ': ' + JSON.stringify(state.work[wp]))
}

async function restartServer(api, number) {
  const marker = join(control, 'restart-' + number)
  await writeFile(marker, '', { flag: 'wx', mode: 0o600 })
  const deadline = Date.now() + 10_000
  do {
    try {
      await access(marker + '.done')
      if ((await api.get(origin + '/api/health')).status() === 200) return
    } catch {
      // The same listener is closed, then reopened over the persisted fixture.
    }
    await delay(50)
  } while (Date.now() < deadline)
  assert.fail('Real server did not restart')
}

async function requestFromCard(owner, id, status) {
  const state = await waitForWork(owner.api, id, 'an actionable stop', work => work.canRequestRecovery && !!work.stopId)
  const { stopId, reason } = state.work[wp]
  const url = projectURL(id, 'recovery')
  const row = card(owner.page, id)
  await owner.page.reload()
  if (reason === 'registered worker registration unavailable') {
    await row.getByText(/^(実行環境の登録情報を読み取れません。|The execution environment registration could not be read\.)$/).waitFor()
  }
  const response = await clickAndRead(owner.page, row.getByTestId('recovery-request'), url)
  assert.deepEqual(response.request().postDataJSON(), { wp, stopId })
  const request = await response.json()
  assert.equal(request.projectId, id)
  assert.equal(request.phase, id)
  assert.equal(request.planSHA256, state.planSHA256)
  assert.equal(request.wp, wp)
  assert.equal(request.stopId, stopId)
  assert.equal(request.reason, reason)
  assert.equal(request.actor, 'owner')
  assert.ok(Date.parse(request.requestedAt))
  assert.equal(request.status, status)
  assert.equal(request.receivedAt, undefined)
  const replay = await replayOperation(owner.api, url, { wp, stopId })
  assert.equal(replay.id, request.id)
  assert.equal(replay.requestedAt, request.requestedAt)
  return request
}

async function recoveryStatus(owner, id, status) {
  const state = await waitForWork(owner.api, id, status, w => w.recoveryRequest?.status === status)
  await owner.page.reload()
  const row = card(owner.page, id)
  if (state.work[wp].stopId === state.work[wp].recoveryRequest.stopId) {
    await row.locator('[data-testid="recovery-status"][data-status="' + status + '"]').waitFor()
  } else {
    await row.getByText('以前の停止への依頼', { exact: true }).click()
    await row.locator('[data-testid="recovery-history-status"][data-status="' + status + '"]').waitFor()
    assert.equal(await row.getByTestId('recovery-status').count(), 0)
  }
  await checkLayout(owner.page)
  return state
}

async function signalAgent(id, stage) {
  await writeFile(join(recoveryTargets[id].control, stage), '', { mode: 0o600, flag: 'wx' })
}

async function checkRecoveryRecords(id, request, state) {
  const agent = recoveryTargets[id]
  for (const directory of ['requests', 'receipts', 'results']) {
    assert.deepEqual((await readdir(join(agent.exchange, directory))).filter(name => name.endsWith('.json')), [request.id + '.json'])
  }
  const record = state.work[wp].recoveryRequest
  const events = state.events.filter(e => e.requestId === request.id)
  for (const [action, actor] of [['requested', 'owner'], ['received', 'recovery-worker'], ['result', 'recovery-worker']]) {
    const matches = events.filter(e => e.action === 'recovery_' + action)
    assert.equal(matches.length, 1)
    assert.equal(matches[0].actor, actor)
    assert.equal(matches[0].targetSHA256, record.result.requestDigest)
  }
  assert.equal(record.receivedAt, record.result.receivedAt)
  assert.equal(record.result.outcome, agent.outcome)
  assert.equal(record.agent, 'recovery-worker')
  assert.ok(Date.parse(record.receivedAt) >= Date.parse(request.requestedAt))
}

async function reviewReturnedProposal(owner, reviewer, proposed) {
  const { page, api } = owner
  const url = projectURL('c', 'recovery/decision')
  const cCard = card(page, 'c')
  const request = proposed.work[wp].recoveryRequest
  const data = { wp, stopId: request.stopId, requestId: request.id, proposalDigest: request.proposalDigest, action: 'approve', reason: '' }
  assert.match(data.proposalDigest, /^[a-f0-9]{64}$/)
  await cCard.getByTestId('recovery-proposal').getByText(/Native/).waitFor()
  assert.equal(await page.getByTestId('my-proposal-count').textContent(), '1')
  await cCard.getByTestId('project-proposal-review').click()
  const detail = page.getByTestId('project-detail')
  const form = detail.getByTestId('proposal-decision')
  await form.getByTestId('recovery-proposal').waitFor()
  assert.equal(await form.getByTestId('recovery-proposal').innerText(), request.result.detail)
  assert.match(await form.innerText(), /uninstalled/)
  assert.match(await form.innerText(), /recovery-worker/)
  await form.locator('summary').click()
  await form.getByText(request.id, { exact: true }).waitFor()
  assert.ok(!(await form.innerText()).includes(data.proposalDigest))
  assert.equal(await detail.getAttribute('data-project-id'), 'c')
  assert.equal(await detail.getByTestId('rdad-approve').count(), 0)
  await checkLayout(page)

  await reviewer.page.reload()
  await card(reviewer.page, 'c').getByTestId('recovery-status').waitFor()
  assert.equal(await reviewer.page.getByTestId('my-proposal-count').count(), 0)
  assert.equal(await card(reviewer.page, 'c').getByTestId('project-proposal-review').count(), 0)
  await reviewer.page.goto(page.url())
  const readOnly = reviewer.page.getByTestId('project-detail')
  await readOnly.getByTestId('recovery-proposal').getByText(/Native/).waitFor()
  assert.equal(await readOnly.getByTestId('proposal-approve').count(), 0)
  assert.equal((await reviewer.api.post(url, { data })).status(), 403)
  assert.equal((await api.post(projectURL('d', 'recovery/decision'), { data })).status(), 409)
  assert.equal((await api.post(url, { data: { ...data, proposalDigest: '0'.repeat(64) } })).status(), 409)
  assert.equal((await json(api, projectURL('c', 'state'))).work[wp].recoveryRequest.review, undefined)

  assert.equal(await form.getByTestId('proposal-decline').isDisabled(), true)
  const reason = width === 1440 ? '' : '提示された実行環境への変更を確認'
  if (reason) await form.getByTestId('proposal-decision-reason').fill(reason)
  const posted = await clickAndRead(page, form.getByTestId('proposal-approve'), url)
  const payload = posted.request().postDataJSON()
  assert.deepEqual({ ...payload, reason: payload.reason ?? '' }, { ...data, reason })
  const record = (await posted.json()).review
  assert.equal(record.action, 'approve')
  assert.equal(record.actor, 'owner')
  assert.equal(record.reason ?? '', reason)
  assert.equal(record.proposalDigest, data.proposalDigest)
  assert.ok(Date.parse(record.at))
  await page.reload()
  const receipt = detail.getByTestId('proposal-review-record')
  await receipt.waitFor()
  assert.equal(await receipt.getAttribute('data-action'), 'approve')
  assert.equal(await receipt.locator('time').getAttribute('datetime'), record.at)
  assert.match(await receipt.innerText(), /owner/)
  if (reason) assert.ok((await receipt.innerText()).includes(reason))
  assert.equal(await detail.getByTestId('proposal-approve').count(), 0)
  await page.getByTestId('projects-back').click()
  await cCard.getByTestId('recovery-status').waitFor()
  assert.equal(await page.getByTestId('my-proposal-count').count(), 0)
  assert.equal(await cCard.getByTestId('project-proposal-review').count(), 0)
  const saved = await json(api, projectURL('c', 'state'))
  const row = (await json(api, projectsURL)).projects.find(p => p.id === 'c')
  assert.deepEqual(row.proposalReviews ?? [], [])
  assert.deepEqual(saved.work[wp].recoveryRequest.review, record)
  assert.equal(saved.work[wp].recoveryRequest.status, 'proposal')
  assert.equal(saved.work[wp].state, 'blocked')
  assert.deepEqual(saved.work[wp].attempts, proposed.work[wp].attempts)
  assert.deepEqual(saved.ledger, proposed.ledger)
  const events = saved.events.filter(e => e.requestId === request.id)
  const reviewEvents = events.filter(e => e.action === 'recovery_proposal_reviewed')
  assert.equal(reviewEvents.length, 1)
  assert.equal(reviewEvents[0].targetSHA256, data.proposalDigest)
  assert.equal(reviewEvents[0].actor, record.actor)
  assert.equal(reviewEvents[0].decision, record.action)
  return { payload, record }
}

async function verifyDraftPreparation(owner, proposed, reviewed) {
  const { page, api } = owner
  const request = proposed.work[wp].recoveryRequest
  const listRow = card(page, 'c')
  const status = (scope, value) => scope.locator('[data-testid="plan-draft-status"][data-status="' + value + '"]')
  await status(listRow, 'accepted').waitFor()
  let state = await waitForWork(api, 'c', 'a queued draft-only job', w => w.recoveryRequest.preparation?.status === 'accepted')
  const queued = state.work[wp].recoveryRequest.preparation
  assert.match(queued.id, /^prepare-[a-f0-9]{64}$/)
  assert.notEqual(queued.id, request.id)
  await signalAgent('c', 'draft-received')
  await status(listRow, 'received').waitFor()
  const received = (await json(api, projectURL('c','state'))).work[wp].recoveryRequest.preparation
  assert.equal(received.status, 'received')
  assert.equal(received.id, queued.id)
  assert.ok(Date.parse(received.receivedAt))
  await restartServer(api, 2)
  const restored = (await json(api, projectURL('c', 'state'))).work[wp].recoveryRequest.preparation
  assert.deepEqual(restored, received)
  await page.reload()
  await status(listRow, 'received').waitFor()
  await signalAgent('c', 'draft-result')
  state = await waitForWork(api, 'c', 'the signed draft', w => w.recoveryRequest.preparation?.status === 'draft')
  const work = state.work[wp]
  const preparation = work.recoveryRequest.preparation
  const draft = preparation.result.draft
  let details = page.getByTestId('project-detail')
  const draftLink = work.planRevision?.canApprove ? 'project-plan-approval' : 'project-plan-draft'
  await listRow.getByTestId(draftLink).click()
  if (work.planRevision) {
    details = details.getByTestId('execution-plan')
    const history = details.locator('details').filter({ has: page.getByTestId('execution-plan-history') })
    await history.getByTestId('execution-plan-history').click()
    await history.getByText(draft.after, { exact: true }).waitFor()
    await history.getByText(draft.rationale, { exact: true }).waitFor()
  }
  for (const [testId, field] of [['before', 'before'], ['after', 'after'], ['rationale','rationale'], ['next-action', 'nextAction']]) {
    await details.getByTestId('plan-draft-' + testId).waitFor()
    assert.equal(await details.getByTestId('plan-draft-' + testId).innerText(), draft[field])
  }
  assert.match(draft.before, /uninstalled/)
  assert.match(draft.after, /Native/)
  assert.match(draft.after, /result\.txt/)
  assert.match(draft.nextAction, /オーナー/)
  assert.equal(state.work[wp].state, 'blocked')
  assert.deepEqual(state.work[wp].attempts, proposed.work[wp].attempts)
  assert.deepEqual(state.ledger, proposed.ledger)
  assert.equal(state.planSHA256, proposed.planSHA256)
  assert.equal(preparation.result.outcome, 'draft')
  assert.equal(preparation.id, queued.id)
  const exchange = recoveryTargets.c.exchange
  const records = [request.id + '.json', preparation.id + '.json'].sort()
  for (const directory of ['requests', 'receipts', 'results']) {
    const files = (await readdir(join(exchange, directory))).filter(n => n.endsWith('.json')).sort()
    assert.deepEqual(files, records)
  }
  const job = JSON.parse(await readFile(join(exchange, 'requests', preparation.id + '.json'), 'utf8'))
  assert.equal(job.purpose, 'prepare_plan')
  assert.equal(job.projectId, request.projectId)
  assert.equal(job.stopId, request.stopId)
  assert.equal(job.parentRequestId, request.id)
  assert.equal(job.proposalDigest, reviewed.payload.proposalDigest)
  assert.equal(job.proposalDetail, request.result.detail)
  assert.equal(job.agentKey, request.agentKey)
  assert.deepEqual(job.review, reviewed.record)
  for (const directory of ['receipts', 'results']) {
    const envelope = JSON.parse(await readFile(join(exchange, directory, preparation.id + '.json'), 'utf8'))
    assert.match(envelope.signature, /^[a-f0-9]{128}$/)
    assert.equal(envelope.message.requestDigest, preparation.result.requestDigest)
    assert.equal(envelope.message.agent, request.agent)
    if (directory === 'results') assert.deepEqual(envelope.message.draft, draft)
  }
  await checkLayout(page)
  await page.getByTestId('projects-back').click()
  const events = state.events.filter(e => e.requestId === request.id || e.requestId === preparation.id)
  for (const stage of ['requested', 'received', 'draft']) {
    const matches = events.filter(e => e.requestId === preparation.id && e.action === 'recovery_preparation_' + stage)
    assert.equal(matches.length, 1)
    assert.equal(matches[0].targetSHA256, preparation.result.requestDigest)
  }
  return { preparation, events }
}

async function verifyRevisedExecution(owner, reviewer, otherProject) {
  const { api, page } = owner
  const fixture = recoveryTargets.c
  const url = projectURL('c', 'recovery/plan/approve')
  const readyState = await waitForWork(api, 'c', 'signed draft matched to its preinstalled Native environment', w => w.planRevision?.canApprove === true)
  const plan = readyState.work[wp].planRevision
  const draft = readyState.work[wp].recoveryRequest.preparation.result.draft
  assert.equal(draft.targetEnvironment, plan.environmentId)
  const payload = { wp, stopId: plan.stopId, requestId: plan.requestId, proposalDigest: plan.proposalDigest, revisionDigest: plan.revisionDigest }
  assert.equal(plan.oldPlanSHA256, readyState.planSHA256)
  assert.notEqual(plan.oldPlanSHA256, plan.newPlanSHA256)
  assert.equal(plan.fromEngine, 'uninstalled')
  assert.equal(plan.toEngine, 'native')
  assert.deepEqual(plan.files, ['result.txt'])
  assert.equal(plan.contract.target_os, 'linux')
  assert.equal(plan.reserve, 1)
  assert.ok(plan.remaining >= plan.reserve)
  await page.reload()
  await page.getByTestId('account-menu').click()
  await page.getByRole('combobox', { name: /UI language|表示言語/ }).selectOption('ja')
  const row = card(page, 'c')
  const panel = page.getByTestId('execution-plan')
  const approve = panel.getByTestId('execution-plan-approve')
  await row.getByTestId('project-plan-approval').waitFor()
  assert.equal(await row.getByTestId('project-plan-draft').count(), 0)
  await row.getByTestId('project-open').click()
  await checkApprovalInViewport(page, approve, 'project name')
  await page.getByTestId('projects-back').click()
  await row.getByTestId('project-plan-approval').click()
  await checkApprovalInViewport(page, approve, 'pending approval')
  assert.equal(await page.getByRole('button', { name: /再開.*承認|承認.*再開/ }).count(), 1)
  assert.equal(await page.getByTestId('execution-plan-approve').count(), 1)
  assert.doesNotMatch(await panel.innerText(), /配車/)
  for (const field of ['after', 'rationale']) {
    const source = panel.getByTestId('plan-draft-' + field)
    assert.ok(await source.isVisible(), 'Show the signed ' + field + ' before opening additional records')
    assert.equal(await source.innerText(), draft[field])
    assert.equal(await page.getByText(draft[field], { exact: true }).filter({ visible: true }).count(), 1)
  }
  await panel.getByTestId('execution-plan-details').click()
  const conditions = await panel.innerText()
  for (const [label, amount] of [['必要な予約額', plan.reserve], ['残予算', plan.remaining], ['総予算', plan.budget]]) {
    assert.equal(await panel.getByText(label, { exact: true }).locator('..').locator('dd').innerText(), String(amount))
  }
  for (const value of [plan.environmentId, plan.worker, plan.fromEngine, plan.toEngine, plan.contract.target_os, ...plan.files]) {
    assert.ok(conditions.includes(value), 'Missing execution condition: ' + value)
  }
  for (const condition of plan.contract.conditions) {
    assert.ok(conditions.includes(condition.id) && conditions.includes(condition.path))
    assert.ok(!conditions.includes(condition.sha256))
  }
  for (const digest of [plan.oldPlanSHA256, plan.newPlanSHA256, plan.revisionDigest]) {
    assert.ok(!conditions.includes(digest))
  }
  assert.ok(await panel.locator('time').evaluateAll((times, expires) => times.some(t => t.dateTime === expires), plan.expires))
  await checkLayout(page)
  await reviewer.page.goto(page.url())
  await reviewer.page.getByTestId('execution-plan').waitFor()
  assert.equal(await reviewer.page.getByTestId('execution-plan-approve').count(), 0)
  assert.equal((await reviewer.api.post(url, { data: payload })).status(), 403)
  assert.ok([403, 409].includes((await api.post(projectURL('d','recovery/plan/approve'), { data: payload })).status()))
  assert.equal((await api.post(url, { data: { ...payload, revisionDigest: '0'.repeat(64) } })).status(), 409)

  // Withdraw the exact environment while the owner still has this version open.
  const installed = await readFile(fixture.grant)
  const withdrawn = JSON.parse(installed)
  withdrawn.planRevisionEnvironments = []
  await replaceFixture(fixture.grant, JSON.stringify(withdrawn))
  try {
    assert.ok([403, 409].includes((await api.post(url, { data: payload })).status()))
    const unchanged = await json(api, projectURL('c', 'state'))
    assert.deepEqual(unchanged.ledger, readyState.ledger)
    assert.equal((unchanged.work[wp].attempts ?? []).length, 0)
  } finally {
    await replaceFixture(fixture.grant, installed)
  }
  await page.reload()
  const accepted = await clickAndRead(page, approve, url)
  assert.deepEqual(accepted.request().postDataJSON(), payload)
  const approval = await accepted.json()
  assert.equal(approval.approvedBy, 'owner')
  assert.equal(approval.newPlanSHA256, plan.newPlanSHA256)
  assert.ok(Date.parse(approval.approvedAt))
  await restartServer(api, 4)
  const replay = await replayOperation(api, url, payload)
  assert.equal(replay.approvedAt, approval.approvedAt)
  const dispatched = await waitForWork(api, 'c', 'Native dispatch with the revised plan', w => w.planRevision?.status === 'dispatched')
  const jobID = dispatched.work[wp].planRevision.executionId
  assert.equal(dispatched.ledger.reserved, 1)
  assert.equal(dispatched.ledger.spent, 0)
  const jobFile = join(fixture.revision.exchange, 'jobs', jobID + '.json')
  const job = JSON.parse(await readFile(jobFile, 'utf8'))
  assert.equal(job.planSHA256, plan.newPlanSHA256)
  assert.equal(job.engine, 'native')
  assert.equal(job.request.execution_id, jobID)
  await page.reload()
  const dispatchStatus = panel.locator('[data-status="dispatched"]')
  await dispatchStatus.waitFor()
  assert.match(await dispatchStatus.innerText(), /実行担当に依頼済み/)
  assert.doesNotMatch(await panel.innerText(), /配車/)
  await page.getByTestId('projects-back').click()
  const live = (await json(api, projectsURL)).projects.find(project => project.id === 'c')
  assert.deepEqual(live.revisionLinks, [{ wp, revisionDigest: plan.revisionDigest, status: 'dispatched' }])
  assert.deepEqual(live.revisedPlans, [wp])
  await card(page, 'c').getByTestId('project-plan-wait').click()
  await dispatchStatus.waitFor()
  await restartServer(api, 5)
  await signalAgent('c', 'run-native')
  const final = await waitForWork(api, 'c', 'independently verified result from the revised WP', w => w.state === 'awaiting_acceptance' && w.planRevision?.status === 'resumed')
  const actual = final.work[wp].planRevision
  const gate = final.requests[final.work[wp].requestId]
  assert.equal(actual.executionId, jobID)
  assert.equal(actual.candidateSHA, gate.target.candidateSHA)
  assert.equal(actual.manifestSHA256, gate.target.manifestSHA256)
  assert.equal(final.work[wp].attempts.length, 1)
  assert.equal(final.ledger.reserved, 0)
  assert.equal(final.ledger.spent, 1)
  assert.deepEqual((await readdir(join(fixture.revision.exchange, 'jobs'))).filter(f => f.endsWith('.json')), [jobID + '.json'])
  const resumedStatus = panel.locator('[data-status="resumed"]')
  await resumedStatus.waitFor()
  assert.match(await resumedStatus.innerText(), /成果物の受入判断待ち/)
  await checkLayout(page)
  await verifyResumedDecision(owner, reviewer, actual, gate)
  const other = await json(api, projectURL('d', 'state'))
  assert.deepEqual(other.ledger, otherProject.ledger)
  assert.deepEqual(other.work[wp].attempts, otherProject.work[wp].attempts)
  console.log(JSON.stringify({ viewport, revision: plan.revisionDigest, effectivePlan: actual.newPlanSHA256,
    worker: plan.worker, execution: jobID, candidate: actual.candidateSHA, manifest: actual.manifestSHA256,
    reserve: plan.reserve, spent: final.ledger.spent, remainingReservation: final.ledger.reserved }))
}

async function verifyResumedDecision(owner, reviewer, plan, gate) {
  const resultURL = owner.page.url()
  await owner.page.getByTestId('execution-plan').getByTestId('rdad-approve').waitFor()
  await readVerifiedArtifact(owner.page, 'c', gate, 'Proposal\n')
  await owner.page.getByTestId('projects-back').click()
  const judge = await login('judge')
  await reviewer.page.goto(origin + '/#projects')
  const expected = [{ wp, status: 'result', revisionDigest: plan.revisionDigest, requestId: gate.id }]
  for (const person of [owner, reviewer, judge]) {
    const project = (await json(person.api, projectsURL)).projects.find(row => row.id === 'c')
    assert.deepEqual(project.revisionLinks, expected)
    assert.deepEqual(project.revisedPlans ?? [], [])
    assert.deepEqual(project.decisions.map(d => d.requestId), person === reviewer ? [] : [gate.id])
    const row = card(person.page, 'c')
    await row.getByTestId(person === reviewer ? 'project-plan-result' : 'project-decision').waitFor()
    assert.equal(await row.getByTestId(person === reviewer ? 'project-decision' : 'project-plan-result').count(), 0)
    assert.equal(await row.getByTestId('project-plan-wait').count(), 0)
  }
  await card(reviewer.page, 'c').getByTestId('project-plan-result').click()
  const result = reviewer.page.getByTestId('execution-plan')
  await result.getByTestId('execution-plan-identifiers').click()
  assert.ok(!(await result.innerText()).includes(plan.manifestSHA256))
  await readArtifactPreview(reviewer.page, result, 'c', gate, 'Proposal\n')
  assert.equal(await result.getByTestId('rdad-approve').count(), 0)

  const decider = width === 390 ? judge : owner
  if (decider === owner) {
    await decider.page.goto(resultURL)
  } else {
    await card(decider.page, 'c').getByTestId('project-decision').click()
  }
  await readVerifiedArtifact(decider.page, 'c', gate, 'Proposal\n')
  const response = await clickAndRead(decider.page, decider.page.getByTestId('rdad-approve'), projectURL('c', 'decide'))
  const decided = await response.json()
  assert.equal(decided.requests[gate.id].decision.actor, decider === judge ? 'judge' : 'owner')
  assert.equal(decided.requests[gate.id].decision.action, 'approve')
  assert.equal(decided.work[wp].state, 'accepted')
  assert.equal(decided.ledger.spent, 1)
  assert.equal(decided.ledger.reserved, 0)
  for (const person of [owner, reviewer, judge]) {
    await person.page.goto(origin + '/#projects')
    await person.page.reload()
    const row = card(person.page, 'c')
    await row.waitFor()
    const project = (await json(person.api, projectsURL)).projects.find(p => p.id === 'c')
    assert.equal(project.status, 'complete')
    assert.deepEqual(project.revisionLinks ?? [], [])
    assert.deepEqual(project.decisions, [])
    assert.deepEqual(project.revisedPlans ?? [], [])
    for (const id of ['project-plan-wait', 'project-plan-result', 'project-decision', 'project-plan-approval', 'project-plan-draft', 'project-plan-blocked']) {
      assert.equal(await row.getByTestId(id).count(), 0)
    }
  }
  await card(owner.page, 'c').getByTestId('project-open').click()
  await owner.page.locator('summary').filter({ hasText: 'Phase 履歴' }).click()
  await owner.page.getByTestId('execution-plan-record').click()
  const history = owner.page.getByTestId('execution-plan')
  await history.getByTestId('execution-plan-identifiers').click()
  assert.equal(await history.getByTestId('execution-plan-candidate').innerText(), gate.target.candidateSHA.slice(0, 7))
  assert.ok(!(await history.innerText()).includes(gate.target.manifestSHA256))
  assert.equal(await history.getByTestId('execution-plan-status').innerText(), '成果物は受入済み')
  assert.match(await history.getByTestId('execution-result-decision').innerText(), new RegExp(decided.requests[gate.id].decision.actor))
}

async function declineDraftPreparation(owner) {
  const { page } = owner
  const request = await requestFromCard(owner, 'g', 'accepted')
  await signalAgent('g', 'received')
  await signalAgent('g', 'result')
  const proposed = await recoveryStatus(owner, 'g', 'proposal')
  await card(page, 'g').getByTestId('project-proposal-review').click()
  const form = page.getByTestId('proposal-decision')
  await form.getByTestId('proposal-decision-reason').fill('現在の計画を維持します。')
  const response = await clickAndRead(page, form.getByTestId('proposal-decline'), projectURL('g', 'recovery/decision'))
  const declined = await response.json()
  assert.equal(declined.review.action, 'decline')
  assert.equal(declined.review.actor, 'owner')
  assert.equal(declined.preparation, undefined)
  await page.getByTestId('projects-back').click()
  await checkRecoveryRecords('g', request, proposed)
  return { request, ledger: proposed.ledger }
}

async function verifyOwnerRecovery(owner, reviewer) {
  const { page, api } = owner
  const state = id => json(api, projectURL(id, 'state'))
  await page.reload()
  // One identity registers, inspects the candidate and records a decision.
  const gateState = await waitForWork(api, 'f', 'owner decision', w => w.state === 'awaiting_acceptance')
  const gate = gateState.requests[gateState.work[wp].requestId]
  await card(page, 'f').getByTestId('project-decision').click()
  await readVerifiedArtifact(page, 'f', gate, 'Owner decision\n')
  const decision = await clickAndRead(page, page.getByTestId('rdad-approve'), projectURL('f', 'decide'))
  assert.equal((await decision.json()).requests[gate.id].decision.actor, 'owner')
  await page.getByTestId('projects-back').click()

  const firstStop = (await waitForWork(api, 'c', 'stopped', w => !!w.stopId)).work[wp]
  const data = { wp, stopId: firstStop.stopId }
  await reviewer.page.reload()
  await card(reviewer.page, 'c').waitFor()
  assert.equal(await card(reviewer.page, 'c').getByTestId('recovery-request').count(), 0)
  assert.equal((await reviewer.api.post(projectURL('c', 'recovery'), { data })).status(), 403)
  assert.equal((await api.post(projectURL('d', 'recovery'), { data })).status(), 409)
  assert.equal((await state('d')).work[wp].recoveryRequest, undefined)

  // Revocation keeps the original plan identity while removing the owner's
  // authority. The stale browser payload must not create a request or a job.
  const grantPath = recoveryTargets.c.grant
  const original = await readFile(grantPath)
  const revoked = JSON.parse(original)
  revoked.plan.revoked = true
  await replaceFixture(grantPath, JSON.stringify(revoked))
  try {
    assert.equal((await api.post(projectURL('c', 'recovery'), { data })).status(), 403)
  } finally {
    await replaceFixture(grantPath, original)
  }
  assert.equal((await state('c')).work[wp].recoveryRequest, undefined)

  const proposal = await requestFromCard(owner, 'c', 'accepted')
  await recoveryStatus(owner, 'c', 'accepted')
  await restartServer(api, 1)
  const restarted = (await state('c')).work[wp].recoveryRequest
  assert.equal(restarted.id, proposal.id)
  assert.equal(restarted.status, 'accepted')
  assert.equal(restarted.receivedAt, undefined)
  await signalAgent('c', 'received')
  await recoveryStatus(owner, 'c', 'received')
  await signalAgent('c', 'result')
  const proposed = await recoveryStatus(owner, 'c', 'proposal')
  assert.equal(proposed.work[wp].state, 'blocked')
  assert.equal((proposed.work[wp].attempts || []).length, 0)
  assert.equal(proposed.ledger.reserved, 0)
  await checkRecoveryRecords('c', proposal, proposed)
  const reviewed = await reviewReturnedProposal(owner, reviewer, proposed)
  const prepared = await verifyDraftPreparation(owner, proposed, reviewed)
  assert.deepEqual(await readFile(grantPath), original)
  const declined = await declineDraftPreparation(owner)

  const missing = await state('e')
  assert.equal(missing.work[wp].recoverySetupRequired, true)
  assert.equal(missing.work[wp].recoveryRequest, undefined)
  assert.equal(await card(page, 'e').getByTestId('recovery-request').count(), 0)
  assert.match(await card(page, 'e').getByTestId('work-recovery').innerText(), /登録|registration/i)

  const resumedRequest = await requestFromCard(owner, 'd', 'accepted')
  await signalAgent('d', 'received')
  const received = await recoveryStatus(owner, 'd', 'received')
  const d = recoveryTargets.d
  // The independent operator restores the approved worker registration. The
  // recovery worker only reads its mailbox and signs receipt and recheck.
  await rename(join(dirname(d.grant), 'fixture-worker-to-restore.json'), d.worker)
  assert.equal(received.ledger.reserved, 0)
  await delay(2200)
  const beforeResult = (await state('d')).work[wp]
  assert.equal(beforeResult.recoveryRequest.status, 'received')
  assert.equal((beforeResult.attempts || []).length, 0)
  await signalAgent('d', 'result')
  const recorded = await waitForWork(api, 'd', 'durable recheck result', w => w.recoveryRequest?.status === 'rechecking')
  assert.equal(recorded.work[wp].recoveryRequest.result.outcome, 'recheck')
  await restartServer(api, 3)
  const reviewURL = projectURL('c', 'recovery/decision')
  const replayed = await replayOperation(api, reviewURL, reviewed.payload)
  assert.deepEqual(replayed.review, reviewed.record)
  assert.equal((await api.post(reviewURL, { data: { ...reviewed.payload, action: 'decline', reason: 'different decision' } })).status(), 409)
  const afterRestart = await state('c')
  assert.deepEqual(afterRestart.work[wp].recoveryRequest.review, reviewed.record)
  assert.deepEqual(afterRestart.work[wp].recoveryRequest.preparation, prepared.preparation)
  assert.deepEqual(afterRestart.events.filter(e => [proposal.id, prepared.preparation.id].includes(e.requestId)), prepared.events)
  const afterDecline = await state('g')
  assert.equal(afterDecline.work[wp].recoveryRequest.review.action, 'decline')
  assert.equal(afterDecline.work[wp].recoveryRequest.preparation, undefined)
  assert.deepEqual(afterDecline.ledger, declined.ledger)
  await checkRecoveryRecords('g', declined.request, afterDecline)
  for (const directory of ['requests', 'receipts', 'results']) {
    const names = (await readdir(join(recoveryTargets.c.exchange, directory))).filter(n => n.endsWith('.json')).sort()
    assert.deepEqual(names, [prepared.preparation.id + '.json', proposal.id + '.json'].sort())
  }
  assert.equal(afterRestart.work[wp].state, 'blocked')
  assert.deepEqual(afterRestart.work[wp].attempts, proposed.work[wp].attempts)
  assert.deepEqual(afterRestart.ledger, proposed.ledger)
  const resumed = await recoveryStatus(owner, 'd', 'resumed')
  const verified = await waitForWork(api, 'd', 'verified candidate after restart', w => w.state === 'awaiting_acceptance')
  const attempt = verified.work[wp].attempts[0]
  assert.equal(verified.work[wp].attempts.length, 1)
  assert.equal(attempt.terminated, true)
  assert.match(attempt.candidateSHA, /^[a-f0-9]{40,64}$/)
  assert.notEqual(attempt.candidateSHA, attempt.baseSHA)
  assert.equal(verified.ledger.spent, 1)
  assert.equal(verified.ledger.reserved, 0)
  const resumedGate = verified.requests[verified.work[wp].requestId]
  assert.equal(resumedGate.target.candidateSHA, attempt.candidateSHA)
  await page.reload()
  await card(page, 'd').getByTestId('project-decision').click()
  await readVerifiedArtifact(page, 'd', resumedGate, 'Restorable\n')
  await page.getByTestId('projects-back').click()
  assert.deepEqual((await readdir(join(dirname(d.worker), 'jobs'))).filter(n => n.endsWith('.json')), [attempt.id + '.json'])
  assert.equal((await api.post(projectURL('d', 'recovery'), { data: { wp, stopId: resumedRequest.stopId } })).status(), 409)
  await checkRecoveryRecords('d', resumedRequest, resumed)
  if (recoveryTargets.c.revision) await verifyRevisedExecution(owner, reviewer, verified)
  console.log(JSON.stringify({ viewport, actor: 'owner', proposal: proposal.id, draft: prepared.preparation.id, declined: declined.request.id, missingRegistration: true,
    resumed: resumedRequest.id, execution: attempt.id, candidate: attempt.candidateSHA, manifest: resumedGate.target.manifestSHA256,
    spent: verified.ledger.spent, reserved: verified.ledger.reserved, result: 'signed recovery and plan draft, three real server restarts, one verified execution' }))
}

async function prepareObservation(bootstrap, candidates) {
  const registration = Object.values(recoveryTargets).find(target => target.outcome === 'recheck')
  await registerAndStart(bootstrap, candidates.map(c => c.id).filter(id => id !== registration.project))
  const owner = await login('participant', 'owner')
  const rows = await listWithStates(owner.api, ['in_progress', 'decision_required', 'stopped'])
  assert.deepEqual((await json(owner.api, projectsURL)).candidates.map(c => c.id), [registration.project])
  assert.equal(rows.reduce((n, row) => n + row.decisions.length, 0), 1)
  const stopped = rows.find(row => row.status === 'stopped')
  const pending = rows.find(row => row.decisions.length)
  const state = await json(owner.api, projectURL(pending.id, 'state'))
  await owner.page.reload()
  await owner.page.getByTestId('account-menu').click()
  await owner.page.getByRole('combobox', { name: /UI language|表示言語/ }).selectOption('ja')
  const stoppedCard = card(owner.page, stopped.id)
  await stoppedCard.getByTestId('recovery-request').waitFor()
  await stoppedCard.getByRole('button', { name: '再開を依頼', exact: true }).waitFor()
  await card(owner.page, pending.id).getByTestId('project-decision').click()
  await readVerifiedArtifact(owner.page, pending.id, state.requests[pending.decisions[0].requestId], pending.name + '\n')
}

try {
  const owner = await login('owner')
  const initial = await json(owner.api, projectsURL)
  assert.deepEqual(initial.projects, [])
  if (proposalTrial || executionTrial) {
    assert.equal(initial.candidates.length, 1)
    const id = initial.candidates[0].id
    await registerAndStart(owner, [id])
    await requestFromCard(owner, id, 'accepted')
    await recoveryStatus(owner, id, 'proposal')
    const participant = await login('participant', 'owner')
    await card(participant.page, id).getByTestId('project-proposal-review').waitFor()
    assert.equal(await participant.page.getByTestId('my-proposal-count').textContent(), '1')
    if (executionTrial) {
      assert.ok(recoveryTargets[id].revision, 'the trial needs a registered Linux Native worker and a separate verifier')
      // Synthetic setup stops at the concrete-plan decision reserved for the participant.
      await card(owner.page, id).getByTestId('project-proposal-review').click()
      await clickAndRead(owner.page, owner.page.getByTestId('proposal-approve'), projectURL(id, 'recovery/decision'))
      await waitForWork(owner.api, id, 'execution approval for the participant', w => w.planRevision?.canApprove === true)
      await participant.page.reload()
      await card(participant.page, id).getByTestId('project-plan-approval').waitFor()
      assert.equal(await participant.page.getByTestId('my-plan-approval-count').textContent(), '1')
    }
  } else if (observe) {
    assert.equal(initial.candidates.length, 4)
    await prepareObservation(owner, initial.candidates)
  } else {
    assert.equal(initial.candidates.length, 7)
    await registerAndStart(owner, ['a', 'b'])
    const reviewer = await login('participant', 'reviewer')
    await reviewer.page.context().clearCookies()
    await reviewer.page.goto(entries.participant)
    await reviewer.page.getByTestId('project-list').waitFor()
    assert.equal((await json(reviewer.api, origin + '/api/auth/session')).user.login, 'reviewer')
    await verifyBrowsers(reviewer)
    await registerAndStart(owner, ['c', 'd', 'e', 'f', 'g'])
    await verifyOwnerRecovery(owner, reviewer)
  }
  assert.deepEqual(unexpected, [])
} finally {
  await browser.close()
}
