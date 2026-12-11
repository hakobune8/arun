// Browser regression for only the private loopback projects in TestFinalModelProposalWeb.
import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { mkdir, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { text } from 'node:stream/consumers'
import { promisify } from 'node:util'
import { chromium } from 'playwright'

const { origin, entry, action, modelFixture, phaseGrant } = JSON.parse(await text(process.stdin))
const main = 'fixture-project'
const other = 'comparison'
const wp = 'WP-03'
const evidence = process.env.ARUN_WP03_WEB_EVIDENCE_DIR
const api = (id, operation) => origin + '/api/rdad/projects/' + id + '/' + operation
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE_PATH })

try {
  const views = action === 'start' ? [1440] : [390, 1440]
  for (const width of views) {
    const page = await browser.newPage({ viewport: { width, height: width === 1440 ? 1000 : 844 }, locale: 'ja-JP' })
    await page.route(url => url.origin !== origin && url.origin !== new URL(entry).origin, route => route.abort())
    await page.goto(entry)
    await page.getByTestId('project-list').waitFor()
    assert.equal(new URL(page.url()).origin, origin)
    const card = id => page.locator('[data-testid="project-card"][data-project-id="' + id + '"]')
    const post = async (button, url) => {
      const [response] = await Promise.all([page.waitForResponse(r => r.url() === url && r.request().method() === 'POST'), button.click()])
      assert.equal(response.status(), 200, await response.text())
      return response.json()
    }
    if (action === 'start') {
      for (const id of [main, other]) {
        await page.getByTestId('project-choice').selectOption(id)
        await post(page.getByTestId('project-register'), origin + '/api/rdad/projects')
        await card(id).getByTestId('project-open').click()
        await post(page.getByTestId('project-start'), api(id, 'start'))
        await page.getByTestId('projects-back').click()
      }
      await page.close()
      continue
    }
    const state = async id => {
      const response = await request(api(id, 'state'))
      assert.equal(response.status, 200)
      return JSON.parse(response.body)
    }
    const request = (url, data) => page.evaluate(async ({ url, data }) => {
      const response = await fetch(url, data ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) } : {})
      return { status: response.status, body: await response.text() }
    }, { url, data })
    await card(other).getByText('停止', { exact: true }).first().waitFor()
    assert.equal(await card(other).getByTestId('project-decision').count(), 0)
    if (action === 'waiting') {
      await card(main).getByText('変更案を準備中', { exact: true }).first().waitFor()
      assert.equal(await card(main).getByTestId('recovery-request').count(), 0)
      const work = (await state(main)).work[wp]
      assert.equal(work.state, 'awaiting_proposal')
      assert.equal(work.stopId, undefined)
      assert.equal(work.recoveryRequest, undefined)
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1))
      if (evidence) {
        await mkdir(evidence, { recursive: true, mode: 0o700 })
        await page.screenshot({ path: join(evidence, 'waiting-list-' + width + '.png'), fullPage: true })
      }
      await card(main).getByTestId('project-open').click()
      const detail = page.getByTestId('rdad-work')
      await detail.getByText('変更案を準備中', { exact: true }).waitFor()
      assert.equal(await detail.getByTestId('recovery-request').count(), 0)
      if (evidence) await page.screenshot({ path: join(evidence, 'waiting-detail-' + width + '.png'), fullPage: true })
      if (width < 640) await page.getByRole('button', {name: 'ナビゲーションメニュー'}).click()
      const [reference] = await Promise.all([page.waitForEvent('popup'), page.getByRole('link', {name: /^RDAD 仕様/}).click()])
      assert.equal(new URL(reference.url()).pathname, '/rdad-v0.4.html')
      await reference.getByRole('heading', { name: /Gate Integrity and Self-Modification Constraints/ }).waitFor()
      assert.equal(await reference.locator('meta[name="rdad-source-revision"]').getAttribute('content'), 'd9eafbbbbf86c76a125555b9c2eb214dbbe736f2')
      assert.match(await reference.getByRole('link', {name: '最小実践テンプレート'}).getAttribute('href'), /d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/)
      assert.ok(await reference.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1))
      if (evidence) await reference.screenshot({ path: join(evidence, 'spec-' + width + '.png') })
      await reference.close()
      await page.close()
      continue
    }
    const proposal = action === 'decide'
    if (proposal) {
      if (width === 390) {
        assert.equal(await card(main).getByTestId('project-decision').count(), 0)
        assert.equal((await state(main)).work[wp].state, 'awaiting_proposal')
        const result = await promisify(execFile)(modelFixture, ['-test.run=^TestModelGatewayProposalFeedsNative$/^valid$', '-test.v'], {
          env: {...process.env, ARUN_WP03_WEB_FIXTURE_GRANT:phaseGrant},
          timeout: 45000,
        })
        process.stdout.write(result.stdout)
      }
      await card(main).getByTestId('project-decision').waitFor()
    } else {
      assert.equal(action, 'readback')
      await card(main).getByText('完了', { exact: true }).first().waitFor()
    }
    const s = await state(main)
    const work = s.work[wp]
    assert.equal(work.state, proposal ? 'awaiting_acceptance' : 'accepted')
    const attempt = work.attempts[0]
    const gate = s.requests[work.requestId]
    assert.equal(work.attempts.length, 1)
    assert.match(attempt.proposalSHA256, /^[a-f0-9]{64}$/)
    assert.equal(attempt.verification.manifest.actual_os, 'linux')
    assert.equal(attempt.verification.manifest.arch, 'arm64')
    assert.equal(gate.target.candidateSHA, attempt.candidateSHA)
    assert.equal(gate.target.manifestSHA256, attempt.verification.manifest_sha256)
    assert.equal(await page.getByTestId('my-decision-count').innerText(), proposal ? '1' : '0')
    if (proposal) {
      await card(main).getByTestId('project-decision').click()
    } else {
      await page.goto(origin + '/#projects/' + main + '?' + new URLSearchParams({request: gate.id}))
    }
    const decision = page.getByTestId('rdad-request')
    await decision.waitFor()
    assert.ok((await decision.innerText()).includes(gate.target.candidateSHA.slice(0, 7)))
    assert.equal(await decision.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), gate.target.manifestSHA256)
    if (proposal) {
      await decision.getByTestId('rdad-artifact-preview').filter({ hasText: 'out.txt' }).click()
      const artifact = decision.getByTestId('rdad-artifact-text')
      await artifact.waitFor()
      assert.equal((await artifact.innerText()).trim(), 'content supplied by the fixture model')
    } else {
      const recorded = decision.getByRole('status')
      await recorded.getByText('承認', { exact: true }).waitFor()
      await recorded.getByText('owner', { exact: true }).waitFor()
      assert.equal(await decision.getByTestId('rdad-approve').count(), 0)
    }
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1))
    if (evidence) {
      await mkdir(evidence, { recursive: true, mode: 0o700 })
      await page.screenshot({ path: join(evidence, action + '-' + width + '.png'), fullPage: true })
    }
    const binding = { action, width, proposal: attempt.proposalSHA256, candidate: gate.target.candidateSHA, manifest: gate.target.manifestSHA256 }
    if (proposal && width === 1440) {
      const answer = { requestId: gate.id, target: gate.target, action: 'approve', reason: '' }
      const send = data => request(api(main, 'decide'), data)
      const stale = await send({ ...answer, target: { ...gate.target, manifestSHA256: '0'.repeat(64) } })
      assert.equal(stale.status, 409)
      const decided = await post(decision.getByTestId('rdad-approve'), api(main, 'decide'))
      assert.equal(decided.work[wp].state, 'accepted')
      assert.deepEqual(decided.ledger, s.ledger)
      const committed = decided.events.filter(e => e.action === 'gate_decided' && e.requestId === gate.id)
      assert.equal(committed.length, 1)
      assert.equal(committed[0].candidateSHA, binding.candidate)
      assert.equal(committed[0].manifestSHA256, binding.manifest)
      binding.actor = committed[0].actor
      const replay = await send(answer)
      assert.equal(replay.status, 200, replay.body)
      assert.equal(JSON.parse(replay.body).events.filter(e => e.action === 'gate_decided' && e.requestId === gate.id).length, 1)
    }
    if (!proposal) {
      const events = s.events.filter(e => e.action === 'gate_decided' && e.requestId === gate.id)
      assert.equal(events.length, 1)
      assert.equal(events[0].candidateSHA, binding.candidate)
      assert.equal(events[0].manifestSHA256, binding.manifest)
      binding.actor = events[0].actor
      if (evidence && width === 1440) await writeFile(join(evidence, 'binding.json'), JSON.stringify(binding, null, 2) + '\n', { mode: 0o600 })
    }
    console.log('WP03_WEB', JSON.stringify(binding))
    await page.close()
  }
} finally {
  await browser.close()
}
