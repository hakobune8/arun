// Run from web/ after npm run build. Only local fixtures are served.
import assert from 'node:assert/strict'
import { chromium } from 'playwright'
import { preview } from 'vite'

const wp = 'WP-navigation'
const expires = new Date(Date.now() + 3_600_000).toISOString()
const planVersion = 'schedule-test'
let generation = 1
let permission = true
let overviewReads = 0

function fixture() {
  const candidate = String(generation).repeat(40)
  const digest = String(generation).repeat(64)
  const id = 'gate-' + generation
  const contract = 'c'.repeat(64)
  const target = { candidateSHA: candidate, contractSHA256: contract, contractVersion: 'v1', manifestSHA256: digest, artifacts: [] }
  const request = { id, wp, target, owner: 'reviewer', state: 'pending', expires }
  const verification = { status: 'Pass', manifest_sha256: digest, manifest: {
    commit: candidate, contract_version: 'v1', contract_sha256: contract, conditions: [], observed_at: new Date().toISOString(),
  } }
  const attempt = { id: 'run-' + generation, number: generation, state: 'verified', candidateSHA: candidate, verification }
  return {
    overview: { actor: 'reviewer', role: 'owner', owner: 'reviewer', planVersion, expires, revoked: false,
      operations: ['view'], budget: {}, gates: [{ wp, judge: 'reviewer', trigger: 'awaiting_decision', requestId: id, expires }] },
    state: { goal: 'schedule', phase: 'test', planVersion, requests: { [id]: request },
      work: { [wp]: { id: wp, state: 'awaiting_acceptance', requestId: id, attempts: [attempt] } } },
  }
}

const server = await preview({ preview: { host: '127.0.0.1', port: 0 } })
let browser
try {
  browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE_PATH })
  const page = await browser.newPage({ viewport: { width: 1280, height: 900 } })
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/session') {
      return route.fulfill({ json: { authRequired: true, authenticated: true, user: { login: 'reviewer' }, rdadEnabled: true } })
    }
    if (path.startsWith('/api/rdad/')) {
      assert.equal(route.request().method(), 'GET')
      if (!permission) return route.fulfill({ status: 403, json: { error: 'permission denied' } })
      if (path.endsWith('/overview')) overviewReads++
      return route.fulfill({ json: fixture()[path.split('/').pop()] })
    }
    return route.fulfill({ json: [] })
  })
  await page.goto('http://127.0.0.1:' + server.httpServer.address().port)
  await page.getByRole('button', { name: 'RDAD', exact: true }).click()

  const action = page.getByRole('button', { name: wp, exact: true })
  const detail = page.getByTestId('rdad-request')
  await action.waitFor()
  const before = overviewReads
  await action.click()
  await page.waitForFunction(() => document.activeElement?.matches('[data-testid="rdad-request"]'))
  assert.ok(overviewReads > before)
  assert.match(await detail.getByTestId('rdad-target').innerText(), /1{40}/)
  assert.equal(await detail.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), '1'.repeat(64))

  generation++
  await action.click()
  await page.locator('[role="status"]').filter({ hasText: /no longer current|更新または終了/ }).waitFor()
  assert.equal(await detail.evaluate(el => el.contains(document.activeElement)), false)
  await action.click()
  await page.waitForFunction(() => document.activeElement?.matches('[data-testid="rdad-request"]'))
  assert.equal(await detail.getByTestId('rdad-current-verification').getAttribute('data-manifest-sha256'), '2'.repeat(64))

  permission = false
  await action.click()
  await page.getByRole('alert').filter({ hasText: '403' }).waitFor()
  assert.equal(await detail.count(), 0)
  console.log('Passed current request navigation, replacement, and access changes')
} finally {
  try {
    await browser?.close()
  } finally {
    await new Promise(resolve => server.httpServer.close(resolve))
  }
}
