import { mkdir } from 'node:fs/promises'
import assert from 'node:assert/strict'
import { chromium } from 'playwright'
import { preview } from 'vite'
import { checkRemoteProjects } from './remote-project-smoke.mjs'

const port = 4173

async function checkViewport(browser, name, width, height) {
  const page = await browser.newPage({ viewport: { width, height }, locale: 'en-US' })
  const unexpected = []
  const actor = name === 'mobile' ? 'reader' : 'owner'
  const reason = 'signed verification evidence unavailable'
  const work = { id: 'WP-01', state: 'blocked', blockedKind: 'signed_evidence', reason, requestId: 'gate' }
  const request = { id: 'gate', wp: work.id, state: 'pending', allowedDecisions: [] }
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/session') return route.fulfill({ json: {
      authenticated: true, rdadProjectsEnabled: true, user: { login: actor },
    } })
    if (path === '/api/rdad/projects') return route.fulfill({ json: {
      projects: [{ id: 'sample', name: 'Sample project', status: 'in_progress', completed: 0, total: 1, currentWP: 'WP-01', decisions: [] },
        { id: 'hold', name: 'Recovery project', status: 'stopped', owner: 'owner', currentWP: work.id,
          reason, nextActor: 'owner', completed: 0, total: 1, decisions: [] }],
      candidates: [],
    } })
    if (path === '/api/rdad/projects/remotes') return route.fulfill({ json: {repositories: [], projects: []} })
    if (path === '/api/rdad/projects/hold/state') return route.fulfill({ json: {
      phase: 'Recovery', goal: 'Restore evidence', planVersion: 'v1', work: { [work.id]: work }, requests: { gate: request },
    } })
    if (path === '/api/rdad/projects/hold/overview') return route.fulfill({ json: {
      actor, owner: 'owner', planVersion: 'v1', operations: ['view'], budget: {}, gates: [{ wp: work.id, trigger: 'blocked' }],
    } })
    unexpected.push(path)
    return route.fulfill({ status: 404, json: {} })
  })
  await page.goto(`http://127.0.0.1:${port}/`, { waitUntil: 'networkidle' })
  await page.getByRole('link', { name: 'Sample project' }).waitFor()
  assert.equal(await page.getByTestId('my-decision-count').innerText(), '0')
  assert.deepEqual(unexpected, [], 'unexpected API reads on the project list')
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
  if (overflow > 1) {
    throw new Error(`${name} has horizontal overflow of ${overflow}px`)
  }
  await page.screenshot({ path: `../tmp/webui-${name}.png`, fullPage: true })
  await page.getByRole('combobox', { name: 'UI language' }).selectOption('ja')
  const card = page.locator('[data-project-id="hold"]')
  const next = actor === 'owner' ? /バックアップから検証記録と成果物を復元/ : /プロジェクトオーナー（owner）による検証記録の復元を待って/
  await card.getByText('停止', { exact: true }).waitFor()
  await card.getByText(next).waitFor()
  await card.getByRole('link', { name: 'Recovery project' }).click()
  const details = page.getByTestId('rdad-work')
  await details.getByText(next).waitFor()
  await details.getByText('成果物と署名付きの検証記録を照合できません。').waitFor()
  assert.equal(await details.getByTestId('rdad-request').count(), 0)
  assert.equal(await details.getByRole('button').count(), 0)
  assert.deepEqual(unexpected, [], 'unexpected API reads while a decision is on hold')
  await page.close()
}

let server
let browser
try {
  await mkdir('../tmp', { recursive: true })
  server = await preview({ preview: { host: '127.0.0.1', port, strictPort: true } })
  browser = await chromium.launch()
  await checkViewport(browser, 'mobile', 390, 844)
  await checkViewport(browser, 'desktop', 1440, 1000)
  await checkRemoteProjects(browser, `http://127.0.0.1:${port}`, 1440)
  await checkRemoteProjects(browser, `http://127.0.0.1:${port}`, 390)
} finally {
  if (browser) await browser.close()
  await new Promise((resolve, reject) => {
    const httpServer = server?.httpServer
    if (!httpServer) {
      resolve()
      return
    }
    httpServer.close((err) => (err ? reject(err) : resolve()))
  })
}
