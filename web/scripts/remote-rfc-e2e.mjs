import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { chromium } from 'playwright'

const origin = process.env.ARUN_RFC_ORIGIN
const width = Number(process.env.ARUN_RFC_WIDTH)
assert.ok(origin?.startsWith('http://127.0.0.1:') && [1440,390].includes(width))
await mkdir('../tmp', {recursive:true})
const browser = await chromium.launch()
try {
  const context = await browser.newContext({locale:'ja-JP', viewport:{width,height:width===390?844:1000}})
  await context.addCookies([{name:process.env.ARUN_RFC_COOKIE_NAME,value:process.env.ARUN_RFC_COOKIE,url:origin}])
  const page = await context.newPage()
  page.setDefaultTimeout(12000)
  const card = name => page.getByRole('article').filter({has:page.getByRole('heading',{name,exact:true})})
  const modal = page.getByRole('dialog',{name:'新規プロジェクト',exact:true})
  const rfc = page.getByTestId('project-rfc')
  const button = (region,name) => region.getByRole('button',{name,exact:true})
  const back = () => page.getByRole('link',{name:'プロジェクト一覧に戻る',exact:true}).click()
  async function newProject(name, repo) {
    await page.getByTestId('new-project-menu').click()
    await modal.getByRole('textbox',{name:'プロジェクト名（任意）'}).fill(name)
    await modal.getByRole('combobox',{name:'GitHub リポジトリ'}).selectOption(String(repo))
  }
  async function screen(scene) {
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1))
    await page.screenshot({path:`../tmp/wp03-rfc-${scene}-${width}.png`,fullPage:true})
  }

  await page.goto(origin)
  await newProject('配送ポータル',10)
  await modal.getByRole('radio',{name:'新規作成'}).check()
  await modal.getByLabel('タイトル').fill('配送日の表示')
  await modal.getByLabel('本文').fill('配送予定日が分かること。')
  await button(modal,'起票内容を確認').click()
  await button(modal,'GitHub に起票して作成').click()
  await modal.getByRole('link',{name:'プロジェクトを開く'}).click()
  await button(page,'起票結果を照合').waitFor()
  assert.equal(await rfc.count(),0)
  await screen('issue-pending')
  await button(page,'起票結果を照合').click()
  await back()
  await card('配送ポータル').getByRole('link',{name:'RFC を確認'}).waitFor()

  await newProject('在庫ポータル',20)
  await modal.getByLabel('Issue 番号または URL').fill('https://github.com/example/repo20/issues/1')
  await button(modal,'作成').click()
  const stock = card('在庫ポータル')
  await stock.getByText('RFC 作成中',{exact:true}).waitFor()
  await screen('work-list')
  await stock.getByRole('link',{name:'在庫ポータル',exact:true}).click()
  await button(rfc,'ワーカーを強制停止').click()
  const confirm = page.getByRole('dialog',{name:'ワーカーを強制停止しますか？'})
  assert.ok(await button(confirm,'停止を確定').isDisabled())
  await confirm.getByLabel('停止理由').fill('試験のため停止')
  await screen('stop-confirm')
  const [stopResponse] = await Promise.all([
    page.waitForResponse(response => response.url().endsWith('/rfc/stop')),
    button(confirm,'停止を確定').click(),
  ])
  assert.ok(stopResponse.ok(), 'stop request HTTP ' + stopResponse.status() + ': ' + await stopResponse.text())
  await rfc.getByRole('heading',{name:'ワーカー停止済み'}).waitFor()
  await screen('restart')
  await button(rfc,'再開を依頼').click()
  await rfc.getByRole('heading',{name:'RFC の判断待ち'}).waitFor()
  await rfc.getByText('既存の課題の要件を確認する',{exact:true}).waitFor()
  await back()
  await card('配送ポータル').getByRole('link',{name:'RFC を確認'}).click()
  await rfc.getByText('配送日の表示の要件を確認する',{exact:true}).waitFor()
  assert.equal(await rfc.getByRole('link',{name:/起点 Issue #1/}).getAttribute('href'),'https://github.com/example/repo10/issues/1')
  await screen('review')
  await button(rfc,'採択').click()
  await rfc.getByText('次は Contract Gate です。',{exact:true}).waitFor()
  await screen('adopted')
  console.log(`PASS ${width}px: issue reconciliation, two RFC drafts, worker stop, restart and adoption`)
} finally {
  await browser.close()
}
