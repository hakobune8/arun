import assert from 'node:assert/strict'

export async function checkWorkspaceHeader(browser, origin, width) {
  const page = await browser.newPage({ locale: 'ja-JP', hasTouch: true, viewport: { width, height: 844 } })
  const login = 'fixture-owner-with-a-long-username'
  let authenticated = true
  let signOuts = 0
  const unexpected = []
  page.on('pageerror', error => unexpected.push(error.message))
  await page.route(url => url.origin !== origin, route => { unexpected.push(route.request().url()); return route.abort() })
  await page.route('**/auth/logout', route => {
    signOuts++
    authenticated = false
    return route.fulfill({ status: 302, headers: { location: '/' } })
  })
  await page.route('**/api/**', route => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/auth/session') return route.fulfill({ json: {
      authenticated, authRequired: true, rdadProjectsEnabled: true, ...(authenticated && { user: { login } }),
    } })
    if (path === '/api/rdad/projects') return route.fulfill({ json: { candidates: [], projects: [] } })
    if (path === '/api/rdad/projects/remotes') return route.fulfill({ json: { repositories: [], projects: [] } })
    unexpected.push(path)
    return route.fulfill({ status: 404 })
  })
  const narrow = width < 640
  const header = page.getByRole('banner')
  const navTrigger = header.getByRole('button', { name: 'ナビゲーションメニュー' })
  const nav = header.getByRole('navigation', { name: 'メインナビゲーション' })
  const account = header.getByTestId('account-menu')
  const language = () => header.getByRole('combobox', { name: '表示言語' })
  const signOut = header.getByRole('link', { name: 'サインアウト' })
  const heading = page.getByRole('heading', { name: 'プロジェクト一覧' })
  const hasFocus = locator => locator.evaluate(element => element === document.activeElement)
  const expectExpanded = async (button, open) => assert.equal(await button.getAttribute('aria-expanded'), String(open))
  const fits = async locator => {
    const box = await locator.boundingBox()
    assert.ok(box && box.x >= 0 && box.x + box.width <= width && box.height >= 44, JSON.stringify(box))
  }

  try {
    await page.goto(origin + '/#projects')
    await heading.waitFor()
    await account.waitFor()
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width)
    assert.equal(await account.getAttribute('title'), '@' + login)
    assert.equal(await navTrigger.isVisible(), narrow)
    assert.equal(await nav.isVisible(), !narrow)
    await fits(account)
    if (narrow) {
      await fits(navTrigger)
      const brandBox = await header.getByRole('link', { name: 'ARUN ホーム' }).boundingBox()
      const navBox = await navTrigger.boundingBox()
      assert.equal(brandBox.y, navBox.y)
      assert.ok(navBox.x > width / 2)

      await navTrigger.tap()
      await expectExpanded(navTrigger, true)
      await nav.waitFor()
      assert.equal(await nav.getAttribute('id'), await navTrigger.getAttribute('aria-controls'))
      await fits(nav)
      await nav.getByRole('link', { name: 'プロジェクト', exact: true }).tap()
      await expectExpanded(navTrigger, false)
      assert.ok(await hasFocus(navTrigger))

      await navTrigger.press('Space')
      await page.keyboard.press('Tab')
      assert.ok(await hasFocus(nav.getByRole('link', { name: 'プロジェクト', exact: true })))
      await page.keyboard.press('Tab')
      assert.ok(await hasFocus(nav.getByRole('link', { name: /^RDAD 仕様/ })))
      await page.keyboard.press('Escape')
      await expectExpanded(navTrigger, false)
      assert.ok(await hasFocus(navTrigger))

      await navTrigger.tap()
      await account.tap()
      await expectExpanded(navTrigger, false)
      await expectExpanded(account, true)
      assert.ok(await signOut.isVisible())
      await navTrigger.tap()
      await expectExpanded(account, false)
      await expectExpanded(navTrigger, true)
      await navTrigger.tap()
      await expectExpanded(navTrigger, false)
      assert.ok(await hasFocus(navTrigger))

      await navTrigger.press('Enter')
      const mobileNavId = await navTrigger.getAttribute('aria-controls')
      await page.setViewportSize({ width: 1440, height: 844 })
      await nav.getByRole('link', { name: /^RDAD 仕様/ }).waitFor()
      await page.locator('[id=' + JSON.stringify(mobileNavId) + '][hidden]').waitFor({ state: 'attached' })
      // Switching back to narrow must not reopen the disclosure.
      await page.setViewportSize({ width, height: 844 })
      await expectExpanded(navTrigger, false)
    } else {
      assert.equal(await nav.getByRole('link', { name: 'プロジェクト', exact: true }).getAttribute('href'), '#projects')
      assert.equal(await nav.getByRole('link', { name: /^RDAD 仕様/ }).getAttribute('href'), '/rdad-v0.4.html')
      await header.getByRole('link', { name: 'ARUN ホーム' }).focus()
      await page.keyboard.press('Tab')
      assert.ok(await hasFocus(nav.getByRole('link', { name: 'プロジェクト', exact: true })))
    }

    await account.press('Enter')
    await expectExpanded(account, true)
    const controlled = await account.getAttribute('aria-controls')
    assert.ok(await page.locator('[id=' + JSON.stringify(controlled) + ']').isVisible())
    await page.keyboard.press('Tab')
    assert.ok(await hasFocus(language()))
    // Escape from a link in the disclosure returns focus to its trigger.
    await page.keyboard.press('Tab')
    assert.ok(await hasFocus(signOut))
    await page.keyboard.press('Escape')
    await expectExpanded(account, false)
    assert.ok(await hasFocus(account))

    await account.press('Space')
    await page.keyboard.press('Tab')
    await page.keyboard.press('Tab')
    await page.keyboard.press('Tab')
    await expectExpanded(account, false)
    assert.ok(!(await hasFocus(account)), 'tabbing out must not steal focus back')
    if (narrow) assert.ok(await hasFocus(navTrigger))

    await account.tap()
    await heading.tap({ position: { x: 3, y: 10 } })
    await expectExpanded(account, false)
    assert.ok(await hasFocus(account))

    await account.tap()
    await language().selectOption('en')
    assert.ok(await hasFocus(account))
    await expectExpanded(account, false)
    assert.equal(await page.locator('html').getAttribute('lang'), 'en')
    await account.tap()
    await header.getByRole('combobox', { name: 'UI language' }).selectOption('ja')
    await expectExpanded(account, false)
    assert.ok(await hasFocus(account))

    await account.tap()
    await signOut.tap()
    await page.getByRole('link', { name: 'GitHub でサインイン' }).waitFor()
    assert.equal(signOuts, 1)
    assert.equal(await account.count(), 0)
    await fits(language())
    await language().selectOption('en')
    await page.getByRole('link', { name: 'Sign in with GitHub' }).waitFor()
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width)
    assert.deepEqual(unexpected, [])
    process.stdout.write('WP-03 header Fixture: layout, touch, keyboard and focus passed at ' + width + 'px\n')
  } finally {
    await page.close()
  }
}
