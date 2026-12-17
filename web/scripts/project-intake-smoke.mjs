import assert from 'node:assert/strict'

export async function checkProjectIntake(browser, origin, width, mode, provider = 'github') {
  const host = provider === 'gitea' ? 'Gitea' : 'GitHub'
  const id = provider === 'gitea' ? 'gitea-' + 'a'.repeat(32) + '-42' : 'github-42'
  const page = await browser.newPage({ locale: 'ja-JP', viewport: { width, height: 844 } })
  const base = '/api/rdad/projects/remotes'
  const repo = { repositoryId: 42, fullName: 'sample/intake', canCreate: true, canLink: true, intakeRequired: true }
  const project = { id, name: repo.fullName, fullName: repo.fullName, repositoryId: 42, generation: 1, state: 'active', goals: [], intakeRequired: true, rfc: { state: '', sourceOperation: 'first' } }
  const choice = (n) => ({
    schemaVersion: 1, bundle: { id: 'guide', version: 'b' + n }, preset: { id: 'draft', version: 'p' + n },
    selectionDigest: String(n).repeat(64), approval: 'approved',
    originals: [{ id: 'handbook', version: 'doc' + n, source: 'Fixture handbook' }],
    destination: 'Fixture destination ' + n, currency: 'JPY', limitMicros: 2_000_000,
  })
  let selectedVersion = 2
  let intakeRevoked = false
  let linked = false
  let completed = false
  const writes = []
  const unexpected = []
  page.on('pageerror', error => unexpected.push(error.message))
  await page.route(url => url.origin !== origin, route => { unexpected.push(route.request().url()); return route.abort() })
  await page.route('**/api/**', async route => {
    const request = route.request()
    const { pathname, searchParams } = new URL(request.url())
    if (pathname === '/api/auth/session') return route.fulfill({ json: { provider, authenticated: true, rdadProjectsEnabled: true, user: { login: 'owner' } } })
    if (pathname === '/api/rdad/projects') return route.fulfill({ json: { candidates: [], projects: [] } })
    if (pathname === base) return route.fulfill({ json: { repositories: [{ ...repo, canLink: !linked }], projects: linked ? [project] : [] } })
    if (pathname === base + '/intake' && request.method() === 'GET') {
      assert.ok(linked)
      assert.equal(searchParams.get('repositoryId'), '42')
      assert.equal(searchParams.get('generation'), '1')
      if (intakeRevoked) return route.fulfill({ status: 403, json: { error: 'Fixture preview revoked' } })
      return route.fulfill({ json: { schemaVersion: 1, repositoryId: 42, generation: 1,
        choices: selectedVersion === 2 ? [choice(1), choice(2)] : [choice(selectedVersion)] } })
    }
    if (request.method() === 'POST') {
      const body = request.postDataJSON()
      writes.push({ pathname, body })
      if (pathname === base + '/link') {
        assert.equal(body.generation, 0)
        project.rfc.sourceOperation = body.initialIssueOperation
        linked = true
        return route.fulfill({ json: { id: project.id, generation: 1, state: 'active' } })
      }
      if (pathname === base + '/' + id + '/issues/' + mode) {
        const expected = choice(selectedVersion)
        assert.deepEqual(body.selection, { schemaVersion: 1, bundle: expected.bundle, preset: expected.preset, selectionDigest: expected.selectionDigest })
        assert.equal(body.operationId, project.rfc.sourceOperation)
        if (selectedVersion < 4) {
          const status = selectedVersion++ === 2 ? 403 : 409
          return route.fulfill({ status, json: { code: 'intake_selection_rejected', error: 'Fixture selection rejected' } })
        }
        completed = true
        project.intakeRequired = false
        delete project.rfc
        const issue = { id: 4201, repositoryId: 42, number: 1, url: (provider === 'gitea' ? 'https://git.example.test/team' : 'https://github.com') + '/sample/intake/issues/1',
          title: 'Fixture', body: '', updatedAt: '2026-12-04T00:00:00Z' }
        project.goals = [{ operationId: body.operationId, issue }]
        return route.fulfill({ json: { operationId: body.operationId, issue } })
      }
    }
    unexpected.push(pathname)
    return route.fulfill({ status: 404, json: { error: 'Unexpected fixture request' } })
  })

  try {
    await page.goto(origin)
    await page.getByTestId('new-project-menu').click()
    const dialog = page.getByRole('dialog', { name: '新規プロジェクト' })
    await dialog.getByRole('combobox', { name: host + ' リポジトリ' }).selectOption('42')
    await dialog.getByRole('button', { name: 'リポジトリを登録' }).click()
    await dialog.waitFor({ state: 'hidden' })
    const detail = page.getByTestId('remote-project-detail')
    await detail.waitFor()
    assert.equal(writes.length, 1)
    if (mode === 'create') {
      await detail.getByRole('radio', { name: '新規作成', exact: true }).check()
      await detail.getByLabel('タイトル').fill('Fixture')
    } else {
      await detail.getByLabel('Issue 番号または URL').fill('1')
    }
    const picker = detail.getByRole('combobox', { name: '資料 Bundle とモデルプリセット' })
    const review = detail.getByRole('button', { name: '選択内容を確認', exact: true })
    const submit = detail.getByRole('button', { name: mode === 'create' ? host + ' に起票' : '起点 Issue に登録', exact: true })
    await picker.selectOption({ label: 'guide · b2 / draft · p2' })
    await review.click()
    await detail.getByText('Fixture destination 2', { exact: true }).waitFor()
    intakeRevoked = true
    await detail.getByRole('button', { name: '更新', exact: true }).click()
    await detail.getByRole('alert').filter({ hasText: '権限が失効しました' }).waitFor()
    assert.equal(await detail.getByText('Fixture destination 2', { exact: true }).count(), 0)
    assert.equal(await submit.count(), 0)
    assert.equal(writes.length, 1, 'refresh must not submit the issue')
    intakeRevoked = false
    await detail.getByRole('button', { name: '選択肢を再取得' }).click()

    for (const version of [2, 3, 4]) {
      await picker.waitFor()
      assert.equal(await picker.inputValue(), '')
      assert.ok(await review.isDisabled())
      await picker.selectOption({ label: 'guide · b' + version + ' / draft · p' + version })
      await review.click()
      const summary = detail.getByRole('region', { name: 'Bundle とプリセット' })
      for (const value of ['guide · b' + version, 'draft · p' + version, 'Fixture handbook · doc' + version, 'Fixture destination ' + version, '承認済み']) {
        await summary.getByText(value, { exact: true }).waitFor()
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width)
      if (version === 2) assert.equal(writes.length, 1)
      await submit.click()
      if (version < 4) {
        await detail.getByRole('alert').filter({ hasText: version === 2 ? '権限が失効しました' : '登録状態が変わりました' }).waitFor()
        assert.ok(await review.isDisabled())
        assert.equal(await detail.getByText('Fixture destination ' + version, { exact: true }).count(), 0)
        await detail.getByRole('button', { name: '選択肢を再取得' }).click()
      }
    }
    await detail.getByText('起点 Issue を登録しました。').waitFor()
    assert.ok(completed)
    assert.equal(writes.filter(write => write.pathname === base + '/link').length, 1)
    assert.equal(writes.filter(write => write.pathname.endsWith('/reconcile')).length, 0)
    assert.equal(writes.filter(write => write.pathname.endsWith('/' + mode)).length, 3)
    assert.deepEqual(unexpected, [])
    process.stdout.write(`WP-03 intake Fixture: ${mode} at ${width}px, approved versions, revocation, conflict and recovery passed\n`)
  } finally {
    await page.close()
  }
}
