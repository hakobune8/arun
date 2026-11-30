// Driven by TestProjectBrowser. Each run owns its real server, Git repos and grants.
import assert from 'node:assert/strict'
import { access, readdir, readFile, rename, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { text } from 'node:stream/consumers'
import { chromium } from 'playwright'

const { origin, entries, width, stateA, observe, proposalTrial, control, recoveryTargets } = JSON.parse(await text(process.stdin))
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
  await card(owner.page, id).locator('[data-testid="recovery-status"][data-status="' + status + '"]').waitFor()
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
  await form.getByText(data.proposalDigest, { exact: true }).waitFor()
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
  assert.equal(row.status, 'stopped')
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
  return { payload, record, events }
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
  const reviewed = await reviewReturnedProposal(owner, reviewer, proposed)
  assert.equal(proposed.work[wp].state, 'blocked')
  assert.equal((proposed.work[wp].attempts || []).length, 0)
  assert.equal(proposed.ledger.reserved, 0)
  await checkRecoveryRecords('c', proposal, proposed)

  const undelivered = await requestFromCard(owner, 'e', 'undelivered')
  const missing = await recoveryStatus(owner, 'e', 'undelivered')
  assert.equal(missing.work[wp].recoveryRequest.receivedAt, undefined)
  assert.equal(missing.events.filter(e => e.requestId === undelivered.id && e.action === 'recovery_requested').length, 1)
  assert.match(await card(page, 'e').getByTestId('recovery-detail').innerText(), /登録|registered/i)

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
  await restartServer(api, 2)
  const reviewURL = projectURL('c', 'recovery/decision')
  const replayed = await replayOperation(api, reviewURL, reviewed.payload)
  assert.deepEqual(replayed.review, reviewed.record)
  assert.equal((await api.post(reviewURL, { data: { ...reviewed.payload, action: 'decline', reason: 'different decision' } })).status(), 409)
  const afterRestart = await state('c')
  assert.deepEqual(afterRestart.work[wp].recoveryRequest.review, reviewed.record)
  assert.deepEqual(afterRestart.events.filter(e => e.requestId === proposal.id), reviewed.events)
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
  console.log(JSON.stringify({ viewport, actor: 'owner', proposal: proposal.id, undelivered: undelivered.id,
    resumed: resumedRequest.id, execution: attempt.id, candidate: attempt.candidateSHA, manifest: resumedGate.target.manifestSHA256,
    spent: verified.ledger.spent, reserved: verified.ledger.reserved, result: 'signed recovery, two real restarts, one verified execution' }))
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
  await owner.page.getByRole('combobox', { name: /UI language|表示言語/ }).selectOption('ja')
  const stoppedCard = card(owner.page, stopped.id)
  await stoppedCard.getByTestId('recovery-request').waitFor()
  assert.match(await stoppedCard.innerText(), /AIエージェントに再開を依頼/)
  await card(owner.page, pending.id).getByTestId('project-decision').click()
  await readVerifiedArtifact(owner.page, pending.id, state.requests[pending.decisions[0].requestId], pending.name + '\n')
}

try {
  const owner = await login('owner')
  const initial = await json(owner.api, projectsURL)
  assert.deepEqual(initial.projects, [])
  if (proposalTrial) {
    assert.equal(initial.candidates.length, 1)
    const id = initial.candidates[0].id
    await registerAndStart(owner, [id])
    await requestFromCard(owner, id, 'accepted')
    await recoveryStatus(owner, id, 'proposal')
    const participant = await login('participant', 'owner')
    await card(participant.page, id).getByTestId('project-proposal-review').waitFor()
    assert.equal(await participant.page.getByTestId('my-proposal-count').textContent(), '1')
  } else if (observe) {
    assert.equal(initial.candidates.length, 4)
    await prepareObservation(owner, initial.candidates)
  } else {
    assert.equal(initial.candidates.length, 6)
    await registerAndStart(owner, ['a', 'b'])
    const reviewer = await login('participant', 'reviewer')
    await reviewer.page.context().clearCookies()
    await reviewer.page.goto(entries.participant)
    await reviewer.page.getByTestId('project-list').waitFor()
    assert.equal((await json(reviewer.api, origin + '/api/auth/session')).user.login, 'reviewer')
    await verifyBrowsers(reviewer)
    await registerAndStart(owner, ['c', 'd', 'e', 'f'])
    await verifyOwnerRecovery(owner, reviewer)
  }
  assert.deepEqual(unexpected, [])
} finally {
  await browser.close()
}
