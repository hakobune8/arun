// Exercise the browser against a loopback-only API fixture. Count actual outbound write attempts.
import assert from 'node:assert/strict'

export async function checkRemoteProjects(browser, origin, width) {
  const page = await browser.newPage({locale: 'ja-JP', viewport: {width, height: width === 390 ? 844 : 1000}})
  const repositories = [
    {repositoryId: 42, fullName: 'sample/alpha', canCreate: true, canLink: true},
    {repositoryId: 51, fullName: 'sample/beta', canCreate: false, canLink: true},
  ]
  const projects = []
  const writes = []
  const unexpected = []
  const clientErrors = []
  let loseResponse = true
  let dropBeforeServer = false
  let unsentId = ''
  page.on('pageerror', err => clientErrors.push(err.message))
  function ticket(p, number, title, body) {
    return {id: p.repositoryId * 10 + number, repositoryId:p.repositoryId, number, url:'https://github.com/' + p.fullName + '/issues/' + number,
      title, body, updatedAt:'2026-11-30T10:00:00Z', snapshotSHA256:'a'.repeat(64)}
  }
  await page.route(url => url.origin !== origin, route => { unexpected.push(route.request().url()); return route.abort() })
  await page.route('**/api/**', async route => {
    const path = new URL(route.request().url()).pathname
    const method = route.request().method()
    if (path === '/api/auth/session') return route.fulfill({json:{authenticated:true,rdadProjectsEnabled:true,user:{login:'owner'}}})
    if (path === '/api/rdad/projects') return route.fulfill({json:{candidates:[],projects:[{id:'legacy',name:'リリース準備',owner:'owner',phase:'Beta',
      status:'decision_required',decisions:[{wp:'WP-01',requestId:'review',expires:'2099-01-01T00:00:00Z'}],completed:0,total:1,canStart:false}]}})
    const base = '/api/rdad/projects/remotes'
    if (method === 'GET' && path === base) return route.fulfill({json:{repositories,projects}})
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
      const r=repositories.find(r=>r.repositoryId===payload.repositoryId)
      const generations=projects.filter(p=>p.repositoryId===r.repositoryId)
      assert.ok(generations.every(p=>p.state==='unlinked'))
      assert.equal(payload.generation,Math.max(0,...generations.map(p=>p.generation)))
      projects.push({id:'p'+r.repositoryId, name:r.fullName, fullName:r.fullName, repositoryId:r.repositoryId,
        generation:payload.generation+1,state:'active',goals:[],legacyProjectId:payload.legacyProjectId})
    } else {
      const p=projects.find(p => p.id===(op==='unlink'?payload.projectId:op.split('/')[0]) && p.generation===payload.generation)
      assert.ok(p)
      assert.equal(p.state,'active')
      if (op==='unlink') { assert.ok(!p.holdReason && !p.pending); p.state='unlinked' }
      else if (op.endsWith('/create')) {
        assert.equal(p.repositoryId,42); assert.equal(payload.title,'公開するタイトル');assert.equal(payload.body,'確認した本文。')
        p.pending={operationId:payload.operationId,title:payload.title}
        if (loseResponse) {loseResponse=false; return route.abort('connectionreset')}
      } else if (op.endsWith('/reconcile')) {
        if (payload.operationId===unsentId) return route.fulfill({json:{status:'not_submitted',operationId:unsentId}})
        assert.equal(payload.operationId,p.pending.operationId)
        p.goals.push({operationId:payload.operationId,issue:ticket(p,payload.operationId==='other-tab'?9:8,p.pending.title,'確認した本文。\n\n<!-- arun:issue-operation='+payload.operationId+' -->')})
        delete p.pending
      } else if (op.endsWith('/read')) {
        if (payload.issue!=='7' && payload.issue!=='https://github.com/'+p.fullName+'/issues/7') return route.fulfill({status:400,json:{error:'紐付け先と異なるリポジトリです。'}})
        p.goals.push({operationId:payload.operationId,issue:ticket(p,7,p.repositoryId===42?'通知設定を見直す':'在庫表を更新する','取得時の本文。')})
      } else unexpected.push(op)
    }
    return route.fulfill({json:{ok:true}})
  })
  const button = name => page.getByRole('button',{name,exact:true})
  const detail = page.getByTestId('remote-project-detail')
  async function layout() {assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1),'horizontal overflow at '+width)}
  async function open(name, generation) {
    await page.getByTestId('remote-projects').getByRole('link',{name,exact:true}).and(page.locator('[href$="/'+generation+'"]')).click()
    await detail.getByRole('heading',{name,exact:true}).waitFor()
  }
  async function link(repo, legacy=false) {
    const picker = page.getByRole('combobox',{name:'リポジトリ',exact:true})
    if (!(await picker.isVisible())) await page.getByText('GitHub リポジトリを紐付ける',{exact:true}).click()
    await picker.selectOption(String(repo.repositoryId))
    if (legacy) await page.getByRole('combobox',{name:'紐付ける ARUN のプロジェクト'}).selectOption('legacy')
    await button('紐付け先を確認').click()
    const before=writes.filter(w=>w.op==='link').length
    const confirmation = legacy
      ? '既存のプロジェクト「リリース準備」の履歴を保持して ' + repo.fullName + ' に紐付けますか。'
      : repo.fullName + ' を ARUN のプロジェクトとして登録しますか。'
    await page.getByText(confirmation, {exact:true}).waitFor()
    assert.equal(writes.filter(w=>w.op==='link').length,before)
    await button('紐付けを確定').click()
    await page.getByTestId('remote-projects').getByRole('link',{name:repo.fullName,exact:true}).first().waitFor()
  }
  async function back() {
    await page.getByRole('link',{name:'プロジェクト一覧に戻る',exact:true}).click()
    await page.getByTestId('remote-projects').waitFor()
  }
  try {
    await page.goto(origin)
    await page.getByRole('heading',{level:1,name:'プロジェクト一覧',exact:true}).waitFor()
    await page.getByTestId('remote-projects').waitFor()
    assert.equal(await page.getByTestId('my-decision-count').innerText(),'1')
    const waiting=await page.getByTestId('my-decision-count').boundingBox()
    const remote=await page.getByTestId('remote-projects').boundingBox()
    assert.ok(waiting.y<remote.y)
    await layout()
    await link(repositories[0],true)
    assert.equal(writes.at(-1).legacyProjectId,'legacy')
    await open('sample/alpha',1)
    await page.getByRole('radio',{name:'新規 Issue を起票'}).check()
    await page.getByLabel('Issue のタイトル').fill('公開するタイトル')
    await page.getByLabel('Issue の本文').fill('確認した本文。')
    await button('起票内容を確認').click()
    await detail.getByRole('heading',{name:'GitHub に作成する内容を確認'}).waitFor()
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,0)
    await layout()
    await page.screenshot({path:`../tmp/wp02-issue-review-${width}.png`,fullPage:true})
    await button('この内容で GitHub に起票').click()
    await button('起票結果を照合').waitFor()
    await back()
    await page.getByText('起票結果未確認 · 公開するタイトル', {exact:true}).waitFor()
    await open('sample/alpha',1)
    await page.reload()
    await button('起票結果を照合').click()
    await detail.getByText('確認した本文。',{exact:true}).waitFor()
    assert.equal(await detail.getByText(/<!-- arun:issue-operation/).count(),0)
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,1)
    dropBeforeServer=true
    await page.getByRole('radio',{name:'新規 Issue を起票'}).check()
    await page.getByLabel('Issue のタイトル').fill('届く前に切れた起票')
    await button('起票内容を確認').click()
    await button('この内容で GitHub に起票').click()
    await detail.getByText(/作成結果を確認中.*別のタブからの起票/).waitFor()
    await button('起票結果を照合').click()
    await detail.getByText('#9 別のタブからの起票',{exact:true}).waitFor()
    await button('起票結果を照合').click()
    await detail.getByText(/元の起票操作は GitHub に送信されず/).waitFor()
    assert.equal(await button('起票結果を照合').count(),0)
    assert.equal(await button('この内容で GitHub に起票').count(),0)
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,1)
    await page.getByRole('radio',{name:'既存 Issue を指定'}).check()
    await page.getByLabel('Issue 番号または GitHub の URL').fill('https://github.com/sample/beta/issues/7')
    await button('この Issue を着手元にする').click()
    await page.getByRole('alert').filter({hasText:'紐付け先と異なるリポジトリ'}).waitFor()
    await page.getByLabel('Issue 番号または GitHub の URL').fill('7')
    await button('この Issue を着手元にする').click()
    await detail.getByText('#7 通知設定を見直す',{exact:true}).waitFor()
    await back()
    await link(repositories[1])
    await open('sample/beta',1)
    assert.ok(await page.getByRole('radio',{name:'新規 Issue を起票'}).isDisabled())
    await page.getByLabel('Issue 番号または GitHub の URL').fill('https://github.com/sample/beta/issues/7')
    await button('この Issue を着手元にする').click()
    await detail.getByText('取得時の本文。',{exact:true}).waitFor()
    assert.equal(await detail.getByRole('link',{name:'sample/beta#7'}).getAttribute('href'),'https://github.com/sample/beta/issues/7')
    await back()
    const cards = page.getByTestId('remote-projects').getByRole('article')
    const alpha = cards.filter({has:page.getByRole('heading',{name:'sample/alpha',exact:true})})
    const beta = cards.filter({has:page.getByRole('heading',{name:'sample/beta',exact:true})})
    await alpha.getByText('直近の着手元 #7 通知設定を見直す',{exact:true}).waitFor()
    await beta.getByText('着手元 #7 在庫表を更新する',{exact:true}).waitFor()
    assert.equal(await alpha.getByText(/在庫表を更新する/).count(),0)
    assert.equal(await beta.getByText(/通知設定を見直す/).count(),0)
    await layout()
    await page.screenshot({path:`../tmp/wp02-active-issue-titles-${width}.png`,fullPage:true})
    await open('sample/alpha',1)
    projects[0].holdReason='WP-01 の判断待ち。オーナーが成果物を確認してください。'
    await page.reload()
    await detail.getByText(/解除を保留.*WP-01/).waitFor()
    assert.equal(await button('解除を確定').count(),0)
    delete projects[0].holdReason
    await page.reload()
    await button('紐付けを解除').click()
    await button('解除を確定').click()
    await detail.getByText(/解除済み/).waitFor()
    assert.equal(await button('この Issue を着手元にする').count(),0)
    await back()
    await link(repositories[0])
    await open('sample/alpha',2)
    await detail.getByText('着手元の Issue はまだ記録されていません。').waitFor()
    await back()
    await page.screenshot({path:`../tmp/wp02-repositories-${width}.png`,fullPage:true})
    await open('sample/alpha',1)
    await detail.getByText('#8 公開するタイトル',{exact:true}).waitFor()
    await detail.getByText('#7 通知設定を見直す',{exact:true}).waitFor()
    await layout()
    assert.equal(projects.find(p=>p.repositoryId===51).goals.length,1)
    repositories.shift()
    await page.reload()
    await detail.getByText(/運用担当者に GitHub の読取権限を確認/).waitFor()
    assert.equal(await detail.getByText('#8 公開するタイトル',{exact:true}).count(),0)
    await back()
    assert.equal(await page.getByTestId('remote-projects').getByText(/通知設定を見直す/).count(),0)
    await beta.getByText('着手元 #7 在庫表を更新する',{exact:true}).waitFor()
    assert.equal(writes.filter(w=>w.op.endsWith('/create')).length,1)
    assert.deepEqual(unexpected,[])
    assert.deepEqual(clientErrors,[])
  } finally { await page.close() }
}
