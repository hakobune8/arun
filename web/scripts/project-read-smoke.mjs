import assert from 'node:assert/strict'

export async function checkProjectReadStates(browser, origin, width, provider = 'github') {
  const host = provider === 'gitea' ? 'Gitea' : 'GitHub'
  const id = provider === 'gitea' ? 'gitea-' + 'a'.repeat(32) + '-42' : 'github-42'
  const page = await browser.newPage({ locale: 'ja-JP', viewport: { width, height: 844 } })
  const direct = '#projects/alpha?request=gate-fixture'
  const remoteDirect = '#repositories/' + id + '/1?request=rfc-fixture'
  const prefix = '/api/rdad/projects'
  const until = '2099-01-01T00:00:00Z'
  const proof = { path: 'proof.txt', sha256: 'a'.repeat(64) }
  const image = { path: 'preview.png', sha256: 'd'.repeat(64) }
  const target = { candidateSHA: 'a'.repeat(40), contractVersion: 'v1', contractSHA256: 'b'.repeat(64), manifestSHA256: 'c'.repeat(64), artifacts: [proof, image] }
  const gate = { id: 'gate-fixture', wp: 'WP-01', target, owner: 'owner', state: 'pending', allowedDecisions: ['approve'], expires: until }
  const project = { id: 'alpha', name: 'Fixture Alpha', owner: 'owner', phase: 'Fixture Phase', status: 'decision_required', currentWP: gate.wp,
    completed: 0, total: 1, canStart: false, decisions: [{ wp: gate.wp, requestId: gate.id, expires: until }] }
  const verification = { status: 'Pass', manifest_sha256: target.manifestSHA256, manifest: {
    commit: target.candidateSHA, contract_version: target.contractVersion, contract_sha256: target.contractSHA256, observed_at: '2026-12-04T00:00:00Z',
    outputs: [proof, image], conditions: [{ id: 'proof', path: proof.path, status: 'Pass' }],
  } }
  const overview = { actor: 'owner', role: 'owner', owner: 'owner', planVersion: 'v1', expires: until, revoked: false, operations: ['view', 'decide'],
    budget: {}, gates: [{ wp: gate.wp, judge: gate.owner, trigger: 'awaiting_decision', requestId: gate.id, expires: until }] }
  const phase = { phase: 'Fixture Phase', goal: 'Sensitive phase content', planVersion: 'v1', requests: { [gate.id]: gate },
    work: { [gate.wp]: { id: gate.wp, state: 'awaiting_acceptance', requestId: gate.id, attempts: [{ id: 'run', number: 1, state: 'verified', candidateSHA: target.candidateSHA, verification }] } } }
  const remote = { id, repositoryId: 42, generation: 1, name: 'Fixture Remote', fullName: 'fixture/remote', state: 'active', goals: [],
    rfc: { version: 'fixture', state: 'ready', canDecide: true, decisionDeadline: until, draft: { goal: 'Remote sensitive content', scope: ['fixture'], acceptance: ['fixture'] } } }
  let authenticated = true
  let allowed = true
  let remoteAllowed = true
  let hideAfterSignIn = false
  let returnTo = direct
  let anotherSignIn = false
  const waits = new Map()
  const unexpected = []
  let submissions = 0
  let conflict = false
  let conflicts = 0
  function hold(path) {
    let resolve
    const pending = new Promise(done => { resolve = done })
    waits.set(path, pending)
    return resolve
  }
  page.on('pageerror', error => unexpected.push(error.message))
  await page.route(url => url.origin !== origin, route => { unexpected.push(route.request().url()); return route.abort() })
  await page.route('**/auth/login?*', async route => {
    assert.equal(new URL(route.request().url()).searchParams.get('returnTo'), returnTo)
    authenticated = true
    allowed = !hideAfterSignIn
    if (anotherSignIn) remoteAllowed = !hideAfterSignIn
    await route.fulfill({ status: 302, headers: { location: '/' + returnTo } })
  })
  await page.route('**/api/**', async route => {
    const request = route.request()
    const url = new URL(request.url())
    const path = url.pathname
    if (path === '/api/auth/session') return route.fulfill({ json: { provider, authenticated, rdadProjectsEnabled: true, ...(authenticated && { user: { login: 'owner' } }) } })
    if (request.method() === 'POST' && path === prefix + '/alpha/decide') {
      assert.equal(request.postDataJSON().requestId, gate.id)
      if (conflict) {
        conflicts++
        return route.fulfill({ status: 409, json: { error: 'Fixture decision conflict' } })
      }
      submissions++
      authenticated = false
      return route.fulfill({ status: 401, json: { error: 'session expired' } })
    }
    if (!authenticated) return route.fulfill({ status: 401, json: { error: 'session expired' } })
    const held = waits.get(path)
    if (held) {
      waits.delete(path)
      const response = await held
      if (response) return route.fulfill(response)
    }
    if (path === prefix) return route.fulfill({ json: { projects: allowed ? [project] : [], candidates: [] } })
    if (path === prefix + '/remotes') return route.fulfill({ json: remoteAllowed ? {
      repositories: [{ repositoryId: 42, fullName: remote.fullName, canCreate: false, canLink: false }], projects: [remote],
    } : { repositories: [], projects: [] } })
    if (path.startsWith(prefix + '/alpha/') && !allowed) return route.fulfill({ status: 403, json: { error: 'forbidden' } })
    if (path === prefix + '/alpha/overview') return route.fulfill({ json: overview })
    if (path === prefix + '/alpha/state') return route.fulfill({ json: phase })
    if (path === prefix + '/alpha/artifact') {
      if (url.searchParams.get('digest') === image.sha256) {
        if (url.searchParams.has('view')) return route.fulfill({ contentType: 'image/png', body: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO5bX1sAAAAASUVORK5CYII=', 'base64') })
        return route.fulfill({ json: { digest: image.sha256, format: 'image' } })
      }
      return route.fulfill({ json: { digest: proof.sha256, format: 'text', text: 'Fixture artifact contents' } })
    }
    unexpected.push(path)
    return route.fulfill({ status: 404 })
  })

  const signIn = () => page.getByRole('link', { name: host + ' でサインイン', exact: true })
  const waiting = (name) => page.getByText(name, { exact: true }).first()
  const denial = { status: 403, json: { error: 'forbidden' } }
  const initial = hold(prefix)
  try {
    await page.goto(origin + '/#projects')
    await waiting('読み込み中…').waitFor()
    initial()
    const list = page.getByTestId('project-list')
    const card = list.getByRole('link', { name: project.name, exact: true })
    await card.waitFor()
    const retryList = hold(prefix)
    const listRefresh = list.getByRole('button', { name: '更新', exact: true })
    await listRefresh.click()
    await waiting('再取得中…').waitFor()
    assert.ok(await card.isVisible())
    assert.ok(await listRefresh.evaluate(element => element === document.activeElement))
    retryList({ status: 503, json: { error: 'fixture unavailable' } })
    await list.getByRole('alert').filter({ hasText: 'fixture unavailable' }).waitFor()
    assert.ok(await card.isVisible())
    await listRefresh.click()
    await list.getByRole('alert').filter({ hasText: 'fixture unavailable' }).waitFor({ state: 'hidden' })

    const firstDetail = hold(prefix + '/alpha/state')
    await page.goto(origin + '/' + direct)
    await waiting('読み込み中…').waitFor()
    firstDetail()
    const detail = page.getByTestId('project-detail')
    const answer = detail.getByTestId('rdad-approve')
    await answer.waitFor()
    const retryDetail = hold(prefix + '/alpha/state')
    const detailRefresh = detail.getByTestId('rdad-refresh')
    await detailRefresh.click()
    await waiting('再取得中…').waitFor()
    assert.ok(await detail.getByText(phase.goal, { exact: true }).isVisible())
    assert.ok(await detailRefresh.evaluate(element => element === document.activeElement))
    retryDetail()
    await page.getByText('再取得中…', { exact: true }).first().waitFor({ state: 'hidden' })

    conflict = true
    await answer.click()
    const reviewAgain = detail.getByRole('button', { name: '最新の候補を確認', exact: true })
    await reviewAgain.waitFor()
    assert.ok(await answer.isDisabled())
    assert.equal(conflicts, 1)
    conflict = false
    await reviewAgain.click()
    await detail.locator('[data-testid="rdad-approve"]:enabled').waitFor()
    assert.equal(conflicts, 1)
    assert.equal(submissions, 0, 'reviewing again must not submit a decision')

    const artifact = detail.getByTestId('rdad-request').getByTestId('rdad-artifact-preview').filter({ hasText: proof.path }).locator('..')
    const firstArtifact = hold(prefix + '/alpha/artifact')
    await artifact.getByTestId('rdad-artifact-preview').click()
    await artifact.getByText('読み込み中…', { exact: true }).waitFor()
    firstArtifact()
    const content = artifact.getByTestId('rdad-artifact-text')
    await content.waitFor()
    const retryArtifact = hold(prefix + '/alpha/artifact')
    const artifactRefresh = artifact.getByRole('button', { name: '成果物を再取得' })
    await artifactRefresh.click()
    await artifact.getByText('再取得中…', { exact: true }).waitFor()
    assert.ok(await content.isVisible())
    assert.ok(await artifactRefresh.evaluate(element => element === document.activeElement))
    retryArtifact(denial)
    await artifact.getByRole('alert').getByText('この内容を閲覧する権限がありません。').waitFor()
    await content.waitFor({ state: 'detached' })
    assert.ok(await answer.isDisabled(), 'an unavailable review artifact must block judgment')
    const artifactSummary = artifact.getByTestId('rdad-artifact-preview')
    await artifactSummary.click()
    await artifactSummary.click()
    await content.waitFor()
    await detail.locator('[data-testid="rdad-approve"]:enabled').waitFor()

    const reviewRefresh = hold(prefix + '/alpha/artifact')
    await detailRefresh.click()
    await artifact.getByText('再取得中…', { exact: true }).waitFor()
    assert.ok(await content.isVisible(), 'keep the last usable content while revalidating')
    reviewRefresh(denial)
    await content.waitFor({ state: 'detached' })
    assert.ok(await answer.isDisabled())
    await artifactSummary.click()
    await artifactSummary.click()
    await content.waitFor()
    await detail.locator('[data-testid="rdad-approve"]:enabled').waitFor()

    const imagePreview = detail.getByTestId('rdad-request').getByTestId('rdad-artifact-preview').filter({ hasText: image.path }).locator('..')
    await detail.getByTestId('rdad-request').getByTestId('rdad-artifact-preview').filter({ hasText: image.path }).click()
    await detail.getByTestId('rdad-artifact-image').waitFor()
    assert.ok((await detail.getByTestId('rdad-artifact-image').getAttribute('src')).startsWith('blob:'))
    const imageDenied = hold(prefix + '/alpha/artifact')
    await imagePreview.getByRole('button', { name: '成果物を再取得' }).click()
    imageDenied(denial)
    await detail.getByTestId('rdad-artifact-image').waitFor({ state: 'detached' })
    assert.equal(await detail.getByRole('link', { name: '画像を原寸で開く' }).count(), 0)
    assert.ok(await answer.isDisabled())
    await imagePreview.getByTestId('rdad-artifact-preview').click()
    await imagePreview.getByTestId('rdad-artifact-preview').click()
    await imagePreview.getByTestId('rdad-artifact-image').waitFor()
    await detail.locator('[data-testid="rdad-approve"]:enabled').waitFor()

    await answer.click()
    await signIn().waitFor()
    await detail.waitFor({ state: 'detached' })
    await signIn().click()
    await page.waitForURL(origin + '/' + direct)
    await answer.waitFor()
    assert.ok(await answer.isEnabled())
    assert.equal(submissions, 1, 'reauthentication must not replay a decision')

    // A background refresh can replace the reviewed target without changing the route.
    await detail.getByTestId('rdad-reason').fill('Previous candidate only')
    target.candidateSHA = 'e'.repeat(40)
    verification.manifest.commit = target.candidateSHA
    phase.work[gate.wp].attempts[0].candidateSHA = target.candidateSHA
    await detailRefresh.click()
    await detail.getByRole('button', { name: '最新の候補を確認' }).click()
    await answer.waitFor()
    assert.equal(await detail.getByTestId('rdad-reason').inputValue(), '')

    const deniedDetail = hold(prefix + '/alpha/state')
    await detailRefresh.click()
    deniedDetail(denial)
    await page.getByRole('alert').getByText('このプロジェクトは閲覧できません。').waitFor()
    await detail.waitFor({ state: 'detached' })
    await page.getByTestId('projects-back').waitFor()

    authenticated = false
    hideAfterSignIn = true
    await page.goto(origin + '/?scene=denied' + direct)
    await signIn().click()
    await page.waitForURL(origin + '/' + direct)
    await page.getByTestId('projects-back').waitFor()
    assert.equal(await detail.count(), 0)
    assert.equal(submissions, 1)

    anotherSignIn = true
    returnTo = remoteDirect
    authenticated = false
    hideAfterSignIn = false
    await page.goto(origin + '/?scene=remote' + remoteDirect)
    await signIn().click()
    await page.waitForURL(origin + '/' + remoteDirect)
    const remoteDetail = page.getByTestId('remote-project-detail')
    await remoteDetail.getByText('Remote sensitive content', { exact: true }).waitFor()
    const remoteDelay = hold(prefix + '/remotes')
    const refreshRemote = remoteDetail.getByRole('button', { name: '更新', exact: true })
    await refreshRemote.click()
    await waiting('再取得中…').waitFor()
    assert.ok(await remoteDetail.getByText('Remote sensitive content', { exact: true }).isVisible())
    remoteDelay(denial)
    await remoteDetail.waitFor({ state: 'detached' })
    await page.getByRole('link', { name: 'プロジェクト一覧に戻る' }).click()
    await card.waitFor()
    const deniedList = hold(prefix)
    await listRefresh.click()
    deniedList(denial)
    await card.waitFor({ state: 'detached' })
    await page.getByRole('alert').getByText('この内容を閲覧する権限がありません。').waitFor()
    assert.deepEqual(unexpected, [])
    process.stdout.write('WP-03 read Fixture: loading, refresh, revocation and signed-route reauthentication UI passed at ' + width + 'px\n')
  } finally {
    await page.close()
  }
}
