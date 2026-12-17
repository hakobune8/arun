import { GitHost } from './gitHost'
import { GitHubNotification } from './GitHubNotification'
import type { NotificationStatus } from './GitHubNotification'
import { Plus } from 'lucide-react'
import ReadFeedback from './ReadFeedback'
import { useReadState } from './readState'
import { IntakeSummary } from './IntakeSummary'
import { intakeError, intakeRejected, useProjectIntake } from './projectIntake'
import type { IntakeSelection } from './projectIntake'
import { useContext, useEffect, useId, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { ApiError, explain, read } from './rdadApi'
import type { T } from './rdadApi'
import { ProjectVisibilityAction } from './ProjectVisibility'
import { workVisibilityKey } from './useProjectVisibility'
import type { ProjectVisibility } from './useProjectVisibility'
import { RemoteRFC } from './RemoteRFC'
import { RemotePlanning } from './RemotePlanning'
import { planningLabel, planningPending } from './remotePlanningState'
import type { Planning } from './remotePlanningState'
import { rfcLabel, rfcNext } from './remoteRFCState'
import type { RFC } from './remoteRFCState'

type Repository = { repositoryId: number; fullName: string; canCreate: boolean; canLink: boolean; intakeRequired?: boolean }
type Issue = { id: number; repositoryId: number; number: number; url: string; title: string; body: string | null; updatedAt: string }
export type RemoteProject = {
  id: string; name: string; repositoryId: number; fullName: string; generation: number; state: 'active' | 'unlinked'
  goals: { operationId: string; issue: Issue }[]; pending?: { operationId: string; title: string }
  holdReason?: string; legacyProjectId?: string; rfc?: RFC; planning?: Planning; planningReviewer?: boolean; notification?: NotificationStatus; intakeRequired?: boolean
}
type Remotes = { repositories: Repository[]; projects: RemoteProject[]; planningRefreshAfterMs?: number }
type Legacy = { id: string; name: string; owner?: string }
type Props = {
  t: T; login: string; legacyProjects: Legacy[]; hash: string; legacyId?: string; refreshVersion: number; emptyLocal: boolean
  visibility: ProjectVisibility; hiddenDecisions?: number; onRFCDecisions?: (count: number) => void
  renderWorkCards?: (sources: ReadonlyMap<string, RemoteProject>, showHidden: boolean, archived: ReadonlySet<string>) => ReactNode[]
}
const base = 'projects/remotes'
const panel = 'grid min-w-0 content-start gap-3 rounded-os border border-line bg-panel p-4'
const button = 'inline-flex min-h-10 items-center justify-center justify-self-start rounded-os border border-line px-3 py-1 text-sm disabled:opacity-50'
const primary = button + ' border-cyan-os/50 text-cyan-os'
const danger = button + ' border-red-os/60 text-red-os'
const dialogStyle = 'fixed inset-0 m-auto max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-md overflow-y-auto rounded-os border border-line bg-panel p-5 text-ink shadow-xl backdrop:bg-void/80'
const input = 'mt-1 block min-h-10 w-full min-w-0 rounded-os border border-line bg-void px-3 py-2 text-ink'
const wrap = '[overflow-wrap:anywhere]'

function remoteLink(p: Pick<RemoteProject, 'id' | 'generation'>) {
  return '#repositories/' + encodeURIComponent(p.id) + '/' + p.generation
}

function remoteVisibilityKey(project: RemoteProject, legacy: Legacy[]) {
  return project.legacyProjectId && legacy.some(item => item.id === project.legacyProjectId)
    ? workVisibilityKey(project.legacyProjectId) : remoteLink(project)
}

function errorText(err: unknown, t: T) {
  if (err instanceof ApiError && err.status !== 401) {
    return err.message || t('Refresh and check your permissions.', '更新して権限を確認してください。')
  }
  return explain(err, t)
}

function post<T = unknown>(path: string, body: object) {
  return read<T>(base + '/' + path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
}

type IssueDraft = { mode: 'read' | 'create'; issue: string; title: string; body: string }
type IssueResult = { status?: string; operationId?: string; issue?: Issue }
type RemoteBinding = Pick<RemoteProject, 'id' | 'generation' | 'state'>
const emptyIssue: IssueDraft = {mode: 'read', issue: '', title: '', body: ''}
const issueOperationKey = (login: string, p: RemoteBinding) =>
  'arun.issue-operation.' + JSON.stringify([login.toLowerCase(), p.id, p.generation])

function storeIssueOperation(key: string, id: string) {
  try { if (id) sessionStorage.setItem(key, id); else sessionStorage.removeItem(key) } catch { /* The server also holds the operation. */ }
}

function issuePost(project: RemoteBinding, action: IssueDraft['mode'] | 'reconcile', operationId: string, draft: IssueDraft, previousSourceOperation?: string, selection?: IntakeSelection) {
  return post<IssueResult>(encodeURIComponent(project.id) + '/issues/' + action, {
    generation: project.generation, operationId,
    ...(previousSourceOperation && {previousSourceOperation}),
    ...(selection && {selection}),
    ...(action === 'read' && {issue: draft.issue.trim()}),
    ...(action === 'create' && {title: draft.title.trim(), body: draft.body}),
  })
}

function issueRejected(err: unknown) {
  return err instanceof ApiError && [400,401,403,404,422,507].includes(err.status)
}

function IssueFields({ draft, setDraft, repo, confirming, busy, t }: {
  draft: IssueDraft; setDraft: (draft: IssueDraft) => void; repo: Repository; confirming: boolean; busy: boolean; t: T
}) {
  const modeName = useId()
  const create = repo.canCreate && draft.mode === 'create'
  if (confirming && !create) return <dl className={'rdad-facts text-sm ' + wrap}>
    <div><dt>{t('Existing source issue', '既存の起点 Issue')}</dt><dd>{draft.issue.trim()}</dd></div>
  </dl>
  if (confirming) return <div className={'grid gap-2 rounded-os border border-line p-3 ' + wrap}>
    <dl className="rdad-facts text-sm"><div><dt>{t('Repository', '起票先')}</dt><dd>{repo.fullName}</dd></div></dl>
    <h3 className="font-semibold">{draft.title.trim()}</h3>
    <p className="whitespace-pre-wrap text-sm">{draft.body || t('No description', '本文なし')}</p>
  </div>
  return <>
    <fieldset className="flex flex-wrap gap-2 text-sm" disabled={busy}>
      <legend className="sr-only">{t('Source issue options', '起点 Issue の登録方法')}</legend>
      <label className="flex min-h-10 cursor-pointer items-center gap-2 rounded-os border border-line px-3 has-checked:border-cyan-os/70 has-checked:bg-panel-2">
        <input name={modeName} type="radio" className="accent-cyan-os" checked={!create} onChange={() => setDraft({...draft, mode: 'read'})} />
        {t('Choose an existing issue', '既存 Issue を指定')}
      </label>
      <label className="flex min-h-10 cursor-pointer items-center gap-2 rounded-os border border-line px-3 has-checked:border-cyan-os/70 has-checked:bg-panel-2 has-disabled:cursor-default has-disabled:text-soft">
        <input name={modeName} type="radio" className="accent-cyan-os" disabled={!repo.canCreate} checked={create} onChange={() => setDraft({...draft, mode: 'create'})} />
        {t('Create a new issue', '新規作成')}
      </label>
    </fieldset>
    {create ? <>
      <label className="text-sm">{t('Title', 'タイトル')}<input className={input} required value={draft.title} disabled={busy} onChange={e => setDraft({...draft, title: e.target.value})} /></label>
      <label className="text-sm">{t('Description', '本文')}<textarea className={input} rows={4} value={draft.body} disabled={busy} onChange={e => setDraft({...draft, body: e.target.value})} /></label>
    </> : <label className="text-sm">{t('Issue number or URL', 'Issue 番号または URL')}
      <input className={input} required value={draft.issue} disabled={busy} onChange={e => setDraft({...draft, issue: e.target.value})} />
    </label>}
  </>
}

function statusOf(p: RemoteProject, canRead: boolean, t: T) {
  if (p.state === 'unlinked') return t('Unlinked', '解除済み')
  if (!canRead) return t('Read access unavailable', '読取不可')
  if (p.pending) return t('Creation unconfirmed', '起票結果未確認')
  if (p.planning) return planningLabel(p.planning.state, t)
  if (p.rfc?.state) return rfcLabel(p.rfc.state, t)
  if (!p.legacyProjectId) return t('Not started', '未着手')
  return p.goals?.length ? '' : t('No source issue yet', '起点 Issue 未設定')
}

export function RepositoryLink({ project, label = project.fullName }: { project: RemoteProject; label?: string }) {
  return <a className={'text-cyan-os underline ' + wrap} href={remoteLink(project)}>{label}</a>
}

export function RepositoryStatus({ project, canRead, t }: { project: RemoteProject; canRead: boolean; t: T }) {
  const host = useContext(GitHost)
  const lastIssue = canRead ? project.goals?.at(-1)?.issue : undefined
  const pending = canRead && project.pending
  const unlinked = project.state === 'unlinked'
  return <>
    {(unlinked || project.generation > 1) && <p className="rdad-meta text-xs text-soft"><span>{t('Generation', '世代')} {project.generation}</span>{unlinked && <span>{t('Unlinked', '解除済み')}</span>}</p>}
    {pending && <div className={'grid gap-1 text-sm ' + wrap}><p className="text-amber-os">{t('Creation unconfirmed', '起票結果未確認')}</p><p>{pending.title}</p></div>}
    {lastIssue && !pending && <p className={'text-sm ' + wrap}>
      #{lastIssue.number} {lastIssue.title}
    </p>}
    {!canRead && <p className="text-sm">{t(`Ask your operator to check ${host} read access.`, `${host} の読取権限を運用担当者に確認してください。`)}</p>}
    {canRead && !pending && !project.rfc?.state && project.holdReason && <p className={'text-sm ' + wrap}>{project.holdReason}</p>}
  </>
}

export function RepositoryAction({ project, canRead, t }: { project: RemoteProject; canRead: boolean; t: T }) {
  if (!canRead || project.state === 'unlinked') return null
  if (project.planning) {
    const gate = [project.planning.contract, project.planning.plan].find(gate => gate?.canDecide)
    if (gate) return <a className={primary} href={remoteLink(project) + '?request=' + encodeURIComponent(gate.requestId)}>
      {gate.kind === 'contract' ? t('Review design', '設計案を確認') : t('Review implementation plan', '実装計画を確認')}
    </a>
    if (project.planning.start?.canStart) return <a className={primary} href={remoteLink(project)}>{t('Check start permissions', '実行許可を確認')}</a>
  }
  if (project.rfc?.state === 'ready' && !project.pending) {
    return <a className={primary} href={remoteLink(project)}>{t('Review RFC', 'RFC を確認')}</a>
  }
  if (project.planningReviewer || !project.pending && project.goals?.length) return null
  return <a className={button} href={remoteLink(project)}>
    {project.pending ? t('Check creation result', '起票結果を照合') : t('Add a source issue', '起点 Issue を登録')}
  </a>
}

function RepositoryCard({ project, canRead, restore, t }: { project: RemoteProject; canRead: boolean; restore?: ReactNode; t: T }) {
  const active = project.state === 'active'
  const next = active && canRead && !project.pending && !project.planning && project.rfc?.state ? rfcNext(project.rfc, t) : ''
  const Heading = active ? 'h2' : 'h3'
  return <article className={panel + ' project-card'}>
    <header className="grid min-w-0 content-start gap-1">
      <div className="project-card-heading">
        <Heading className="min-w-0 text-lg font-semibold"><RepositoryLink project={project} label={project.name} /></Heading>
        {active && canRead && !project.pending && !project.legacyProjectId &&
          <span className="text-sm text-soft">{statusOf(project, canRead, t)}</span>}
      </div>
      {project.name !== project.fullName && <p className={'text-sm text-soft ' + wrap}>{project.fullName}</p>}
    </header>
    <div className="grid min-w-0 content-start gap-2">
      <RepositoryStatus project={project} canRead={canRead} t={t} />
      {next && <p className="text-sm">{next}</p>}
    </div>
    <div className="grid gap-2"><RepositoryAction project={project} canRead={canRead} t={t} />{restore}</div>
  </article>
}

function NewProject({ index, legacy, login, changed, t }: { index: Remotes; legacy: Legacy[]; login: string; changed: () => void; t: T }) {
  const host = useContext(GitHost)
  const dialog = useRef<HTMLDialogElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const title = useId()
  const repositoryField = useId()
  const [repoId, setRepoId] = useState(0)
  const [name, setName] = useState('')
  const [legacyId, setLegacyId] = useState('')
  const [showLegacy, setShowLegacy] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [draft, setDraft] = useState(emptyIssue)
  const [review, setReview] = useState(false)
  const [linked, setLinked] = useState<{project: RemoteBinding; repo: Repository} | null>(null)
  const [awaitingIssue, setAwaitingIssue] = useState(false)
  const operation = useRef({ key: '', id: '', sourceId: '' })
  const choices = index.repositories.filter(r => r.canLink && !index.projects.some(p => p.repositoryId === r.repositoryId && p.state === 'active'))
  const repo = linked?.repo ?? choices.find(r => r.repositoryId === repoId)
  const legacyChoices = legacy.filter(l => !index.projects.some(p => p.legacyProjectId === l.id))
  const legacyTarget = showLegacy ? legacyChoices.find(l => l.id === legacyId) : undefined
  const action = repo?.canCreate ? draft.mode : 'read'
  const staged = repo?.intakeRequired && !legacyTarget
  const confirming = !legacyTarget && !staged && action === 'create' && review
  const previousGeneration = repo ? Math.max(0, ...index.projects.filter(p => p.repositoryId === repo.repositoryId).map(p => p.generation)) : 0
  const issueOperation = useRef({key: '', id: '', previous: '', rejected: false})
  const ready = legacyTarget || staged || (action === 'read' ? draft.issue.trim() : draft.title.trim())

  async function register(repo: Repository) {
    if (busy || !ready || awaitingIssue) return
    if (!legacyTarget && !staged && action === 'create' && !review) {
      setError('')
      setReview(true)
      return
    }
    const projectName = legacyTarget ? '' : name.trim()
    let project = linked?.project
    setBusy(true)
    setError('')
    try {
      if (!project) {
        const generation = previousGeneration
        const key = JSON.stringify([repo.repositoryId, generation, legacyTarget?.id, projectName])
        if (operation.current.key !== key) operation.current = {key, id: crypto.randomUUID(), sourceId: legacyTarget ? '' : crypto.randomUUID()}
        project = await post<RemoteBinding>('link', { repositoryId: repo.repositoryId, generation, operationId: operation.current.id,
          ...(legacyTarget && { legacyProjectId: legacyTarget.id }), ...(projectName && { name: projectName }),
          ...(operation.current.sourceId && { initialIssueOperation: operation.current.sourceId }) })
        if (!project.id || project.generation !== generation + 1 || project.state !== 'active') throw new Error('Registration reply did not match')
        issueOperation.current = {key: '', id: operation.current.sourceId, previous: '', rejected: false}
        operation.current = {key: '', id: '', sourceId: ''}
      }
      if (staged) {
        dialog.current?.close()
        changed()
        window.location.hash = remoteLink(project)
        return
      }
      if (!legacyTarget) {
        setLinked({project, repo})
        const key = JSON.stringify([project.id, project.generation, action, action === 'read' ? draft.issue.trim() : [draft.title.trim(), draft.body]])
        const previous = issueOperation.current
        if (previous.key && (previous.key !== key || previous.rejected)) {
          const check = await issuePost(project, 'reconcile', previous.id, draft)
          if (check.operationId !== previous.id || check.status !== 'not_submitted') {
            setAwaitingIssue(true)
            return
          }
          issueOperation.current = {key, id: crypto.randomUUID(), previous: previous.id, rejected: false}
        } else {
          issueOperation.current.key = key
        }
        const pendingKey = issueOperationKey(login, project)
        if (action === 'create') storeIssueOperation(pendingKey, issueOperation.current.id)
        try {
          const id = issueOperation.current.id
          const result = await issuePost(project, action, id, draft, issueOperation.current.previous)
          const pending = action === 'create' && result.status === 'pending'
          if (result.operationId !== id || (!pending && result.issue?.repositoryId !== repo.repositoryId)) {
            throw new Error('Issue reply did not match')
          }
          if (pending) {
            setAwaitingIssue(true)
            return
          }
          if (action === 'create') storeIssueOperation(pendingKey, '')
        } catch (err) {
          if (action === 'create' && !issueRejected(err)) {
            setAwaitingIssue(true)
            return
          }
          if (action === 'create') {
            storeIssueOperation(pendingKey, '')
            issueOperation.current.rejected = true
            setReview(false)
          }
          throw err
        }
      }
      const displayName = legacyTarget?.name || projectName || repo.fullName
      setNotice(legacyTarget ? t('Repository linked to “' + displayName + '”.', '「' + displayName + '」に紐付けました。')
        : t('Created “' + displayName + '” with its source issue.', '「' + displayName + '」を起点 Issue とともに作成しました。'))
      setLinked(null)
      dialog.current?.close()
      changed()
    } catch (err) {
      setError(!project && err instanceof ApiError && err.status === 409
        ? t('Refresh the project list before trying again.', '一覧を更新してからやり直してください。')
        : errorText(err, t))
    } finally { setBusy(false) }
  }

  return <>
    <button ref={trigger} data-testid="new-project-menu" className={primary + ' gap-2'} aria-haspopup="dialog"
      onClick={() => { setNotice(''); dialog.current?.showModal() }}>
      <Plus aria-hidden="true" className="size-4" />{t('New project', '新規プロジェクト')}
    </button>
    <p role="status" className={'text-sm text-green-os empty:hidden ' + wrap}>{notice}</p>
    <dialog ref={dialog} aria-labelledby={title}
      className={dialogStyle}
      onCancel={event => { if (busy) event.preventDefault() }} onClose={() => {
        if (linked) changed()
        setRepoId(0); setName(''); setLegacyId(''); setShowLegacy(false); setError('')
        setDraft(emptyIssue); setReview(false); setLinked(null); setAwaitingIssue(false)
        issueOperation.current = {key: '', id: '', previous: '', rejected: false}
        trigger.current?.focus()
      }}>
      <h2 id={title} className="text-xl font-semibold">{t('New project', '新規プロジェクト')}</h2>
      <form className="mt-4 grid gap-4" onSubmit={event => { event.preventDefault(); if (repo) void register(repo) }}>
        {awaitingIssue && linked ? <p role="status" className="text-sm">
          {t('Project registered. Check the issue creation result in the project.', 'プロジェクトを登録しました。起票結果はプロジェクト詳細で照合してください。')}
        </p> : (choices.length > 0 || linked) ? <>
          {!legacyTarget && <label className="text-sm">{t('Project name (optional)', 'プロジェクト名（任意）')}
            <input className={input} maxLength={80} value={name} disabled={busy || confirming || !!linked}
              placeholder={repo?.fullName || t('Defaults to the repository name', '未入力ならリポジトリ名')} onChange={event => setName(event.target.value)} />
          </label>}
          <div className="text-sm">
            <label htmlFor={repositoryField}>{t(`${host} repository`, `${host} リポジトリ`)}</label>
            <select id={repositoryField} className={input} aria-describedby={repo ? repositoryField + '-access' : undefined} required value={repo?.repositoryId ?? ''} disabled={busy || confirming || !!linked} onChange={event => {
              setRepoId(Number(event.target.value)); setDraft(emptyIssue); setError('')
            }}>
              <option value="" disabled>{t('Select a repository', '選択してください')}</option>
              {(linked ? [linked.repo] : choices).map(r => <option key={r.repositoryId} value={r.repositoryId}>{r.fullName}</option>)}
            </select>
            {repo && <p id={repositoryField + '-access'} className="mt-1 text-xs text-soft">{repo.canCreate
              ? t('Issues: read and create', 'Issue の読取と起票が可能') : t('Issues: read only', 'Issue は読取のみ')}</p>}
          </div>
          {!linked && !confirming && legacyChoices.length > 0 && <details open={showLegacy} onToggle={event => setShowLegacy(event.currentTarget.open)}>
            <summary className="cursor-pointer text-sm text-soft">{t('Link to an existing project', '既存プロジェクトに紐付ける')}</summary>
            <label className="mt-2 block text-sm">{t('Existing project', '既存プロジェクト')}
              <select className={input} value={legacyTarget?.id ?? ''} disabled={busy} onChange={event => setLegacyId(event.target.value)}>
                <option value="">{t('Select a project', '選択してください')}</option>
                {legacyChoices.map(l => <option key={l.id} value={l.id}>{l.name}</option>)}
              </select>
            </label>
            {legacyTarget && repo && <p className={'mt-2 text-sm ' + wrap}>
              {t('Link ' + repo.fullName + ' to “' + legacyTarget.name + '”. Its history will be kept.',
                '「' + legacyTarget.name + '」に ' + repo.fullName + ' を紐付けます。履歴は残ります。')}
            </p>}
          </details>}
          {repo && !legacyTarget && !staged && <section className="grid gap-3 border-t border-line pt-3" aria-label={t('Source issue', '起点 Issue')}>
            <h3 className="font-semibold">{confirming && action === 'create' ? t('Review the new source issue', '起点 Issue の作成内容を確認') : t('Source issue', '起点 Issue')}</h3>
            {!confirming && <p className="text-sm text-soft">{t('The agent drafts the RFC after registration.', '登録後、エージェントが RFC 案を作成します。')}</p>}
            <IssueFields draft={draft} setDraft={value => { setDraft(value); setError('') }} repo={repo} confirming={confirming} busy={busy} t={t} />
          </section>}
          {staged && <p className="text-sm text-soft">{t(
            'Register the repository first. Then confirm the approved documents and preset before choosing or creating the source issue.',
            'まずリポジトリを登録します。その後、承認済みの資料とプリセットを確認して、起点 Issue を指定または起票します。')}</p>}
          {linked && <p role="status" className="text-sm text-soft">
            {t('Project registered. Finish setting its source issue.', 'プロジェクトを登録しました。起点 Issue の設定を完了してください。')}
          </p>}
        </> : <p className="text-sm">{t('No repositories available to link.', '紐付けられるリポジトリがありません。')}</p>}
        {error && <p role="alert" className={'text-sm text-red-os ' + wrap}>{error}</p>}
        <div className="flex flex-wrap justify-end gap-2">
          <button className={button} type="button" disabled={busy} onClick={() => dialog.current?.close()}>
            {linked ? t('Close', '閉じる') : t('Cancel', 'キャンセル')}
          </button>
          {confirming && !awaitingIssue && <button className={button} type="button" disabled={busy} onClick={() => setReview(false)}>
            {t('Edit', '編集に戻る')}
          </button>}
          {awaitingIssue && linked ? <a className={primary} href={remoteLink(linked.project)}>{t('Open project', 'プロジェクトを開く')}</a>
            : (choices.length > 0 || linked) && <button type="submit" className={primary} disabled={busy || !repo || !ready}>
              {legacyTarget ? t('Link repository', '紐付ける') : staged ? t('Register repository', 'リポジトリを登録') : action === 'read' ? t('Create project', '作成')
                : confirming ? t(`Create project and ${host} issue`, `${host} に起票して作成`) : t('Review issue', '起票内容を確認')}
            </button>}
        </div>
      </form>
    </dialog>
  </>
}

function IssueInputs({ project, canRead, t }: { project: RemoteProject; canRead: boolean; t: T }) {
  const host = useContext(GitHost)
  if (canRead && project.state === 'active' && !project.goals?.length) return null
  return <section className={panel}>
    <h2 className="font-semibold">{t('Registered source issues', '登録済みの起点 Issue')}</h2>
    {canRead && !!project.goals?.length && <p className="text-sm text-soft">{t(
      'Issues created or explicitly selected in ARUN as the starting point for work.',
      'ARUN で作成・指定した Issue です。')}</p>}
    {!canRead ? <p className="text-sm text-soft">{t(`Ask your operator to check ${host} read access.`, `${host} の読取権限を運用担当者に確認してください。`)}</p>
      : project.goals?.length ? project.goals.map(({ operationId, issue }) => <details key={operationId} className="min-w-0 rounded-os border border-line p-3" open={project.goals.length === 1}>
      <summary className={'cursor-pointer font-medium ' + wrap}>#{issue.number} {issue.title}</summary>
      <p className={'my-2 whitespace-pre-wrap text-sm ' + wrap}>{issue.body?.replace(/\s*<!-- arun:issue-operation=[A-Za-z0-9][A-Za-z0-9._-]{0,127} -->\s*$/, '') || t('No description', '本文なし')}</p>
      <div className="rdad-meta justify-between text-xs text-soft">
        <a className={'text-cyan-os underline ' + wrap} href={issue.url} target="_blank" rel="noreferrer">{project.fullName + '#' + issue.number}</a>
        <p>{t('Issue updated', 'Issue 更新')} <time dateTime={issue.updatedAt}>{new Date(issue.updatedAt).toLocaleString()}</time></p>
      </div>
    </details>) : <p className="text-sm text-soft">{t('No saved issues', '記録なし')}</p>}
  </section>
}

function IssueActions({ p, repo, login, refreshVersion, changed, t }: {
  p: RemoteProject; repo?: Repository; login: string; refreshVersion: number; changed: () => void; t: T
}) {
  const host = useContext(GitHost)
  const [draft, setDraft] = useState(emptyIssue)
  const [review, setReview] = useState<{ mode: IssueDraft['mode']; digest?: string; refreshVersion: number } | null>(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [error, setError] = useState('')
  const pendingKey = issueOperationKey(login, p)
  const [localId, setLocalId] = useState(() => { try { return sessionStorage.getItem(pendingKey) || '' } catch { return '' } })
  const readOperation = useRef({ input: '', id: '' })
  const creating = useRef(false)
  const saved = !!localId && p.goals?.some(g => g.operationId === localId)
  const pendingId = p.pending?.operationId || (saved ? '' : localId)
  const needsIntake = !!repo && p.intakeRequired === true && !!p.rfc && !p.rfc.state && !p.pending
  const intake = useProjectIntake(needsIntake ? p.repositoryId : 0, p.generation, refreshVersion)
  const selected = needsIntake ? intake.selected : undefined
  const selection = selected && { schemaVersion: selected.schemaVersion, bundle: selected.bundle, preset: selected.preset, selectionDigest: selected.selectionDigest }

  function remember(id: string) {
    setLocalId(id)
    storeIssueOperation(pendingKey, id)
  }
  useEffect(() => {
    if (saved) { try { sessionStorage.removeItem(pendingKey) } catch { /* Optional across reloads. */ } }
  }, [saved, pendingKey])
  async function submit(action: 'read'|'create'|'reconcile') {
    if (creating.current || action !== 'reconcile' && needsIntake && !selection) return
    creating.current = true; setBusy(true); setMessage(''); setError('')
    let id = pendingId
    let previousSourceOperation: string | undefined
    if (action !== 'reconcile' && p.rfc && !p.rfc.state) {
      if (p.rfc.sourceCanceled) {
        previousSourceOperation = p.rfc.sourceOperation
        id = crypto.randomUUID()
      } else {
        id = p.rfc.sourceOperation
      }
    } else if (action === 'read') {
      if (readOperation.current.input !== draft.issue.trim()) readOperation.current = {input: draft.issue.trim(), id: crypto.randomUUID()}
      id = readOperation.current.id
    } else if (action === 'create') id = crypto.randomUUID()
    if (action === 'create') remember(id)
    try {
      const result = await issuePost(p, action, id, draft, previousSourceOperation, action === 'reconcile' ? undefined : selection)
      if (action === 'reconcile' && result.status === 'not_submitted') {
        if (result.operationId !== id) throw new Error('operation ID mismatch')
        if (localId === id) remember('')
        setDraft({...draft, mode: 'create'}); setReview(null)
        setMessage(t(`${host} never received the request. To create the issue, review it again.`,
          `${host} への送信はありませんでした。起票するには、内容をもう一度確認してください。`))
        return
      }
      if (action === 'read') { setDraft({...draft, issue: ''}); readOperation.current = { input: '', id: '' } }
      if (action === 'create' || (action === 'reconcile' && localId === id && result.status !== 'pending')) {
        setReview(null); setDraft({...draft, title: '', body: ''})
      }
      if (result.status !== 'pending') setMessage(t('Source issue saved.', '起点 Issue を登録しました。'))
    } catch (err) {
      if (action === 'create' && (issueRejected(err) || intakeRejected(err))) remember('')
      if (needsIntake && (intakeRejected(err) || err instanceof ApiError && err.status === 403)) {
        setReview(null)
        intake.reject(err.status)
      } else setError(errorText(err, t))
    } finally { changed(); setBusy(false); creating.current = false }
  }
  const activeMode = repo?.canCreate ? draft.mode : 'read'
  const confirming = review?.mode === activeMode && (needsIntake
    ? !!selection && review.digest === selection.selectionDigest && review.refreshVersion === refreshVersion
    : activeMode === 'create' && !review.digest)
  if (!repo && !pendingId) return null
  return <section className={panel}>
    <h2 className="font-semibold">{pendingId ? t('Pending issue', '起票結果未確認') : confirming ? t('Review issue', '起票内容の確認') : t('Source issue', '起点 Issue')}</h2>
    {pendingId ? <div className="grid gap-2">
      {p.pending?.title && <p className={wrap}>{p.pending.title}</p>}
      <details className="text-xs text-soft"><summary className="cursor-pointer">{t('Operation ID', '操作 ID')}</summary>
        <p>{t('If the check fails, give this ID to your operator.', '照合できない場合は、この ID を運用担当者に伝えてください。')}</p><code className={wrap}>{pendingId}</code></details>
      <button className={primary} disabled={busy || !repo} onClick={() => void submit('reconcile')}>{t('Check creation result', '起票結果を照合')}</button>
      {!repo && <p className="text-sm text-soft">{t('Check again once read access is restored.', '読取権限の復旧後に照合できます。')}</p>}
    </div> : repo && <form className="grid min-w-0 gap-3" onSubmit={e => {
      e.preventDefault()
      if (busy || needsIntake && !selection) return
      if ((activeMode === 'create' || needsIntake) && !confirming) {
        setReview({ mode: activeMode, digest: selection?.selectionDigest, refreshVersion })
        setError(''); setMessage('')
        return
      }
      void submit(activeMode)
    }}>
      {!confirming && <p className="text-sm text-soft">{t(
        'The source issue defines the work. The Phase Tracking Issue records progress.',
        '起点 Issue は開発依頼です。Phase Tracking Issue は進捗を記録します。')}</p>}
      {!repo.canCreate && <p className="text-sm text-soft">{t('Read-only access', '読取専用')}</p>}
      <IssueFields draft={draft} setDraft={value => { setDraft(value); setError('') }} repo={repo} confirming={confirming} busy={busy} t={t} />
      {needsIntake && <section className="grid gap-2" aria-label={t('Bundle and preset', 'Bundle とプリセット')}>
        {confirming && selected ? <IntakeSummary choice={selected} t={t} /> : <>
          {intake.loading && <p role="status">{t('Loading available choices…', '利用可能な選択肢を取得中…')}</p>}
          {intake.status !== null && <p role="alert">{intakeError(intake.status, t)}</p>}
          {intake.choices.length > 0 && <label>{t('Context Bundle and model preset', '資料 Bundle とモデルプリセット')}
            <select className={input} value={selected?.selectionDigest ?? ''} disabled={busy} onChange={event => intake.select(event.target.value)}>
              <option value="" disabled>{t('Choose an approved combination', '承認済みの組み合わせを選択')}</option>
              {intake.choices.map(choice => <option key={choice.selectionDigest} value={choice.selectionDigest}>
                {choice.bundle.id} · {choice.bundle.version} / {choice.preset.id} · {choice.preset.version}
              </option>)}
            </select>
          </label>}
          {!intake.loading && !intake.choices.length && <>
            {intake.status === null && <p role="status">{t('Waiting for approved documents and a model preset.', '資料とモデルプリセットの承認待ちです。')}</p>}
            <button type="button" className={button} disabled={busy} onClick={intake.refresh}>{t('Reload choices', '選択肢を再取得')}</button>
          </>}
        </>}
      </section>}
      <div className="flex flex-wrap gap-2"><button className={primary} disabled={busy || needsIntake && !selection || (activeMode === 'read' ? !draft.issue.trim() : !draft.title.trim())}>
          {needsIntake && !confirming ? t('Review selection', '選択内容を確認') : activeMode === 'read' ? t('Register as the source issue', '起点 Issue に登録') : confirming ? t(`Create on ${host}`, `${host} に起票`) : t('Review issue before creating', '起票内容を確認')}</button>
        {confirming && <button type="button" className={button} disabled={busy} onClick={() => setReview(null)}>{t('Edit', '編集に戻る')}</button>}
      </div>
    </form>}
    {message && <p role="status" className="text-sm">{message}</p>}
    {error && <p role="alert" className={wrap}>{error}</p>}
  </section>
}

function Unlink({ p, changed, t }: { p: RemoteProject; changed: () => void; t: T }) {
  const host = useContext(GitHost)
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const operation = useRef('')
  const blocked = p.holdReason || (p.pending && t('Check the issue creation result first.', '先に起票結果を照合してください。'))
  return <section className={panel} aria-label={t('Repository link', 'リポジトリとの紐付け')}>
    {blocked ? <>
      <div className={'grid gap-1 ' + wrap}>
        <p className="text-sm font-medium text-amber-os">{t('Unlink on hold', '解除を保留')}</p>
        <p className="text-sm text-soft">{blocked}</p>
      </div>
      <button type="button" className={button} onClick={changed}>{t('Check again', '状態を再確認')}</button>
    </> : <>
      <p className="text-sm font-medium text-green-os">{t('Ready to unlink', '解除可能')}</p>
      <button className={danger} aria-haspopup="dialog" onClick={() => {
        if (!operation.current) operation.current = crypto.randomUUID()
        setError('')
        dialog.current?.showModal()
      }}>{t('Unlink repository', '紐付けを解除')}</button></>}
    <dialog ref={dialog} aria-labelledby={title} className={dialogStyle} onCancel={event => { if (busy) event.preventDefault() }}>
      <h2 id={title} className="text-xl font-semibold text-red-os">{t('Unlink this project?', '紐付けを解除しますか？')}</h2>
      <p className={'mt-3 font-medium ' + wrap}>{p.name}{p.name !== p.fullName && <span className="ml-2 text-sm text-soft">{p.fullName}</span>}</p>
      <p className="mt-2 text-sm">{t(`This closes the registration for future work. You can still find the issues on ${host} and the work in registration history.`,
        `この登録での作業は終了します。Issue は ${host}、作業履歴は登録履歴で確認できます。`)}</p>
      {(error || blocked) && <p role="alert" className={'mt-2 text-sm text-red-os ' + wrap}>{error || blocked}</p>}
      <div className="mt-4 flex flex-wrap justify-end gap-2">
        <button className={button} type="button" disabled={busy} onClick={() => dialog.current?.close()}>{t('Cancel', 'キャンセル')}</button>
        <button className={button + ' border-red-os/60 bg-red-os/20 text-red-os'} type="button" disabled={busy || !!blocked} onClick={async () => {
          setBusy(true); setError('')
          try {
            await post('unlink', {projectId: p.id, generation: p.generation, operationId: operation.current})
            dialog.current?.close()
          } catch (err) { setError(errorText(err, t)) }
          finally { changed(); setBusy(false) }
        }}>{t('Confirm unlink', '解除を確定')}</button>
      </div>
    </dialog>
  </section>
}

export default function RemoteProjects({ t, login, legacyProjects, hash, legacyId, refreshVersion, emptyLocal, visibility, hiddenDecisions = 0, onRFCDecisions, renderWorkCards }: Props) {
  const [reading, updateRead] = useReadState<Remotes>()
  const { value: index, error } = reading
  const [revision, setRevision] = useState(0)
  const [intakeRefresh, setIntakeRefresh] = useState(0)
  const reload = () => setRevision(v => v + 1)
  const detail = hash.startsWith('#repositories/')
  useEffect(() => {
    const onFocus = () => setRevision(v => v + 1)
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [])
  useEffect(() => {
    const controller = new AbortController()
    updateRead({ type: 'start' })
    read<Remotes>(base, {signal: controller.signal}).then(result => {
      if (!controller.signal.aborted) updateRead({ type: 'success', value: {
        ...result, repositories: result.repositories ?? [], projects: result.projects ?? [],
      } })
    }).catch(error => { if (!controller.signal.aborted) updateRead({ type: 'failure', error }) })
    return () => controller.abort()
  }, [revision, refreshVersion, updateRead])
  useEffect(() => {
    const now = Date.now()
    let delay = index?.planningRefreshAfterMs ?? Infinity
    for (const project of index?.projects ?? []) {
      if (project.state !== 'active') continue
      const {rfc, planning} = project
      if (['queued', 'running', 'stopping'].includes(rfc?.state ?? '') ||
        ['preparing_contract', 'preparing_plan', 'start_authorized'].includes(planning?.state ?? '')) {
        delay = Math.min(delay, 2000)
      }
      if (rfc?.canDecide && rfc.decisionDeadline) {
        const at = Date.parse(rfc.decisionDeadline)
        if (at > now) delay = Math.min(delay, at - now)
      }
    }
    if (!Number.isFinite(delay)) return
    const timer = window.setTimeout(() => setRevision(value => value + 1), Math.min(delay, 2_147_483_647))
    return () => window.clearTimeout(timer)
  }, [index])
  useEffect(() => {
    onRFCDecisions?.(index?.projects.filter(p => p.state === 'active' && (p.rfc?.canDecide || planningPending(p.planning))).length ?? 0)
  }, [index, onRFCDecisions])
  const back = <a className="justify-self-start text-sm text-cyan-os underline" href="#projects">{t('Back to all projects', 'プロジェクト一覧に戻る')}</a>
  const sources = new Map<string, RemoteProject>()
  const readableRepos = new Set(index?.repositories.map(r => r.repositoryId))
  if (renderWorkCards && index) {
    const visibleWork = new Set(legacyProjects.map(p => p.id))
    for (const p of index.projects) {
      if (p.state === 'active' && p.legacyProjectId && visibleWork.has(p.legacyProjectId) && readableRepos.has(p.repositoryId)) {
        sources.set(p.legacyProjectId, p)
      }
    }
  }
  const remoteProjects = index?.projects ?? []
  const active = remoteProjects.filter(p => p.state === 'active')
  const history = remoteProjects.filter(p => p.state === 'unlinked').sort((a, b) => b.generation - a.generation)
  const activeWork = new Set(active.map(p => p.legacyProjectId))
  const archivedWork = new Set(history.flatMap(p => p.legacyProjectId && !activeWork.has(p.legacyProjectId) ? [p.legacyProjectId] : []))
  const standalone = renderWorkCards ? active.filter(p => !p.legacyProjectId || sources.get(p.legacyProjectId) !== p) : []
  const repoCard = (p: RemoteProject, restore = false) => <RepositoryCard key={remoteLink(p)} project={p}
    canRead={readableRepos.has(p.repositoryId)} t={t}
    restore={restore && <ProjectVisibilityAction project={remoteVisibilityKey(p, legacyProjects)} visibility={visibility} t={t} />}
  />
  function cards(showHidden: boolean) {
    const work = renderWorkCards?.(sources, showHidden, archivedWork) ?? []
    const repos = standalone.filter(p => visibility.hidden.has(remoteVisibilityKey(p, legacyProjects)) === showHidden)
    return [...work, ...repos.map(p => repoCard(p, showHidden))]
  }
  const activeCards = cards(false)
  const hiddenCards = cards(true)
  const hiddenTotal = hiddenDecisions + standalone.filter(p => (p.rfc?.canDecide || planningPending(p.planning)) && visibility.hidden.has(remoteVisibilityKey(p, legacyProjects))).length
  const projectGrid = 'project-grid grid min-w-0 gap-3 md:grid-cols-2'
  const showFeedback = detail || !(error instanceof ApiError && error.status === 404)
  const feedback = showFeedback ? <ReadFeedback state={reading} onRetry={reload} t={t} /> : null
  const overview = (content?: ReactNode, actions?: ReactNode) => activeCards.length || hiddenCards.length || (showFeedback && (reading.loading || error != null)) || content || actions
    ? <div className="grid min-w-0 gap-3" data-testid={index ? 'remote-projects' : undefined}>
      {feedback}
      {actions}
      {activeCards.length > 0 && <div className={projectGrid} data-testid="active-projects">{activeCards}</div>}
      {hiddenCards.length > 0 && <details className={panel} data-testid="hidden-projects">
        <summary className="cursor-pointer font-semibold">
          {t('Hidden projects', '非表示のプロジェクト')} <span className="text-sm font-normal text-soft">({hiddenCards.length})</span>
          {hiddenTotal > 0 && <span className="ml-2 inline-block whitespace-nowrap text-sm font-normal text-amber-os">
            {t('Awaiting your decision', '自分の判断待ち')} {hiddenTotal}{t('', '件')}
          </span>}
        </summary>
        <p className="mt-2 text-sm text-soft">{t('Work and decisions continue while hidden.', '非表示の間も、作業と判断は続きます。')}</p>
        <div className={projectGrid + ' mt-3'}>{hiddenCards}</div>
      </details>}
      {content}
    </div>
    : null
  if (!index) return detail || !renderWorkCards ? <>{detail && back}{feedback}</> : overview()
  if (legacyId) {
    const linked = index.projects.filter(p => p.legacyProjectId === legacyId)
    return linked.length ? <div className={panel}>{feedback}<h2 className="font-semibold">{t('Linked repositories', '紐付け先')}</h2>
      {linked.map(p => <div className="mt-2 grid gap-1" key={remoteLink(p)}>
        <RepositoryLink project={p} />
        <p className="rdad-meta text-sm text-soft"><span>{t('Generation', '世代')} {p.generation}</span>{statusOf(p,readableRepos.has(p.repositoryId),t) || null}</p>
      </div>)}</div> : null
  }
  if (detail) {
    const [path, query] = hash.split('?')
    const requested = new URLSearchParams(query).get('request')
    const p = index.projects.find(project => remoteLink(project) === path)
    if (!p) return <>{back}<p role="alert">{t('This generation is unavailable.', 'この世代は閲覧できません。')}</p></>
    const repo = index.repositories.find(r => r.repositoryId === p.repositoryId)
    const rfc = p.rfc
    const planningRequest = requested && (requested.startsWith('contract-') || requested.startsWith('plan-'))
    const currentGate = [p.planning?.contract, p.planning?.plan].find(gate => gate?.requestId === requested)
    const current = p.state === 'active' && (currentGate?.canDecide || rfc?.canDecide && rfc.version && requested === 'rfc-' + rfc.version ||
      rfc?.state === 'stopped' && rfc.canRestart && rfc.executionTarget && requested === 'rfc-stop-' + rfc.executionTarget)
    if (requested && !current) {
      let message = t('This request is no longer available.', 'この依頼は現在操作できません。')
      if (planningRequest && p.planning && p.state === 'active') {
        if (currentGate?.decision) message = t('A decision has been recorded.', '判断済みです。')
        else if (currentGate && Date.parse(currentGate.expires) <= Date.now()) message = t('The request has expired.', 'この依頼は期限切れです。')
        else if (p.planning.history?.some(gate => gate.requestId === requested))
          message = t('This request has been replaced.', 'この依頼は新しい版に更新されました。')
      } else if (!planningRequest && rfc && p.state === 'active') {
        const currentVersion = rfc.version && requested === 'rfc-' + rfc.version
        const currentStop = rfc.executionTarget && requested === 'rfc-stop-' + rfc.executionTarget
        if (currentVersion && rfc.decision) message = rfcLabel(rfc.state, t)
        else if ((currentVersion || currentStop) && rfc.decisionDeadline && Date.parse(rfc.decisionDeadline) <= Date.now())
          message = t('The request has expired.', 'この依頼は期限切れです。')
        else if ((rfc.version || rfc.executionTarget) && !currentVersion && !currentStop)
          message = t('This request has been replaced.', 'この依頼は新しい版に更新されました。')
      }
      return <>{back}<p role="status">{message}</p>
        {repo && <a href={remoteLink(p)} className={primary}>{t('Open project', 'プロジェクトを開く')}</a>}</>
    }
    const linkedProject = legacyProjects.find(project => project.id === p.legacyProjectId)
    const showGeneration = p.generation > 1 || p.state === 'unlinked'
    const statusInPanel = p.state === 'active' && (p.pending || repo && (p.planning || p.rfc?.state))
    const status = statusInPanel ? '' : statusOf(p, !!repo, t)
    return <section className="grid min-w-0 gap-4" data-testid="remote-project-detail">
      <div className="flex flex-wrap items-center justify-between gap-2">{back}
        <button type="button" className={button} onClick={() => { setIntakeRefresh(value => value + 1); reload() }}>{t('Refresh', '更新')}</button>
      </div>
      {feedback}
      <header className={wrap}><h1 className="text-2xl font-semibold">{p.name}</h1>
        {p.name !== p.fullName && <p className="mt-1 text-sm text-soft">{p.fullName}</p>}
        {(showGeneration || status) && <p className="rdad-meta mt-1 text-sm text-soft">
          {showGeneration && <span>{t('Generation', '紐付け世代')} {p.generation}</span>}{status && <span>{status}</span>}
        </p>}
        {p.state === 'active' && repo && !p.legacyProjectId && !p.pending && !p.rfc?.state && <p className="mt-1 text-sm text-soft">
          {t('The phase plan has not been set up.', 'Phase の計画は未設定です。')}
        </p>}
      </header>
      {p.legacyProjectId && <a className={primary} href={'#projects/' + encodeURIComponent(p.legacyProjectId)}>{t('Work and decisions', '作業と判断履歴')}{linkedProject && ' (' + linkedProject.name + ')'}</a>}
      {p.planning && (!requested || !!planningRequest) && <RemotePlanning planning={p.planning} only={requested}
        save={async (operation, action) => {
          try {
            await post(encodeURIComponent(p.id) + '/planning/' + operation, {generation: p.generation, ...action})
            if (requested) window.location.hash = remoteLink(p)
          } finally { reload() }
        }} t={t} />}
      {p.rfc?.state && !planningRequest && <RemoteRFC compact={!!p.planning} key={p.rfc.version || p.rfc.executionTarget} rfc={p.rfc} source={p.goals.find(goal => goal.operationId === p.rfc?.sourceOperation)?.issue}
        save={async (action, reason) => {
          try { await post(encodeURIComponent(p.id) + '/rfc/decide', {generation: p.generation, version: p.rfc?.version, action, reason}) }
          finally { reload() }
        }} stop={async reason => {
          await post(encodeURIComponent(p.id) + '/rfc/stop', {generation: p.generation, executionId: p.rfc?.executionTarget, reason})
          reload()
        }} restart={async () => {
          await post(encodeURIComponent(p.id) + '/rfc/restart', {generation: p.generation, executionId: p.rfc?.executionTarget})
          reload()
        }} t={t} />}
      <GitHubNotification notification={p.notification} t={t} />
      {p.state === 'active' && !p.planningReviewer && !requested && <IssueActions key={p.id + '/' + p.generation} p={p} repo={repo} login={login} refreshVersion={intakeRefresh} changed={reload} t={t} />}
      {!p.planningReviewer && <IssueInputs project={p} canRead={!!repo} t={t} />}
      {p.state === 'active' && <section className={panel} aria-label={t('Project list visibility', '一覧への表示')}>
        <p className="text-sm text-soft">{t('This setting applies to this browser.', 'このブラウザにのみ適用されます。')}</p>
        <ProjectVisibilityAction project={remoteVisibilityKey(p, legacyProjects)} visibility={visibility} returnToList t={t} />
      </section>}
      {p.state === 'active' && !p.planningReviewer && <Unlink p={p} changed={reload} t={t} />}
      {p.state === 'unlinked' && repo?.canLink && <a className={primary} href="#projects">{t('Relink from the project list', '一覧から新しい世代で登録')}</a>}
    </section>
  }
  if (!index.projects.length && !index.repositories.length) return overview(emptyLocal
    ? <p className={panel}>{t('No projects or repositories available. Ask your operator to check project permissions and Git host access.', '利用できるプロジェクトやリポジトリがありません。運用担当者に権限と Git ホストの設定を確認してください。')}</p>
    : null)
  return overview(history.length > 0 && <details className={panel} data-testid="project-registration-history">
    <summary className="cursor-pointer font-semibold">{t('Registration history', '登録履歴')} <span className="text-sm font-normal text-soft">({history.length})</span></summary>
    <div className={projectGrid + ' mt-3'}>{history.map(p => repoCard(p))}</div>
  </details>, index.repositories.some(repo => repo.canLink) && <NewProject index={index} login={login} legacy={legacyProjects.filter(p => p.owner?.toLowerCase() === login.toLowerCase())} changed={reload} t={t} />)
}
