import { mkdir } from 'node:fs/promises'
import assert from 'node:assert/strict'
import { chromium } from 'playwright'
import { preview } from 'vite'

const port = 4173

async function checkViewport(browser, name, width, height) {
  const page = await browser.newPage({ viewport: { width, height }, locale: 'en-US' })
  const unexpected = []
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/session') return route.fulfill({ json: {
      authenticated: true, rdadProjectsEnabled: true, user: { login: 'owner' },
    } })
    if (path === '/api/rdad/projects') return route.fulfill({ json: {
      projects: [{ id: 'sample', name: 'Sample project', status: 'in_progress', completed: 0, total: 1, currentWP: 'WP-01', decisions: [] }],
      candidates: [],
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
