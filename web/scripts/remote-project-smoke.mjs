// Exercise the browser against a loopback-only API fixture. Count actual outbound write attempts.
import assert from 'node:assert/strict'

export async function checkRemoteProjects(browser, origin, width) {
  const page = await browser.newPage({locale: 'ja-JP', viewport: {width, height: width === 390 ? 844 : 1000}})
  const repositories = [
    {repositoryId: 42, fullName: 'sample/alpha', canCreate: true, canLink: true},
    {repositoryId: 51, fullName: 'sample/beta', canCreate: false, canLink: true},
  ]
  const projectName = 'お知らせポータル'
  const projects = []
  const writes = []
  const starts = []
  const unexpected = []
  const clientErrors = []
  let showRepositories
  const initialRepositoryLoad = new Promise(resolve => { showRepositories = resolve })
  let alphaReadable = true
  let loseResponse = true
  let loseLinkResponse = false
  const linkOperations = new Map()
  let dropBeforeServer = false
  let unsentId = ''
  page.on('pageerror', err => clientErrors.push(err.message))
  page.on('request', request => {
    const path = new URL(request.url()).pathname
    if (request.method()==='POST' && path.startsWith('/api/rdad/projects/') && path.endsWith('/start')) starts.push(path)
  })
  const expires = '2099-01-01T00:00:00Z'
  const target = {candidateSHA:'a'.repeat(40), contractVersion:'v1', contractSHA256:'b'.repeat(64), manifestSHA256:'c'.repeat(64), artifacts:[]}
  const gate = {id:'review', wp:'WP-01', owner:'owner', state:'pending', allowedDecisions:['approve'], expires, target}
  const verifiedFile = 'review/notification-settings.txt'
  const verification = {status:'Pass', manifest_sha256:target.manifestSHA256, manifest:{commit:target.candidateSHA,
    contract_sha256:target.contractSHA256, contract_version:target.contractVersion, observed_at:'2026-11-30T10:00:00Z',
      outputs:[{path:verifiedFile,sha256:'d'.repeat(64)}],
      conditions:[{id:'notifications',path:verifiedFile,status:'Pass'}, {id:'settings',path:verifiedFile,status:'Pass'}]}}
  function ticket(p, number, title, body) {
    return {id: p.repositoryId * 10 + number, repositoryId:p.repositoryId, number, url:'https://github.com/' + p.fullName + '/issues/' + number,
      title, body, updatedAt:'2026-11-30T10:00:00Z', snapshotSHA256:'a'.repeat(64)}
  }
  await page.route(url => url.origin !== origin, route => { unexpected.push(route.request().url()); return route.abort() })
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    const method = route.request().method()
    if (path === '/api/auth/session') return route.fulfill({json:{authenticated:true,rdadProjectsEnabled:true,user:{login:'owner'}}})
    if (path === '/api/rdad/projects') return route.fulfill({json:{candidates:[],projects:[{id:'legacy',name:projectName,owner:'owner',phase:'Beta',
      status:'decision_required',decisions:[{wp:gate.wp,requestId:gate.id,expires}],completed:1,total:3,currentWP:'WP-01',canStart:false,
      work:[{id:'WP-00',status:'complete'},{id:'WP-01',status:'decision_required'},{id:'WP-02',status:'pending'}]}]}})
    if (method === 'GET' && path === '/api/rdad/projects/legacy/overview') return route.fulfill({json:{
      actor:'owner', owner:'owner', role:'owner', planVersion:'v1', expires, operations:['view','decide'], budget:{},
      gates:[{wp:gate.wp, judge:gate.owner, trigger:'awaiting_decision', requestId:gate.id, expires}]}})
    if (method === 'GET' && path === '/api/rdad/projects/legacy/state') return route.fulfill({json:{
      phase:'Beta', planVersion:'v1', requests:{[gate.id]:gate}, work:{[gate.wp]:{id:gate.wp, state:'awaiting_acceptance',
        requestId:gate.id, attempts:[{id:'run-1', number:1, state:'verified', candidateSHA:target.candidateSHA, verification}]}}}})
    const base = '/api/rdad/projects/remotes'
    if (method === 'GET' && path === base) {
      await initialRepositoryLoad
      return route.fulfill({json:{repositories:repositories.filter(r=>alphaReadable || r.repositoryId!==42),projects}})
    }
    if (method !== 'POST' || !path.startsWith(base + '/')) {unexpected.push(path);return route.fulfill({status:404,json:{error:'unexpected'}})}
    const payload=route.request().postDataJSON()
    const op=path.slice(base.length+1)
    if (op.endsWith('/create') && dropBeforeServer) {
      dropBeforeServer=false;unsentId=payload.operationId
      // Another tab reached the server while this tab's create never arrived.
      projects[0].pending={operationId:'other-tab',title:'別のタブからの起票'}
      return route.abort('connectionreset')
    }
    writes.push({op,...payload})
    assert.match(payload.operationId,/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/)
    if (op==='link') {
      if (linkOperations.has(payload.operationId)) return route.fulfill({json:linkOperations.get(payload.operationId)})
      const r=repositories.find(r=>r.repositoryId===payload.repositoryId)
      const generations=projects.filter(p=>p.repositoryId===r.repositoryId)
      assert.ok(generations.every(p=>p.state==='unlinked'))
      assert.equal(payload.generation,Math.max(0,...generations.map(p=>p.generation)))
      projects.push({id:'p'+r.repositoryId, name:payload.name || r.fullName, fullName:r.fullName, repositoryId:r.repositoryId,
        generation:payload.generation+1,state:'active',goals:[],legacyProjectId:payload.legacyProjectId})
      const result={id:'p'+r.repositoryId, generation:payload.generation+1, state:'active'}
      linkOperations.set(payload.operationId,result)
      if (loseLinkResponse) {loseLinkResponse=false; return route.abort('connectionreset')}
      return route.fulfill({json:result})
    } else {
      const p=projects.find(p => p.id===(op==='unlink'?payload.projectId:op.split('/')[0]) && p.generation===payload.generation)
      assert.ok(p)
      assert.equal(p.state,'active')
      if (op==='unlink') {
        if (p.holdReason || p.pending) return route.fulfill({status:409,json:{error:p.holdReason || '先に照合してください。'}})
        p.state='unlinked'
      }
      else if (op.endsWith('/create')) {
        assert.equal(p.repositoryId,42)
        if (p.generation===2) {
          assert.equal(payload.title,'次の作業を始める')
          assert.equal(payload.body,'起点 Issue の本文。')
          const issue=ticket(p,10,payload.title,payload.body)
          if (width===390) {
            p.goals.push({operationId:payload.operationId,issue})
            return route.fulfill({json:{operationId:payload.operationId,issue}})
          }
          p.pending={operationId:payload.operationId,title:payload.title}
          return route.abort('connectionreset')
        }
        assert.equal(payload.title,'公開するタイトル')
        assert.equal(payload.body,'確認した本文。')
        p.pending={operationId:payload.operationId,title:payload.title}
        if (loseResponse) {loseResponse=false; return route.abort('connectionreset')}
      } else if (op.endsWith('/reconcile')) {
        if (payload.operationId===unsentId || !p.pending) return route.fulfill({json:{status:'not_submitted',operationId:payload.operationId}})
        assert.equal(payload.operationId,p.pending.operationId)
        p.goals.push({operationId:payload.operationId,issue:ticket(p,p.generation===2?10:payload.operationId==='other-tab'?9:8,p.pending.title,'確認した本文。\n\n<!-- arun:issue-operation='+payload.operationId+' -->')})
        delete p.pending
      } else if (op.endsWith('/read')) {
        if (payload.issue!=='7' && payload.issue!=='https://github.com/'+p.fullName+'/issues/7') return route.fulfill({status:400,json:{error:'紐付け先と異なるリポジトリです。'}})
        const issue=ticket(p,7,p.repositoryId===42?'通知設定を見直す':'在庫表を更新する','取得時の本文。')
        if (!p.goals.some(g=>g.operationId===payload.operationId)) p.goals.push({operationId:payload.operationId,issue})
        return route.fulfill({json:{operationId:payload.operationId,issue}})
      } else unexpected.push(op)
    }
    return route.fulfill({json:{ok:true}})
  })
  const button = name => page.getByRole('button',{name,exact:true})
  const detail = page.getByTestId('remote-project-detail')
  const localCard = page.locator('article[data-testid="project-card"][data-project-id="legacy"]')
  const overview = page.getByTestId('project-list')
  const repoLink = (region, name, generation) => region.getByRole('link',{name,exact:true}).and(page.locator('[href$="/'+generation+'"]'))
  async function layout() {assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1),'horizontal overflow at '+width)}
  async function open(name, generation, region=overview) {
    await repoLink(region,name,generation).click()
    await detail.getByRole('heading',{name,exact:true}).waitFor()
  }
  const createProject = page.getByTestId('new-project-menu')
  const dialog = page.getByRole('dialog',{name:'新規プロジェクト',exact:true})
  const nameField = dialog.getByRole('textbox',{name:'プロジェクト名（任意）'})
  const repositoryPicker = dialog.getByRole('combobox',{name:'GitHub リポジトリ',exact:true})
  const betaName = '在庫レポート'
  async function link(repo, {legacy=false, name='', retry=false, newIssue=false} = {}) {
    const before=writes.length
    await createProject.click()
    await repositoryPicker.selectOption(String(repo.repositoryId))
    if (legacy) {
      await dialog.getByText('既存プロジェクトに紐付ける',{exact:true}).click()
      await dialog.getByRole('combobox',{name:'既存プロジェクト',exact:true}).selectOption('legacy')
      await dialog.getByText('「' + projectName + '」に ' + repo.fullName + ' を紐付けます。履歴は残ります。',{exact:true}).waitFor()
    } else {
      if (name) await nameField.fill('  ' + name + '  ')
      const createIssue = dialog.getByRole('radio',{name:'新規作成',exact:true})
      if (newIssue) {
        await createIssue.check()
        await dialog.getByLabel('タイトル').fill('次の作業を始める')
        await dialog.getByLabel('本文').fill('起点 Issue の本文。')
        await dialog.getByRole('button',{name:'起票内容を確認',exact:true}).click()
        await dialog.getByText('起点 Issue の作成内容を確認',{exact:true}).waitFor()
        await dialog.getByText('起点 Issue の本文。',{exact:true}).waitFor()
        await page.screenshot({path:`../tmp/wp03-project-create-issue-${width}.png`})
      } else {
        assert.ok(await createIssue.isDisabled())
        assert.ok(await dialog.getByRole('button',{name:'作成',exact:true}).isDisabled())
        const issueField = dialog.getByLabel('Issue 番号または URL')
        await issueField.fill('https://github.com/sample/alpha/issues/7')
        const refocus = page.waitForResponse(response => response.url().endsWith('/api/rdad/projects/remotes'))
        await page.evaluate(() => window.dispatchEvent(new Event('focus')))
        await refocus
        assert.equal(await issueField.inputValue(),'https://github.com/sample/alpha/issues/7')
        await page.screenshot({path:`../tmp/wp03-project-select-issue-${width}.png`})
      }
    }
    assert.equal(writes.length,before)
    const nextGeneration = Math.max(0,...projects.filter(p=>p.repositoryId===repo.repositoryId).map(p=>p.generation))+1
    const submit = dialog.getByRole('button',{name:legacy?'紐付ける':newIssue?'GitHub に起票して作成':'作成',exact:true})
    await submit.click()
    if (retry) {
      await dialog.getByRole('alert').waitFor()
      assert.equal(await nameField.inputValue(),'  ' + name + '  ')
      assert.equal(writes.slice(before).filter(w=>w.op.endsWith('/read')).length,0)
      await submit.click()
    }
    if (!legacy && !newIssue) {
      await dialog.getByRole('alert').filter({hasText:'紐付け先と異なるリポジトリ'}).waitFor()
      await dialog.getByLabel('Issue 番号または URL').fill('https://github.com/'+repo.fullName+'/issues/7')
      const sourceSaved = page.waitForResponse(response => response.url().endsWith('/issues/read') && response.ok())
      await submit.click()
      await sourceSaved
      assert.equal(writes.slice(before).filter(w=>w.op.endsWith('/read')).length,2)
    }
    if (newIssue && width===1440) {
      await dialog.getByText(/起票結果はプロジェクト詳細で照合/).waitFor()
      assert.equal(writes.slice(before).filter(w=>w.op.endsWith('/create')).length,1)
      await dialog.getByRole('link',{name:'プロジェクトを開く',exact:true}).click()
      await detail.getByRole('button',{name:'起票結果を照合',exact:true}).click()
      await detail.getByText('#10 次の作業を始める',{exact:true}).waitFor()
      await back()
    }
    await dialog.waitFor({state:'hidden'})
    await repoLink(legacy ? localCard : overview, name || repo.fullName, nextGeneration).waitFor()
    if (!newIssue || width===390) assert.equal(await createProject.evaluate(trigger => trigger === document.activeElement),true)
    const attempts=writes.slice(before).filter(w=>w.op==='link')
    assert.equal(attempts.length,retry?2:1)
    if (retry) assert.deepEqual(attempts[0],attempts[1])
    if (newIssue) assert.equal(writes.slice(before).filter(w=>w.op.endsWith('/create')).length,1)
  }
  const activeProjects = overview.getByTestId('active-projects')
  const hiddenProjects = overview.getByTestId('hidden-projects')
  const history = overview.getByTestId('project-registration-history')
  async function back() {
    await page.getByRole('link',{name:'プロジェクト一覧に戻る',exact:true}).click()
    await createProject.waitFor()
  }
  async function openHistory() {
    await history.locator('summary').click()
  }
  try {
    await page.goto(origin)
    await page.getByRole('heading',{level:1,name:'プロジェクト一覧',exact:true}).waitFor()
    await localCard.getByRole('link',{name:projectName,exact:true}).waitFor()
    const steps = localCard.getByRole('region',{name:'工程の進捗'})
    assert.deepEqual(await steps.getByRole('listitem').allTextContents(), ['WP-00完了','WP-01判断待ち','WP-02着手待ち'])
    assert.equal(await steps.locator('[aria-current="step"]').textContent(),'WP-01判断待ち')
    assert.equal(await steps.getByText('完了 1 / 3',{exact:true}).isVisible(),true)
    const firstDecision = localCard.getByTestId('project-decision')
    await firstDecision.focus()
    showRepositories()
    await createProject.waitFor()
    assert.equal(await dialog.isVisible(), false)
    const createEntry = await createProject.boundingBox()
    assert.ok(await firstDecision.evaluate(link => link === document.activeElement), 'repository load moved focus away from the decision')
    assert.equal(await page.getByTestId('my-decision-count').innerText(),'1')
    const waiting=await page.getByTestId('my-decision-count').boundingBox()
    const firstCard=await localCard.boundingBox()
    assert.ok(waiting.y<createEntry.y && createEntry.y<firstCard.y)
    await createProject.press('Enter')
    await dialog.waitFor()
    assert.equal(await repositoryPicker.inputValue(),'')
    assert.equal(await nameField.evaluate(field => field === document.activeElement),true)
    assert.ok(await dialog.getByRole('button',{name:'作成',exact:true}).isDisabled())
    await page.keyboard.press('Escape')
    await dialog.waitFor({state:'hidden'})
    assert.equal(await createProject.evaluate(trigger => trigger === document.activeElement),true)
    await layout()
    await link(repositories[0],{legacy:true})
    assert.equal(writes.at(-1).legacyProjectId,'legacy')
    await open('sample/alpha',1,localCard)
    await detail.getByRole('heading',{name:'起点 Issue',exact:true}).waitFor()
    await detail.getByText(/Phase Tracking Issue は進捗を記録/).waitFor()
    assert.ok(await detail.getByRole('radio',{name:'既存 Issue を指定'}).isChecked())
    await page.screenshot({path:`../tmp/wp03-source-issue-${width}.png`,fullPage:true})
    await page.getByRole('radio',{name:'新規作成'}).check()
    await page.screenshot({path:`../tmp/wp03-create-source-issue-${width}.png`,fullPage:true})
    await page.getByLabel('タイトル').fill('公開するタイトル')
    await page.getByLabel('本文').fill('確認した本文。')
    await button('起票内容を確認').click()
    await detail.getByRole('heading',{name:'起票内容の確認'}).waitFor()
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,0)
    await layout()
    await page.screenshot({path:`../tmp/wp02-issue-review-${width}.png`,fullPage:true})
    await button('GitHub に起票').click()
    await button('起票結果を照合').waitFor()
    await back()
    await localCard.getByText('起票結果未確認', {exact:true}).waitFor()
    await localCard.getByText('公開するタイトル', {exact:true}).waitFor()
    await open('sample/alpha',1,localCard)
    await page.reload()
    await button('起票結果を照合').click()
    await detail.getByText('確認した本文。',{exact:true}).waitFor()
    assert.equal(await detail.getByText(/<!-- arun:issue-operation/).count(),0)
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,1)
    dropBeforeServer=true
    await page.getByRole('radio',{name:'新規作成'}).check()
    await page.getByLabel('タイトル').fill('届く前に切れた起票')
    await button('起票内容を確認').click()
    await button('GitHub に起票').click()
    await detail.getByRole('heading',{name:'起票結果未確認'}).waitFor()
    await detail.getByText('別のタブからの起票',{exact:true}).waitFor()
    await button('起票結果を照合').click()
    await detail.getByText('#9 別のタブからの起票',{exact:true}).waitFor()
    await button('起票結果を照合').click()
    await detail.getByText(/GitHub への送信はありませんでした/).waitFor()
    assert.equal(await button('起票結果を照合').count(),0)
    assert.equal(await button('GitHub に起票').count(),0)
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,1)
    await page.getByRole('radio',{name:'既存 Issue を指定'}).check()
    await page.getByLabel('Issue 番号または URL').fill('https://github.com/sample/beta/issues/7')
    await button('起点 Issue に登録').click()
    await page.getByRole('alert').filter({hasText:'紐付け先と異なるリポジトリ'}).waitFor()
    await page.getByLabel('Issue 番号または URL').fill('7')
    await button('起点 Issue に登録').click()
    await detail.getByText('#7 通知設定を見直す',{exact:true}).waitFor()
    await back()
    loseLinkResponse=true
    await link(repositories[1],{name:betaName,retry:true})
    await open(betaName,1)
    assert.equal(await detail.getByText('sample/beta',{exact:true}).filter({visible:true}).isVisible(),true)
    assert.ok(await page.getByRole('radio',{name:'新規作成'}).isDisabled())
    await detail.getByText('取得時の本文。',{exact:true}).waitFor()
    await detail.getByText('Phase の計画は未設定です。',{exact:true}).waitFor()
    await detail.getByRole('heading', { name: '登録済みの起点 Issue', exact: true }).waitFor()
    assert.equal(await detail.getByRole('link',{name:'sample/beta#7'}).getAttribute('href'),'https://github.com/sample/beta/issues/7')
    assert.equal(await detail.getByRole('link',{name:'sample/beta#8'}).count(),0)
    await page.screenshot({path:`../tmp/wp03-source-issue-state-${width}.png`,fullPage:true})
    await back()
    const beta = overview.getByRole('article').filter({has:repoLink(page,betaName,1)})
    const decision = localCard.getByRole('link',{name:'成果物を確認 (WP-01)',exact:true})
    const projectLink = localCard.getByRole('link',{name:projectName,exact:true})
    await projectLink.waitFor()
    await repoLink(localCard,'sample/alpha',1).waitFor()
    await decision.waitFor()
    await localCard.getByText('#7 通知設定を見直す',{exact:true}).waitFor()
    await beta.getByText('#7 在庫表を更新する',{exact:true}).waitFor()
    await localCard.getByText('あなたの判断待ち',{exact:true}).waitFor()
    await beta.getByText('未着手',{exact:true}).waitFor()
    assert.doesNotMatch(await beta.innerText(), /進行中|停止|判断待ち|起点 Issue 登録済み/)
    assert.deepEqual(starts,[])
    assert.equal(await repoLink(overview,'sample/alpha',1).count(),1)
    const cards = overview.getByRole('article')
    assert.equal(await cards.count(),2)
    assert.deepEqual(await beta.getByRole('heading').allInnerTexts(),[betaName])
    for (const card of [localCard,beta]) {
      assert.doesNotMatch(await card.innerText(),/→/)
      assert.equal(await card.locator('svg.lucide-arrow-right').count(),0)
    }
    assert.ok(await cards.evaluateAll(([alpha,beta]) =>
      alpha.parentElement === beta.parentElement && getComputedStyle(alpha.parentElement).display === 'grid'
    ),'both active project cards must share the same grid')
    assert.equal(await localCard.getByText(/在庫表を更新する/).count(),0)
    assert.equal(await beta.getByText(/通知設定を見直す/).count(),0)
    await layout()
    await page.screenshot({path:`../tmp/wp02-active-issue-titles-${width}.png`,fullPage:true})
    await projectLink.click()
    await page.getByTestId('project-detail').getByRole('heading',{name:projectName,exact:true}).waitFor()
    assert.equal(new URL(page.url()).hash,'#projects/legacy')
    await back()
    await decision.click()
    await page.getByTestId('rdad-request').getByText(projectName,{exact:true}).waitFor()
    await page.getByTestId('rdad-request').getByText('WP-01',{exact:true}).waitFor()
    await page.getByTestId('rdad-request').getByText('検証の詳細',{exact:true}).click()
    const verificationPanel = page.getByTestId('rdad-current-verification')
    const verifiedFiles = verificationPanel.getByTestId('rdad-verified-outputs')
    assert.equal(await verifiedFiles.getByText(verifiedFile,{exact:true}).count(),1)
    assert.equal(await verifiedFiles.getByText('Pass',{exact:true}).count(),2)
    assert.equal(await verificationPanel.getByText(target.candidateSHA.slice(0,7),{exact:true}).count(),1)
    assert.equal(await verificationPanel.getByText(target.candidateSHA,{exact:true}).count(),0)
    assert.doesNotMatch(await page.getByTestId('rdad-request').innerText(),/SHA-256|[a-f0-9]{64}/i)
    assert.ok(await page.getByTestId('rdad-request').getByRole('button',{name:'承認',exact:true}).isEnabled())
    assert.equal(new URL(page.url()).hash,'#projects/legacy?request=review')
    await back()

    const writesBeforeHide = writes.length
    await localCard.getByTestId('project-open').click()
    await page.getByRole('button',{name:'一覧から非表示',exact:true}).click()
    await hiddenProjects.locator('summary').getByText('自分の判断待ち 1件').waitFor()
    assert.equal(await activeProjects.getByText(projectName,{exact:true}).count(),0)
    assert.equal(await page.getByTestId('my-decision-count').innerText(),'1')
    await page.reload()
    await hiddenProjects.locator('summary').click()
    await hiddenProjects.getByTestId('project-decision').waitFor()
    await page.screenshot({path:`../tmp/wp03-hidden-projects-${width}.png`,fullPage:true})
    await hiddenProjects.getByRole('button',{name:'一覧に戻す',exact:true}).click()
    await activeProjects.getByTestId('project-decision').waitFor()
    await open(betaName,1)
    await detail.getByRole('button',{name:'一覧から非表示',exact:true}).click()
    await hiddenProjects.locator('summary').click()
    assert.equal(await activeProjects.getByText(betaName,{exact:true}).count(),0)
    await hiddenProjects.getByRole('link',{name:betaName,exact:true}).waitFor()
    await hiddenProjects.getByRole('button',{name:'一覧に戻す',exact:true}).click()
    await activeProjects.getByRole('link',{name:betaName,exact:true}).waitFor()
    assert.equal(writes.length,writesBeforeHide)

    alphaReadable=false
    await button('更新').click()
    await repoLink(overview,'sample/alpha',1).waitFor()
    await repoLink(localCard,'sample/alpha',1).waitFor({state:'detached'})
    assert.equal(await page.getByText(/通知設定を見直す/).count(),0)
    await beta.getByText('#7 在庫表を更新する',{exact:true}).waitFor()
    await open('sample/alpha',1)
    await detail.getByText(/GitHub の読取権限を運用担当者に確認/).waitFor()
    assert.equal(await detail.getByText(/確認した本文|取得時の本文|通知設定を見直す/).count(),0)

    alphaReadable=true
    await back()
    await open('sample/alpha',1,localCard)
    projects[0].holdReason='WP-01 の判断待ち。オーナーが成果物を確認してください。'
    await page.reload()
    await detail.getByText(/解除を保留.*WP-01/).waitFor()
    assert.equal(await button('解除を確定').count(),0)
    assert.equal(await button('紐付けを解除').count(),0)
    await page.screenshot({path:`../tmp/wp03-unlink-hold-${width}.png`,fullPage:true})
    delete projects[0].holdReason
    await button('状態を再確認').click()
    await detail.getByText('解除可能',{exact:true}).waitFor()
    await page.screenshot({path:`../tmp/wp03-unlink-ready-${width}.png`,fullPage:true})
    const unlink = button('紐付けを解除')
    const confirm = page.getByRole('dialog',{name:'紐付けを解除しますか？',exact:true})
    assert.match(await unlink.getAttribute('class'),/text-red-os/)
    const priorUnlinks = writes.filter(w=>w.op==='unlink').length
    await unlink.click()
    assert.equal(await confirm.getByRole('button',{name:'キャンセル',exact:true}).evaluate(cancel => cancel===document.activeElement),true)
    await confirm.getByText(/この登録での作業は終了します/).waitFor()
    await page.screenshot({path:`../tmp/wp03-unlink-project-${width}.png`})
    await confirm.getByRole('button',{name:'キャンセル',exact:true}).click()
    assert.equal(writes.filter(w=>w.op==='unlink').length,priorUnlinks)
    await unlink.click()
    projects[0].holdReason='WP-01 の実行結果を照合してください。'
    await confirm.getByRole('button',{name:'解除を確定',exact:true}).click()
    await confirm.getByRole('alert').filter({hasText:'実行結果を照合'}).waitFor()
    assert.equal(projects[0].state,'active')
    await confirm.getByRole('button',{name:'キャンセル',exact:true}).click()
    delete projects[0].holdReason
    await page.reload()
    await unlink.click()
    await confirm.getByRole('button',{name:'解除を確定',exact:true}).click()
    await detail.getByText(/解除済み/).waitFor()
    assert.equal(await button('起点 Issue に登録').count(),0)
    await back()
    await history.locator('summary').waitFor()
    assert.equal(await repoLink(activeProjects,'sample/alpha',1).count(),0)
    assert.equal(await localCard.count(),0)
    await openHistory()
    await repoLink(history,'sample/alpha',1).waitFor()
    await repoLink(localCard,'sample/alpha',1).waitFor({state:'detached'})
    assert.equal(await localCard.getByText(/通知設定を見直す/).count(),0)
    await link(repositories[0],{newIssue:true})
    await history.locator('summary').waitFor()
    if (!(await history.getByRole('link',{name:'sample/alpha',exact:true}).isVisible())) await openHistory()
    const oldAlpha = history.getByRole('article').filter({has:repoLink(page,'sample/alpha',1)})
    const newAlpha = overview.getByRole('article').filter({has:repoLink(page,'sample/alpha',2)})
    assert.equal(await repoLink(localCard,'sample/alpha',2).count(),0)
    assert.equal(await oldAlpha.count(),1)
    assert.ok(await beta.or(newAlpha).evaluateAll(([first,second]) => first.parentElement === second.parentElement),
      'both active repositories belong in the current project grid')
    assert.ok(await newAlpha.or(oldAlpha).evaluateAll(([first,second]) => first.parentElement !== second.parentElement),
      'the unlinked generation belongs in history')
    await open('sample/alpha',2)
    await detail.getByText('紐付け世代 2',{exact:true}).waitFor()
    await detail.getByText('#10 次の作業を始める',{exact:true}).waitFor()
    assert.equal(await detail.getByRole('heading',{name:'登録済みの起点 Issue',exact:true}).count(),1)
    assert.equal(await detail.getByText(/通知設定を見直す|取得時の本文/).count(),0)
    await back()
    await page.screenshot({path:`../tmp/wp02-repositories-${width}.png`,fullPage:true})
    await openHistory()
    await open('sample/alpha',1,history)
    await detail.getByText('#8 公開するタイトル',{exact:true}).waitFor()
    await detail.getByText('#7 通知設定を見直す',{exact:true}).waitFor()
    await detail.getByText('#7 通知設定を見直す',{exact:true}).click()
    await detail.getByText(/Issue 更新/).filter({visible:true}).waitFor()
    assert.doesNotMatch(await detail.innerText(),/SHA-256|[a-f0-9]{64}/i)
    await layout()
    assert.equal(projects.find(p=>p.repositoryId===51).goals.length,1)
    alphaReadable=false
    await page.reload()
    await detail.getByText(/GitHub の読取権限を運用担当者に確認/).waitFor()
    assert.equal(await detail.getByText('#8 公開するタイトル',{exact:true}).count(),0)
    await back()
    assert.equal(await page.getByText(/通知設定を見直す/).count(),0)
    await beta.getByText('#7 在庫表を更新する',{exact:true}).waitFor()
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,2)
    assert.deepEqual(unexpected,[])
    assert.deepEqual(clientErrors,[])
  } finally { showRepositories(); await page.close() }
}

export async function checkPlanningRefresh(browser, origin) {
  const page = await browser.newPage({locale: 'ja-JP', viewport: {width: 390, height: 844}})
  const start = new Date('2026-12-03T00:00:01Z')
  const expires = new Date(start.getTime() + 10000).toISOString()
  const endpoint = '/api/rdad/projects/remotes'
  const repository = {repositoryId: 42, fullName: 'sample/alpha', canCreate: false, canLink: false}
  const project = {id: 'github-42', generation: 1, repositoryId: 42, name: '承認テスト', fullName: repository.fullName, state: 'active', goals: []}
  let planning = {state: 'awaiting_contract', refreshAfterMs: 10000, contract: {kind: 'contract', requestId: 'contract-one', version: 'v1', expires, canDecide: true}}
  let reads = 0

  try {
    await page.clock.install({time: new Date(start.getTime() - 1000)})
    await page.clock.pauseAt(start)
    await page.route('**/api/**', route => {
      switch (new URL(route.request().url()).pathname) {
        case '/api/auth/session':
          return route.fulfill({json: {authenticated: true, rdadProjectsEnabled: true, user: {login: 'owner'}}})
        case '/api/rdad/projects':
          return route.fulfill({json: {projects: [], candidates: []}})
        case endpoint: {
          reads++
          const {refreshAfterMs, ...view} = planning ?? {}
          return route.fulfill({json: {repositories: [repository],
            projects: [{...project, planning: planning && view}], planningRefreshAfterMs: refreshAfterMs}})
        }
        default:
          return route.fulfill({status: 404, json: {}})
      }
    })
    await page.goto(origin)
    await page.getByText('設計の判断待ち', {exact: true}).waitFor()
    const initialReads = reads
    await page.clock.runFor(6000)
    assert.equal(reads, initialReads, 'the pending decision must not poll')

    function nextRead() {
      return page.waitForResponse(response => response.url().endsWith(endpoint) && response.ok())
    }
    async function focus() {
      const refreshed = nextRead()
      await page.evaluate(() => window.dispatchEvent(new Event('focus')))
      await refreshed
    }
    planning = {...planning, refreshAfterMs: 4000}
    await focus()
    assert.equal(reads, initialReads + 1, 'a focused project list should refresh')
    planning = {state: 'expired_contract', contract: {...planning.contract, canDecide: false}}
    const deadlineRead = nextRead()
    await page.clock.runFor(4100)
    await deadlineRead
    await page.getByText('設計の判断期限切れ', {exact: true}).waitFor()
    const expiredReads = reads
    await page.clock.runFor(6000)
    assert.equal(reads, expiredReads, 'an expired decision must not poll')

    // The delegation ends before the date shown on the underlying Gate.
    const laterGateExpiry = new Date(start.getTime() + 60000).toISOString()
    planning = {state: 'awaiting_contract', refreshAfterMs: 5000, contract: {
      ...planning.contract, expires: laterGateExpiry, canDecide: true,
      draft: {title: '委任された設計案', evidence: {}},
    }}
    await focus()
    await page.getByRole('link', {name: '設計案を確認'}).click()
    const draft = page.getByRole('heading', {name: '委任された設計案'})
    const approve = page.getByRole('button', {name: '承認', exact: true})
    await draft.waitFor()
    await approve.waitFor()
    const delegatedReads = reads
    await page.clock.runFor(3500)
    assert.equal(reads, delegatedReads, 'no repeated polling while delegated')
    planning = undefined
    const delegationRead = nextRead()
    await page.clock.runFor(1600)
    await delegationRead
    await page.getByText('この依頼は現在操作できません。').waitFor()
    assert.equal(await draft.count(), 0)
    assert.equal(await approve.count(), 0)
    assert.equal(reads, delegatedReads + 1)

    await page.getByRole('link', {name: 'プロジェクト一覧に戻る'}).click()
    const heldExpiry = new Date(start.getTime() + 24000).toISOString()
    planning = {state: 'start_held', refreshAfterMs: 2900, start: {canStart: false, expires: heldExpiry}}
    await focus()
    await page.getByText('実装開始を保留中', {exact: true}).waitFor()
    const heldReads = reads
    await page.clock.runFor(2300)
    assert.equal(reads, heldReads, 'the held start must not poll')
    planning = {state: 'start_expired', start: planning.start}
    const heldExpiryRead = nextRead()
    await page.clock.runFor(650)
    await heldExpiryRead
    await page.getByText('実装の着手許可が期限切れ', {exact: true}).waitFor()
    await page.clock.runFor(3000)
    assert.equal(reads, heldReads + 1, 'expiry triggers one refresh')

    planning = {state: 'preparing_plan'}
    await focus()
    await page.getByText('実装計画を準備中', {exact: true}).waitFor()
    const progressRead = nextRead()
    await page.clock.runFor(2100)
    await progressRead
    assert.equal(reads, heldReads + 3, 'active planning should refresh automatically')

    planning = {state: 'awaiting_start', defaultModelPreset: {id: 'preset-review', version: 'v2'}, start: {canStart: false}}
    await focus()
    await page.getByRole('link', {name: '承認テスト', exact: true}).click()
    const startPanel = page.getByTestId('initial-planning-state')
    await startPanel.getByText('後続 WP の既定モデルプリセット', {exact: true}).waitFor()
    await startPanel.getByText('preset-review', {exact: true}).waitFor()
    await startPanel.getByText('v2', {exact: true}).waitFor()
    assert.equal(await startPanel.getByRole('button', {name: '実装を開始', exact: true}).count(), 0)

    planning = {...planning, defaultModelPreset: undefined}
    await focus()
    await startPanel.getByText('後続 WP の既定モデルプリセット', {exact: true}).waitFor({state: 'hidden'})

    project.rfc = {state: 'ready', version: 'rfc-v1', sourceOperation: 'fixture', canDecide: true, accounting: 'actual_cost_unknown',
      draft: {goal: '確認用の案', scope: ['scope'], acceptance: ['acceptance']},
      provenance: {executionId: 'execution-fixture', issueSha256: 'b'.repeat(64), admissionSha256: 'c'.repeat(64),
        bundle: {id: 'bundle', version: 'v1'}, preset: {id: 'response', version: 'v1'}, gatewayId: 'fixture-gateway',
        deployment: 'deployment', modelVersion: 'model-v1', indexVersion: 'index-v1', searchVersion: 'search-v1',
        indexSha256: 'd'.repeat(64), originals: [{id: 'doc', version: 'v1', source: 'fixture:report',
          sha256: 'e'.repeat(64), chunkId: 'whole:0', searchSha256: 'f'.repeat(64)}]}}
    await focus()
    const sources = page.getByTestId('rfc-source-evidence')
    await sources.getByText('資料の出典と生成記録', {exact: true}).click()
    await sources.getByText('fixture:report', {exact: true}).waitFor()
    await sources.getByText('fixture-gateway / deployment / model-v1', {exact: true}).waitFor()
    await sources.getByText('index-v1 / search-v1', {exact: true}).waitFor()
    const adopt = page.getByRole('button', {name: '採択', exact: true})
    await adopt.waitFor()
    const accounting = page.getByTestId('rfc-accounting')
    await accounting.filter({hasText: '実費未確定。運用担当者が明細を確認するまで予約を保持します。'}).waitFor()
    project.rfc = {...project.rfc, accounting: 'reconciled'}
    await focus()
    await accounting.filter({hasText: '実費照合済み'}).waitFor()
    project.rfc = {state: 'ready', version: 'rfc-v1', sourceOperation: 'fixture', draftRestricted: true}
    await focus()
    await sources.waitFor({state: 'hidden'})
    await accounting.waitFor({state: 'hidden'})
    await page.getByText('RFC 案を確認するには、資料の閲覧権限を確認してください。', {exact: true}).waitFor()
    assert.equal(await adopt.count(), 0)
  } finally {
    await page.close()
  }
}
