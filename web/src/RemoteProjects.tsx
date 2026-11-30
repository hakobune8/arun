import { useEffect, useRef, useState } from 'react'
import { ApiError, explain, read } from './rdadApi'
import type { T } from './rdadApi'

type Repository = { repositoryId: number; fullName: string; canCreate: boolean; canLink: boolean }
type Issue = { id: number; repositoryId: number; number: number; url: string; title: string; body: string | null; updatedAt: string; snapshotSHA256: string }
type RemoteProject = {
  id: string; name: string; repositoryId: number; fullName: string; generation: number; state: 'active' | 'unlinked'
  goals: { operationId: string; issue: Issue }[]; pending?: { operationId: string; title: string }
  holdReason?: string; legacyProjectId?: string
}
type Remotes = { repositories: Repository[]; projects: RemoteProject[] }
type Legacy = { id: string; name: string; owner?: string }
type Props = { t: T; login: string; legacyProjects: Legacy[]; hash: string; legacyId?: string; refreshVersion: number; emptyLocal: boolean }
const base = 'projects/remotes'
const panel = 'grid min-w-0 content-start gap-3 rounded-os border border-line bg-panel p-4'
const button = 'inline-flex min-h-10 items-center justify-center justify-self-start rounded-os border border-line px-3 py-1 text-sm disabled:opacity-50'
const primary = button + ' border-cyan-os/50 text-cyan-os'
const input = 'mt-1 block min-h-10 w-full min-w-0 rounded-os border border-line bg-void px-3 py-2 text-ink'
const wrap = '[overflow-wrap:anywhere]'

function remoteLink(p: RemoteProject) {
  return '#repositories/' + encodeURIComponent(p.id) + '/' + p.generation
}

function errorText(err: unknown, t: T) {
  if (err instanceof ApiError && err.status !== 401) {
    return err.message || t('Refresh the project and check your permissions.', '案件の状態と権限を更新して確認してください。')
  }
  return explain(err, t)
}

function post<T = unknown>(path: string, body: object) {
  return read<T>(base + '/' + path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
}

function statusOf(p: RemoteProject, t: T) {
  if (p.state === 'unlinked') return t('Unlinked · view previous Goal inputs', '解除済み · 過去の着手元を確認できます。')
  if (p.pending) return t('Issue creation result unknown · check the original request', 'Issue の作成結果を確認中です。元の起票操作を照合してください。')
  if (p.holdReason) return p.holdReason
  if (p.goals?.length) return t('Goal input recorded · review the source issue', 'Goal の入力を記録済みです。着手元の Issue を確認できます。')
  return t('Choose a GitHub issue for the Goal', '着手元の Issue を指定してください。')
}

function RemoteProjectCard({ project, canRead, t }: { project: RemoteProject; canRead: boolean; t: T }) {
  const lastIssue = canRead ? project.goals?.at(-1)?.issue : undefined
  const pending = canRead && project.pending
  const link = remoteLink(project)
  const action = project.state === 'unlinked' ? t('View history', '過去の着手元を見る')
    : pending ? t('Check creation result', '起票結果を確認') : t('View source issues', '着手元の Issue を開く')
  return <article className={panel}>
    <h3 className={'font-semibold ' + wrap}><a className="text-cyan-os underline" href={link}>{project.fullName}</a></h3>
    {lastIssue && <p className={'text-sm ' + wrap}>
      {project.goals.length > 1 ? t('Latest source issue', '直近の着手元') : t('Source issue', '着手元')} #{lastIssue.number} {lastIssue.title}
    </p>}
    {pending && <p className={'text-sm ' + wrap}>{t('Issue submitted', '起票依頼')} · {pending.title}</p>}
    <p className={'text-sm ' + wrap}>{t('Generation', '世代')} {project.generation} · {canRead ? statusOf(project, t)
      : t('Ask the operator to check GitHub access.', '運用担当者に GitHub への接続と権限を確認してください。')}</p>
    <a className={button} href={link}>{action}</a>
  </article>
}

function LinkRepository({ index, legacy, changed, t }: { index: Remotes; legacy: Legacy[]; changed: () => void; t: T }) {
  const [repoId, setRepoId] = useState(0)
  const [legacyId, setLegacyId] = useState('')
  const [review, setReview] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const operation = useRef('')
  const choices = index.repositories.filter(r => r.canLink && !index.projects.some(p => p.repositoryId === r.repositoryId && p.state === 'active'))
  const repo = choices.find(r => r.repositoryId === repoId) ?? choices[0]
  const legacyChoices = legacy.filter(l => !index.projects.some(p => p.legacyProjectId === l.id))
  const legacyTarget = legacyChoices.find(l => l.id === legacyId)
  const generation = Math.max(0, ...index.projects.filter(p => p.repositoryId === repo?.repositoryId).map(p => p.generation))
  const identity = repo && JSON.stringify([repo.repositoryId, generation, legacyTarget?.id || ''])
  const [reviewed, setReviewed] = useState('')
  if (!repo) return null
  const confirmed = review && identity === reviewed
  return <form className={panel} onSubmit={async event => {
    event.preventDefault()
    if (busy) return
    if (!confirmed) {
      operation.current = crypto.randomUUID(); setReviewed(identity || ''); setReview(true); setError(''); return
    }
    setBusy(true); setError('')
    try {
      await post('link', { repositoryId: repo.repositoryId, generation, operationId: operation.current, ...(legacyTarget && {legacyProjectId: legacyTarget.id}) })
      setReview(false); setLegacyId(''); changed()
    } catch (err) { setError(errorText(err, t)); changed() }
    finally { setBusy(false) }
  }}>
    <h3 className="font-semibold">{t('Link an existing GitHub repository', '既存の GitHub リポジトリを紐付ける')}</h3>
    <label className="text-sm">{t('Repository', 'リポジトリ')}
      <select className={input} value={repo.repositoryId} disabled={busy || confirmed} onChange={e => setRepoId(Number(e.target.value))}>
        {choices.map(r => <option key={r.repositoryId} value={r.repositoryId}>{r.fullName}</option>)}
      </select>
    </label>
    <p className="text-sm text-soft">{repo.canCreate ? t('You can read existing issues and create issues.', '既存 Issue の指定と新規起票ができます。') : t('You can read existing issues. Issue creation requires write permission.', '既存 Issue を指定できます。新規起票には書込権限が必要です。')}</p>
    {legacyChoices.length > 0 && <label className="text-sm">{t('ARUN project to link', '紐付ける ARUN の案件')}
      <select className={input} value={legacyTarget?.id ?? ''} disabled={busy || confirmed} onChange={e => setLegacyId(e.target.value)}>
        <option value="">{t('New project', '新しい案件')}</option>
        {legacyChoices.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
      </select>
    </label>}
    {confirmed && <p className={wrap}>{legacyTarget
      ? t('Link ' + legacyTarget.name + ' to ' + repo.fullName + ' and keep its previous work history?', '既存案件「' + legacyTarget.name + '」の履歴を保持して ' + repo.fullName + ' に紐付けますか。')
      : t('Register ' + repo.fullName + ' as an ARUN project?', repo.fullName + ' を ARUN の案件として登録しますか。')}</p>}
    <div className="flex flex-wrap gap-2"><button className={primary} disabled={busy}>{confirmed ? t('Confirm link', '紐付けを確定') : t('Review link', '紐付け先を確認')}</button>
      {confirmed && <button className={button} type="button" disabled={busy} onClick={() => setReview(false)}>{t('Edit', '選び直す')}</button>}</div>
    {error && <p role="alert" className={wrap}>{error}</p>}
  </form>
}

function IssueInputs({ project, canRead, t }: { project: RemoteProject; canRead: boolean; t: T }) {
  return <section className={panel}>
    <h2 className="font-semibold">{t('Source issues saved as Goal inputs', 'Goal の入力に固定した Issue')}</h2>
    {!canRead ? <p className="text-sm text-soft">{t('Repository read access could not be confirmed. Ask the operator to check it to view saved issue details.', 'GitHub の読取権限を確認できず、保存した Issue の詳細を表示できません。運用担当者に接続と権限を確認してください。')}</p>
      : project.goals?.length ? project.goals.map(({ operationId, issue }) => <details key={operationId} className="min-w-0 rounded-os border border-line p-3" open={project.goals.length === 1}>
      <summary className={'cursor-pointer font-medium ' + wrap}>#{issue.number} {issue.title}</summary>
      <p className={'my-2 whitespace-pre-wrap text-sm ' + wrap}>{issue.body?.replace(/\s*<!-- arun:issue-operation=[A-Za-z0-9][A-Za-z0-9._-]{0,127} -->\s*$/, '') || t('No issue description.', 'Issue 本文はありません。')}</p>
      <dl className={'grid gap-1 text-xs text-soft ' + wrap}>
        <div><dt className="inline">{t('Source', '出典')} · </dt><dd className="inline"><a className="text-cyan-os underline" href={issue.url} target="_blank" rel="noreferrer">{issue.url.replace('https://github.com/', '').replace('/issues/' + issue.number, '#' + issue.number)}</a></dd></div>
        <div><dt className="inline">{t('Issue last updated', '取得した Issue の更新日時')} · </dt><dd className="inline"><time dateTime={issue.updatedAt}>{new Date(issue.updatedAt).toLocaleString()}</time></dd></div>
        <div><dt className="inline">SHA-256 · </dt><dd className="inline font-mono">{issue.snapshotSHA256}</dd></div>
      </dl>
    </details>) : <p className="text-sm text-soft">{t('No source issue has been recorded.', '着手元の Issue はまだ記録されていません。')}</p>}
    {canRead && !!project.goals?.length && <p className="text-sm text-soft">{t('The recorded text is the Goal input. Starting work requires separate authorization.', '取得時の本文を Goal の入力に使用します。作業の開始には別の承認が必要です。')}</p>}
  </section>
}

function IssueActions({ p, repo, login, changed, t }: { p: RemoteProject; repo?: Repository; login: string; changed: () => void; t: T }) {
  const [mode, setMode] = useState<'read'|'create'>('read')
  const [issue, setIssue] = useState('')
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [review, setReview] = useState(false)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const pendingKey = 'arun.issue-operation.' + JSON.stringify([login.toLowerCase(), p.id, p.generation])
  const [localId, setLocalId] = useState(() => { try { return sessionStorage.getItem(pendingKey) || '' } catch { return '' } })
  const readOperation = useRef({ input: '', id: '' })
  const creating = useRef(false)
  const saved = !!localId && p.goals?.some(g => g.operationId === localId)
  const pendingId = p.pending?.operationId || (saved ? '' : localId)
  function remember(id: string) {
    setLocalId(id)
    try { if (id) sessionStorage.setItem(pendingKey, id); else sessionStorage.removeItem(pendingKey) } catch { /* The server also holds the operation. */ }
  }
  useEffect(() => {
    if (saved) { try { sessionStorage.removeItem(pendingKey) } catch { /* Optional across reloads. */ } }
  }, [saved, pendingKey])
  async function submit(action: 'read'|'create'|'reconcile') {
    if (creating.current) return
    creating.current = true; setBusy(true); setMessage(''); setError('')
    let id = pendingId
    if (action === 'read') {
      if (readOperation.current.input !== issue.trim()) readOperation.current = {input: issue.trim(), id: crypto.randomUUID()}
      id = readOperation.current.id
    }
    if (action === 'create') { id = crypto.randomUUID(); remember(id) }
    try {
      const result = await post<{status?: string; operationId?: string}>(encodeURIComponent(p.id) + '/issues/' + action, { generation: p.generation, operationId: id,
        ...(action === 'read' && {issue: issue.trim()}), ...(action === 'create' && {title: title.trim(), body}) })
      if (action === 'reconcile' && result.status === 'not_submitted') {
        if (result.operationId !== id) throw new Error('operation ID mismatch')
        if (localId === id) remember('')
        setMode('create'); setReview(false)
        setMessage(t('The original request was not sent to GitHub and has been cancelled. Review the details again to create an issue.',
          '元の起票操作は GitHub に送信されず、取り消されました。起票する場合は内容をもう一度確認してください。'))
        return
      }
      if (action === 'read') { setIssue(''); readOperation.current = { input: '', id: '' } }
      if (action === 'create') { setReview(false); setTitle(''); setBody('') }
      setMessage(t('Refreshing the recorded issue and operation status.', '着手元の Issue と操作結果を更新します。'))
    } catch (err) {
      if (action === 'create' && err instanceof ApiError && [400,401,403,404,422,507].includes(err.status)) remember('')
      setError(errorText(err, t))
    } finally { changed(); setBusy(false); creating.current = false }
  }
  const activeMode = repo?.canCreate ? mode : 'read'
  return <section className={panel}>
    <h2 className="font-semibold">{t('Start with a GitHub issue', 'Issue から着手する')}</h2>
    {pendingId ? <div className="grid gap-2">
      <p className={wrap}>{t('Checking whether GitHub created the issue', 'Issue の作成結果を確認中')}{p.pending?.title && ' · ' + p.pending.title}</p>
      <p className="text-sm text-soft">{t('Check the original request. If the result is unclear, ask the operator to verify it.', '元の起票操作を照合してください。結果が特定できない場合は運用担当者に確認を依頼してください。')}</p>
      <details className="text-xs text-soft"><summary className="cursor-pointer">{t('Operation ID for the operator', '運用担当者に伝える操作 ID')}</summary><code className={wrap}>{pendingId}</code></details>
      <button className={primary} disabled={busy || !repo} onClick={() => void submit('reconcile')}>{t('Check creation result', '元の操作の作成結果を照合')}</button>
      {!repo && <p className="text-sm text-soft">{t('Ask the operator to restore repository access before checking.', '運用担当者にリポジトリへのアクセス権を確認し、復旧後に照合してください。')}</p>}
    </div> : !repo ? <p className="text-sm text-soft">{t('Ask the operator to check access to this repository.', '運用担当者に、このリポジトリへのアクセス権を確認してください。')}</p> : <form className="grid min-w-0 gap-3" onSubmit={e => {
      e.preventDefault()
      if (busy) return
      if (activeMode === 'create' && !review) { setReview(true); setError(''); setMessage(''); return }
      void submit(activeMode)
    }}>
      <fieldset className="flex flex-wrap gap-x-4 gap-y-2 text-sm" disabled={busy || review}>
        <legend className="sr-only">{t('Issue source', 'Issue の指定方法')}</legend>
        <label><input name="issue-mode" type="radio" checked={activeMode === 'read'} onChange={() => { setMode('read'); setError('') }} /> {t('Use an existing issue', '既存 Issue を指定')}</label>
        <label><input name="issue-mode" type="radio" disabled={!repo.canCreate} checked={activeMode === 'create'} onChange={() => { setMode('create'); setError('') }} /> {t('Create an issue', '新規 Issue を起票')}</label>
      </fieldset>
      {!repo.canCreate && <p className="text-sm text-soft">{t('You have read permission. New issues require write permission.', '現在は読取権限があります。新規起票には書込権限が必要です。')}</p>}
      {activeMode === 'read' ? <label className="text-sm">{t('Issue number or GitHub URL', 'Issue 番号または GitHub の URL')}
        <input className={input} required value={issue} disabled={busy} onChange={e => setIssue(e.target.value)} /></label>
        : review ? <div className={'grid gap-2 rounded-os border border-line p-3 ' + wrap}><h3 className="font-semibold">{t('Review the issue to publish', 'GitHub に作成する内容を確認')}</h3>
          <p>{p.fullName}</p><p className="font-medium">{title.trim()}</p><p className="whitespace-pre-wrap text-sm">{body || t('No description', '本文なし')}</p>
        </div> : <><label className="text-sm">{t('Issue title', 'Issue のタイトル')}<input className={input} required value={title} disabled={busy} onChange={e => setTitle(e.target.value)} /></label>
          <label className="text-sm">{t('Issue description', 'Issue の本文')}<textarea className={input} rows={4} value={body} disabled={busy} onChange={e => setBody(e.target.value)} /></label></>}
      <div className="flex flex-wrap gap-2"><button className={primary} disabled={busy || (activeMode === 'read' ? !issue.trim() : !title.trim())}>
          {activeMode === 'read' ? t('Read issue and save Goal input', 'Issue を読み取り、Goal の入力に固定') : review ? t('Create this issue on GitHub', 'この内容で GitHub に起票') : t('Review issue before creating', '起票内容を確認')}</button>
        {review && <button type="button" className={button} disabled={busy} onClick={() => setReview(false)}>{t('Edit', '編集に戻る')}</button>}
      </div>
    </form>}
    {message && <p role="status" className="text-sm">{message}</p>}
    {error && <p role="alert" className={wrap}>{error}</p>}
  </section>
}

function Unlink({ p, changed, t }: { p: RemoteProject; changed: () => void; t: T }) {
  const [review, setReview] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const operation = useRef('')
  const blocked = p.holdReason || (p.pending && t('Check the pending issue creation first.', '先に起票結果を照合してください。'))
  return <section className={panel}><h2 className="font-semibold">{t('Repository link', 'リポジトリとの紐付け')}</h2>
    {blocked ? <p className={wrap}>{t('Unlink on hold', '解除を保留')} · {blocked}</p> : review
      ? <><p className={wrap}>{t('Unlink ' + p.fullName + ' from ARUN? Its GitHub issues and this generation’s history will be preserved.', p.fullName + ' と ARUN の紐付けを解除しますか。GitHub の Issue とこの世代の履歴は保持されます。')}</p>
        <div className="flex flex-wrap gap-2"><button className={button} disabled={busy} onClick={async () => {
          setBusy(true); setError('')
          try { await post('unlink', {projectId: p.id, generation: p.generation, operationId: operation.current}); setReview(false) }
          catch (err) { setError(errorText(err, t)) }
          finally { changed(); setBusy(false) }
        }}>{t('Confirm unlink', '解除を確定')}</button><button className={button} disabled={busy} onClick={() => setReview(false)}>{t('Keep link', '紐付けを維持')}</button></div></>
      : <button className={button} onClick={() => { operation.current = crypto.randomUUID(); setReview(true) }}>{t('Unlink repository', '紐付けを解除')}</button>}
    {error && <p role="alert">{error}</p>}
  </section>
}

export default function RemoteProjects({ t, login, legacyProjects, hash, legacyId, refreshVersion, emptyLocal }: Props) {
  const [index, setIndex] = useState<Remotes | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [revision, setRevision] = useState(0)
  const reload = () => setRevision(v => v + 1)
  const detail = hash.startsWith('#repositories/')
  useEffect(() => {
    if (!detail) return
    const onFocus = () => setRevision(v => v + 1)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [detail])
  useEffect(() => {
    const controller = new AbortController()
    read<Remotes>(base, {signal: controller.signal}).then(result => {
      if (!controller.signal.aborted) { setIndex({repositories: result.repositories ?? [], projects: result.projects ?? []}); setError(null) }
    }).catch(e => { if (!controller.signal.aborted) setError(e) })
    return () => controller.abort()
  }, [revision, refreshVersion])
  const back = <a className="justify-self-start text-sm text-cyan-os underline" href="#projects">{t('Back to all projects', '案件一覧に戻る')}</a>
  if (error) {
    if (!detail && error instanceof ApiError && error.status === 404) return null
    return <div className={panel}>{detail && back}<p role="alert">{t('Could not load repository links.', 'リポジトリの紐付けを取得できません。')} {errorText(error, t)}</p>
      <button className={button} onClick={reload}>{t('Refresh links', '紐付けを再取得')}</button></div>
  }
  if (!index) return detail ? <p role="status">{t('Loading project…', '案件を読み込み中…')}</p> : null
  if (legacyId) {
    const linked = index.projects.filter(p => p.legacyProjectId === legacyId)
    return linked.length ? <div className={panel}><h2 className="font-semibold">{t('Project source on GitHub', '案件の着手元')}</h2>
      {linked.map(p => <a className={'text-cyan-os underline ' + wrap} key={remoteLink(p)} href={remoteLink(p)}>{p.fullName} · {t('Generation', '世代')} {p.generation} · {statusOf(p,t)}</a>)}</div> : null
  }
  if (detail) {
    const p = index.projects.find(project => remoteLink(project) === hash)
    if (!p) return <>{back}<p role="alert">{t('This project generation is unavailable.', 'この世代の案件は閲覧できません。')}</p></>
    const repo = index.repositories.find(r => r.repositoryId === p.repositoryId)
    return <section className="grid min-w-0 gap-4" data-testid="remote-project-detail">{back}
      <header className={wrap}><h1 className="text-2xl font-semibold">{p.fullName}</h1><p className="mt-1 text-sm text-soft">{t('Generation', '紐付け世代')} {p.generation} · {statusOf(p,t)}</p></header>
      {p.legacyProjectId && <a className={primary} href={'#projects/' + encodeURIComponent(p.legacyProjectId)}>{t('Open the linked project’s work and decisions', '紐付けた案件の作業と判断履歴を開く')}</a>}
      {p.state === 'active' && <IssueActions p={p} repo={repo} login={login} changed={reload} t={t} />}
      <IssueInputs project={p} canRead={!!repo} t={t} />
      {p.state === 'active' && <Unlink p={p} changed={reload} t={t} />}
      {p.state === 'unlinked' && repo?.canLink && <a className={primary} href="#projects">{t('Return to all projects to link a new generation', '一覧から新しい世代で再登録する')}</a>}
    </section>
  }
  if (!index.projects.length && !index.repositories.length) return emptyLocal
    ? <p className={panel}>{t('No projects or repositories are available to you. Ask your operator to check your project permissions and GitHub App access.', '閲覧できる案件と登録できるリポジトリがありません。運用担当者に案件の権限と GitHub App の設定を確認してください。')}</p>
    : null
  return <section className="grid min-w-0 gap-3" data-testid="remote-projects"><h2 className="text-xl font-semibold">{t('GitHub repositories', 'GitHub リポジトリ')}</h2>
    {index.projects.length > 0 && <div className="grid min-w-0 gap-3 md:grid-cols-2">{[...index.projects].sort((a,b) => Number(b.state === 'active') - Number(a.state === 'active') || b.generation - a.generation).map(p =>
      <RemoteProjectCard key={remoteLink(p)} project={p} canRead={index.repositories.some(r => r.repositoryId === p.repositoryId)} t={t} />)}</div>}
    <LinkRepository index={index} legacy={legacyProjects.filter(p => p.owner?.toLowerCase() === login.toLowerCase())} changed={reload} t={t} />
  </section>
}
