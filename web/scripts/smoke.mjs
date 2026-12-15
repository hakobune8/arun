import { mkdir } from 'node:fs/promises'
import assert from 'node:assert/strict'
import { chromium } from 'playwright'
import { preview } from 'vite'
import { checkWorkspaceHeader } from './header-smoke.mjs'
import { checkProjectReadStates } from './project-read-smoke.mjs'
import { checkProjectIntake } from './project-intake-smoke.mjs'
import { checkPlanningRefresh, checkRemoteProjects } from './remote-project-smoke.mjs'

const port = 4173

async function checkViewport(browser, name, width, height) {
  const page = await browser.newPage({ viewport: { width, height }, locale: 'en-US' })
  const unexpected = []
  const actor = name === 'mobile' ? 'reader' : 'owner'
  const reason = 'signed verification evidence unavailable'
  const work = { id: 'WP-01', state: 'blocked', blockedKind: 'signed_evidence', reason, requestId: 'gate' }
  const request = { id: 'gate', wp: work.id, state: 'pending', allowedDecisions: [] }
  const recoveryRequest = { id: 'old-request', wp: work.id, stopId: 'old-stop', actor: 'owner', status: 'rechecking' }
  const sample = { id: 'sample', name: 'Sample project', owner: 'owner', status: 'in_progress',
    completed: 0, total: 1, currentWP: work.id, reason: 'waiting for codex worker result', decisions: [], recoveryRequest }
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/session') return route.fulfill({ json: {
      authenticated: true, rdadProjectsEnabled: true, user: { login: actor },
    } })
    if (path === '/api/rdad/projects') return route.fulfill({ json: {
      projects: [sample,
        { id: 'hold', name: 'Recovery project', status: 'stopped', owner: 'owner', currentWP: work.id,
          reason, nextActor: 'owner', completed: 0, total: 1, decisions: [] }],
      candidates: [],
    } })
    if (path === '/api/rdad/projects/remotes') return route.fulfill({ json: {repositories: [], projects: []} })
    if (path === '/api/rdad/projects/sample/state') return route.fulfill({ json: {
      phase: 'Example', planVersion: 'v1', work: { [work.id]: { id: work.id, state: 'accepted', recoveryRequest } },
    } })
    if (path === '/api/rdad/projects/hold/state') return route.fulfill({ json: {
      phase: 'Recovery', goal: 'Restore evidence', planVersion: 'v1', work: { [work.id]: work }, requests: { gate: request },
    } })
    if (path === '/api/rdad/projects/hold/overview' || path === '/api/rdad/projects/sample/overview') return route.fulfill({ json: {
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
  const account = page.getByTestId('account-menu')
  assert.equal(await page.getByRole('combobox', { name: 'UI language' }).isVisible(), false)
  await account.press('Enter')
  assert.equal(await page.getByRole('link', { name: 'Sign out' }).getAttribute('href'), '/auth/logout')
  await page.keyboard.press('Escape')
  assert.equal(await account.evaluate(summary => summary === document.activeElement), true)
  assert.equal(await page.getByRole('combobox', { name: 'UI language' }).isVisible(), false)
  await account.click()
  await page.getByRole('combobox', { name: 'UI language' }).selectOption('ja')
  assert.equal(await page.getByRole('combobox', { name: '表示言語' }).isVisible(), false)
  await account.click()
  assert.equal(await page.getByRole('link', { name: 'サインアウト' }).isVisible(), true)
  await page.screenshot({ path: `../tmp/wp03-account-menu-${width}.png` })
  await page.getByRole('heading', {level: 1, name: 'プロジェクト一覧'}).click()
  assert.equal(await page.getByRole('combobox', { name: '表示言語' }).isVisible(), false)
  if (width < 640) await page.getByRole('button', { name: 'ナビゲーションメニュー' }).click()
  const navigation = page.getByRole('navigation', { name: 'メインナビゲーション' })
  assert.equal(await navigation.getByRole('link', { name: 'プロジェクト', exact: true }).getAttribute('href'), '#projects')
  const [reference] = await Promise.all([
    page.context().waitForEvent('page'),
    navigation.getByRole('link', { name: /RDAD 仕様/ }).click(),
  ])
  try {
    await reference.getByRole('heading', { level: 1, name: /RDAD v0\.4/ }).waitFor()
    assert.equal(new URL(reference.url()).pathname, '/rdad-v0.4.html')
    assert.equal(await reference.locator('meta[name="rdad-source-revision"]').getAttribute('content'), 'd9eafbbbbf86c76a125555b9c2eb214dbbe736f2')
    assert.equal(await reference.locator('main article h2').count(), 13)
    await reference.screenshot({ path: `../tmp/wp03-rdad-reference-index-${width}.png` })
    const toc = reference.getByRole('navigation', { name: '目次' })
    await toc.getByRole('link', { name: /Autonomous Workflow & Lifecycle/ }).click()
    assert.ok(await reference.getByRole('heading', { name: /Phase Tracking Policy/ }).isVisible())
    assert.equal(await reference.evaluate(() => document.documentElement.scrollWidth), width)
    await reference.screenshot({ path: `../tmp/wp03-rdad-reference-${width}.png` })
  } finally {
    await reference.close()
  }
  const sampleCard = page.locator('article[data-project-id="sample"]')
  await sampleCard.getByText('ARUN が Codex の実行結果を待っています。', { exact: true }).waitFor()
  assert.equal(await sampleCard.getByText('ARUN が作業中です。', { exact: true }).count(), 0)
  assert.equal(await sampleCard.getByTestId('recovery-status').count(), 0)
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
  Object.assign(sample, { status: 'complete', reason: '', currentWP: '', completed: 1 })
  await page.getByTestId('projects-back').click()
  await sampleCard.getByTestId('project-open').click()
  await details.getByText('受入済み', { exact: true }).waitFor()
  await details.getByText('以前の停止への依頼', { exact: true }).click()
  await details.locator('[data-testid="recovery-history-status"][data-status="rechecking"]').waitFor()
  assert.equal(await details.getByTestId('recovery-status').count(), 0)
  assert.equal(await details.getByTestId('recovery-request').count(), 0)
  Object.assign(sample, { status: 'stopped', currentWP: work.id, completed: 0, stopId: 'new-stop', canRequestRecovery: actor === 'owner' })
  await page.getByTestId('projects-back').click()
  await sampleCard.getByText('以前の停止への依頼', { exact: true }).waitFor()
  assert.equal(await sampleCard.getByTestId('recovery-request').count(), actor === 'owner' ? 1 : 0)
  sample.stopId = recoveryRequest.stopId
  await page.reload()
  await sampleCard.locator('[data-testid="recovery-status"][data-status="rechecking"]').waitFor()
  assert.equal(await sampleCard.getByTestId('recovery-request').count(), 0)
  assert.deepEqual(unexpected, [])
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
  await checkProjectIntake(browser, `http://127.0.0.1:${port}`, 1440, 'create')
  await checkProjectIntake(browser, `http://127.0.0.1:${port}`, 320, 'read')
  await checkProjectReadStates(browser, `http://127.0.0.1:${port}`, 390)
  await checkProjectIntake(browser, `http://127.0.0.1:${port}`, 320, 'create', 'gitea')
  await checkProjectIntake(browser, `http://127.0.0.1:${port}`, 1440, 'read', 'gitea')
  await checkProjectReadStates(browser, `http://127.0.0.1:${port}`, 390, 'gitea')
  for (const width of [320, 390, 1440]) await checkWorkspaceHeader(browser, `http://127.0.0.1:${port}`, width)
  await checkPlanningRefresh(browser, `http://127.0.0.1:${port}`)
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
