// Runs only against the two private loopback projects installed by TestBetaSelfApplication.
import assert from 'node:assert/strict'
import { text } from 'node:stream/consumers'
import { chromium } from 'playwright'

const { origin: expectedOrigin, entry, action, automatic } = JSON.parse(await text(process.stdin))
const main = 'arun-beta'
const peer = 'comparison'
const wp = 'WP-02'
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE_PATH })
try {
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, locale: 'ja-JP' })
  await page.route(url => !['localhost', '127.0.0.1'].includes(url.hostname), r => r.abort())
  await page.goto(entry)
  await page.getByTestId('project-list').waitFor()
  const origin = new URL(page.url()).origin
  if (expectedOrigin) assert.equal(origin, expectedOrigin)
  const route = (id, operation) => origin + '/api/rdad/projects/' + id + '/' + operation
  const card = id => page.locator('[data-testid="project-card"][data-project-id="' + id + '"]')
  const request = (url, body) => page.evaluate(async ({ url, body }) => {
    const response = await fetch(url, body ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) } : {})
    return { status: response.status, text: await response.text() }
  }, { url, body })
  const state = async id => {
    const response = await request(route(id, 'state'))
    assert.equal(response.status, 200)
    return JSON.parse(response.text)
  }
  async function authorizedClick(button, url) {
    const [response] = await Promise.all([page.waitForResponse(r => r.url() === url && r.request().method() === 'POST'), button.click()])
    assert.equal(response.status(), 200, await response.text())
    return response.json()
  }
  if (action === 'register') {
    for (const id of [main, peer]) {
      await page.getByTestId('project-choice').selectOption(id)
      await authorizedClick(page.getByTestId('project-register'), origin + '/api/rdad/projects')
      await card(id).waitFor()
    }
    for (const id of [main, peer]) {
      await card(id).getByTestId('project-open').click()
      await authorizedClick(page.getByTestId('project-start'), route(id, 'start'))
      await page.getByTestId('projects-back').click()
    }
    if (automatic) {
      await authorizedClick(card(main).getByTestId('recovery-request'), route(main, 'recovery'))
    }
  } else if (action === 'accepted') {
    assert.ok(!automatic)
    await page.route('**/api/rdad/**', route => {
      assert.equal(route.request().method(), 'GET')
      return route.continue()
    })
    await page.reload()
    const row = card(main)
    await row.waitFor()
    assert.match(await row.innerText(), /完了/)
    assert.equal(await row.getByTestId('project-decision').count(), 0)
    assert.equal(await page.getByTestId('my-decision-count').innerText(), '0')
    const s = await state(main)
    const gate = s.requests[s.work[wp].requestId]
    assert.equal(s.work[wp].state, 'accepted')
    assert.equal(gate.decision.actor, 'owner')
    assert.equal(gate.decision.action, 'approve')
    await page.goto(origin + '/#projects/' + main + '?' + new URLSearchParams({ request: gate.id }))
    await page.reload()
    const detail = page.getByTestId('rdad-request')
    assert.match(await detail.getByRole('status').innerText(), /承認.*owner/)
    assert.equal(await detail.getByTestId('rdad-approve').count(), 0)
    assert.equal(await detail.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), gate.target.manifestSHA256)
    assert.ok((await detail.innerText()).includes(gate.target.candidateSHA.slice(0, 12)))
    console.log('WP02_READBACK', gate.id, gate.decision.actor, gate.decision.at, gate.target.candidateSHA, gate.target.manifestSHA256)
  } else {
    const s = await state(main)
    const peerState = await state(peer)
    const gate = s.requests[s.work[wp].requestId]
    assert.equal(gate.state, 'pending')
    assert.equal(gate.target.candidateSHA, s.work[wp].attempts[0].candidateSHA)
    if (automatic) {
      const r = s.work[wp].recoveryRequest
      assert.equal(r.projectId, main)
      assert.equal(r.wp, wp)
      assert.equal(r.agent, 'recovery-worker')
      assert.equal(r.outcome, 'recheck')
      assert.equal(r.status, 'resumed')
      assert.ok(Date.parse(r.receivedAt) >= Date.parse(r.requestedAt))
      for (const name of ['recovery_requested', 'recovery_received', 'recovery_result', 'recovery_resumed']) {
        assert.equal(s.events.filter(e => e.requestId === r.id && e.action === name).length, 1, name)
      }
    }
    const peerReq = peerState.requests?.[peerState.work[wp].requestId]
    if (action === 'inspect') {
      if (automatic) {
        // The correct execution, WP name and session still cannot authorize another project’s request.
        assert.ok(peerReq)
        assert.equal(peerReq.state, 'pending')
        assert.ok(Date.now() < Date.parse(peerReq.expires))
        const response = await request(route(main, 'decide'), { requestId: peerReq.id, target: peerReq.target, action: 'approve', reason: '' })
        assert.ok([403, 409].includes(response.status), 'cross-project answer ' + response.status)
        const unchanged = await state(main)
        assert.deepEqual(unchanged.requests[gate.id], gate)
        assert.deepEqual(unchanged.ledger, s.ledger)
        console.log('WP02_DENIED cross-project', response.status, peerReq.id, gate.id)
      } else {
        assert.equal(peerReq, undefined)
        assert.equal(peerState.work[wp].state, 'verified')
      }
      await card(main).getByTestId('project-decision').click()
      const detail = page.getByTestId('project-detail')
      assert.equal(await detail.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), gate.target.manifestSHA256)
      for (const path of ['checks/gate-decision-evidence.json', 'review/summary.txt']) {
        const artifact = gate.target.artifacts.find(a => a.path === path)
        assert.ok(artifact, path + ' must appear in this signed acceptance target')
        const preview = detail.getByTestId('rdad-artifact-preview').filter({ hasText: path })
        const [response] = await Promise.all([
          page.waitForResponse(r => r.url().startsWith(route(main, 'artifact') + '?') && new URL(r.url()).searchParams.get('digest') === artifact.sha256),
          preview.click(),
        ])
        assert.equal(response.status(), 200)
        const content = await response.json()
        assert.equal(content.digest, artifact.sha256)
        assert.equal(content.format, 'text')
        assert.ok(content.text.trim())
        if (path.endsWith('.json')) {
          const report = JSON.parse(content.text)
          assert.equal(report.commit, gate.target.candidateSHA)
          assert.equal(report.exitCode, 0)
          assert.equal(report.id, 'gate-decision-evidence')
        }
      }
      // Inspection never answers the actual owner's gate.
      assert.equal((await state(main)).requests[gate.id].state, 'pending')
    } else {
      assert.equal(action, 'expiration')
      assert.ok(automatic && peerReq)
      assert.ok(Date.now() >= Date.parse(peerReq.expires))
      const response = await request(route(peer, 'decide'), { requestId: peerReq.id, target: peerReq.target, action: 'approve', reason: '' })
      assert.ok([403, 409].includes(response.status), 'expired answer ' + response.status)
      const after = await state(peer)
      assert.equal(after.requests[peerReq.id].decision, undefined)
      assert.deepEqual(after.ledger, peerState.ledger)
      assert.deepEqual(after.work[wp].attempts, peerState.work[wp].attempts)
      assert.equal((await state(main)).requests[gate.id].decision, undefined)
      console.log('WP02_DENIED expired', response.status, peerReq.id, peerReq.expires)
      // The human run has no peer gate and never enters this branch.
      await card(main).getByTestId('project-decision').click()
      const detail = page.getByTestId('rdad-request')
      await detail.getByTestId('rdad-reason').fill('独立した再現試験で検証済み候補を確認')
      await authorizedClick(detail.getByTestId('rdad-approve'), route(main, 'decide'))
      await page.reload()
      assert.match(await detail.getByRole('status').innerText(), /承認.*owner/)
      const recorded = await state(main)
      const saved = recorded.requests[gate.id].decision
      const events = recorded.events.filter(e => e.action === 'gate_decided' && e.requestId === gate.id)
      assert.equal(events.length, 1)
      assert.equal(events[0].candidateSHA, gate.target.candidateSHA)
      assert.equal(events[0].manifestSHA256, gate.target.manifestSHA256)
      assert.equal(events[0].wp, wp)
      assert.equal(events[0].actor, saved.actor)
      assert.equal(events[0].decision, 'approve')
      assert.equal(recorded.work[wp].state, 'accepted')
      assert.deepEqual(recorded.ledger, s.ledger)
      const stillExpired = await state(peer)
      assert.deepEqual(stillExpired.requests[peerReq.id], after.requests[peerReq.id])
      assert.deepEqual(stillExpired.ledger, after.ledger)
      assert.deepEqual(stillExpired.work[wp].attempts, after.work[wp].attempts)
      console.log('WP02_AUTOMATED_ACCEPTANCE', gate.id, saved.at, events[0].candidateSHA, events[0].manifestSHA256)
    }
  }
  console.log('WP02_WEB', action, automatic ? 'automatic regression' : 'owner candidate', 'passed')
} finally {
  await browser.close()
}
