import { useEffect, useState } from 'react'
import { ArrowLeft, ArrowRight, RefreshCw } from 'lucide-react'
import RdadPage from './RdadPage'
import RemoteProjects, { RepositoryLink, RepositoryStatus } from './RemoteProjects'
import type { RemoteProject } from './RemoteProjects'
import WorkRecovery from './WorkRecovery'
import { ExecutionSummary } from './ExecutionPlan'
import { evidenceRecoveryStep, executionLink, proposalLink, recoveryReason, revisionLinkLabel, signedEvidenceUnavailable, waitingForAgent } from './recoveryState'
import type { RecoveryFields, RevisionLink } from './recoveryState'
import { ApiError, explain, read } from './rdadApi'
import type { Language, T } from './rdadApi'

type ProjectChoice = { id: string; name: string }
type DecisionLink = { wp: string; requestId: string; expires: string }
type Project = ProjectChoice & RecoveryFields & {
  owner?: string
  hasPendingRecovery?: boolean
  proposalReviews?: string[]
  preparedPlans?: string[]
  planApprovals?: { wp: string; revisionDigest: string; expires: string }[]
  revisionLinks?: RevisionLink[]
  phase: string
  status: 'not_started' | 'in_progress' | 'decision_required' | 'stopped' | 'complete' | 'unavailable'
  completed: number
  total: number
  currentWP?: string
  reason?: string
  nextActor?: string
  canStart: boolean
  remoteHistoryOnly?: boolean
  decisions: DecisionLink[]
}
type Index = { projects: Project[]; candidates: ProjectChoice[] }

const button = 'inline-flex min-h-10 items-center justify-center gap-2 rounded-os border border-line bg-panel-2 px-3 text-sm font-medium hover:border-cyan-os disabled:opacity-50'
const primary = button + ' border-cyan-os/50 text-cyan-os'
const panel = 'min-w-0 rounded-os border border-line bg-panel p-4'

function projectLink(id: string, requestId?: string) {
  const detail = '#projects/' + encodeURIComponent(id)
  return requestId ? detail + '?' + new URLSearchParams({ request: requestId }) : detail
}

function projectRoute(hash: string) {
  const [path, query] = hash.split('?')
  const match = /^#projects\/([^/]+)$/.exec(path)
  const params = new URLSearchParams(query)
  return { id: match?.[1], request: params.get('request') ?? undefined, proposal: params.get('proposal') ?? undefined, target: params.get('target') ?? undefined, draftOnly: params.get('view') === 'draft', execution: params.get('execution') ?? undefined, revision: params.get('revision') ?? undefined }
}

function stage(project: Project, t: T) {
  switch (project.status) {
    case 'not_started': return project.remoteHistoryOnly ? t('Previous registration', '以前の登録履歴') : t('Not started', '開始前')
    case 'in_progress': return t('In progress', '進行中')
    case 'decision_required': return project.decisions.length || project.proposalReviews?.length || project.planApprovals?.length
      ? t('Your decision needed', 'あなたの判断待ち') : t('Awaiting a decision', '判断待ち')
    case 'stopped': return t('Stopped', '停止')
    case 'complete': return t('Complete', '完了')
    case 'unavailable': return t('Status unavailable', '取得失敗')
  }
}

function currentPlan(project: Project) {
  const plan = project.planRevision
  if (!plan || plan.wp !== project.currentWP || plan.status === 'resumed') return
  if (!plan.approvedAt || project.revisionLinks?.some(link => link.wp === plan.wp && link.revisionDigest === plan.revisionDigest)) return plan
}

function nextStep(project: Project, login: string, t: T) {
  if (project.remoteHistoryOnly) return t('Open the GitHub repository in the project list to check its link and source issues.', '一覧の GitHub リポジトリから、現在の紐付けと着手元の Issue を確認してください。')
  if (project.status === 'stopped' && project.reason === signedEvidenceUnavailable) {
    return evidenceRecoveryStep(project.owner || project.nextActor || '', login, t)
  }
  if (currentPlan(project) && !project.decisions.length) return ''
  const actor = project.nextActor || t('the project owner', 'プロジェクトオーナー')
  switch (project.status) {
    case 'not_started': return project.canStart
      ? t('Open this project to start its phase.', 'プロジェクトを開いて Phase を開始してください。')
      : t('Waiting for ' + actor + ' to start the phase.', actor + ' が Phase を開始するのを待っています。')
    case 'decision_required':
      if (project.decisions.length || project.proposalReviews?.length || project.planApprovals?.length) return ''
      return t(actor + ' will decide.', actor + ' が判断します。')
    case 'stopped': {
      if (project.stopId || (project.recoveryRequest && !project.planRevision?.approvedAt)) return ''
      const mine = actor.toLowerCase() === login.toLowerCase()
      const recovery = stoppedWorkGuidance(project.reason ?? '', actor, t)
      if (recovery) return recovery + (mine ? t(' You own this step.', 'あなたがこのプロジェクトの再開担当です。')
        : t(' You (' + login + ') can wait for the owner.', 'あなた（' + login + '）はオーナーの対応を待ってください。'))
      return mine ? t('Review the stop reason and recovery instructions.', '停止理由と再開条件を確認してください。')
        : t('Waiting for ' + actor + ' to review the stop reason.', actor + ' が停止理由を確認するのを待っています。')
    }
    case 'in_progress': return t('ARUN is working. No action needed.', 'ARUN が作業中です。対応は不要です。')
    case 'complete': return ''
    case 'unavailable': return t('Refresh to check again. Contact your operator if this continues.', '再取得してください。取得できない場合は運用担当者に連絡してください。')
  }
}

function stoppedWorkGuidance(reason: string, owner: string, t: T) {
  const engine = /^execution adapter unavailable: (.+)$/.exec(reason)?.[1]
  if (engine && engine !== 'native' && engine !== 'codex') {
    return t('This server cannot run the planned engine “' + engine + '”. Work can start under a revised plan once ' + owner +
      ' approves an available execution engine.',
      '計画が指定する「' + engine + '」をこのサーバーでは実行できません。利用できる実行環境を指定した計画を ' +
      owner + ' が承認すると、その計画で作業を開始できます。')
  }
  if (engine || /^(no worker for required OS|missing capability|isolated Native worker unavailable)/.test(reason)) {
    return t('The execution environment must meet the approved requirements. ' + owner + ' can recheck dispatch once it is ready.',
      '計画の指定を満たす実行環境が必要です。環境が整った後、' + owner + ' が実行担当に依頼できるか再確認できます。')
  }
  return ''
}

function Registration({ candidates, onRegistered, t }: { candidates: ProjectChoice[]; onRegistered: () => void; t: T }) {
  const [selected, setSelected] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>(null)
  const choice = candidates.find(item => item.id === selected) ?? candidates[0]
  if (!choice) return null
  return <form className={panel + ' flex flex-wrap items-end gap-3'} onSubmit={async event => {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      await read('projects', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ id: choice.id }) })
      onRegistered()
    } catch (err) { setError(err) }
    finally { setBusy(false) }
  }}>
    <label className="grid min-w-0 flex-1 gap-1 text-sm text-soft">{t('Available repository and plan', '登録できるリポジトリと計画')}
      <select data-testid="project-choice" className="min-h-10 w-full rounded-os border border-line bg-void px-2 text-ink"
        value={choice.id} onChange={event => setSelected(event.target.value)} disabled={busy}>
        {candidates.map(item => <option value={item.id} key={item.id}>{item.name}</option>)}
      </select>
    </label>
    <button data-testid="project-register" className={button} disabled={busy}>{t('Register project', 'プロジェクトを登録')}</button>
    {error != null && <p role="alert" className="w-full text-red-os">{explain(error, t)}</p>}
  </form>
}

function ProjectCard({ project, source, login, onRefresh, t }: {
  project: Project; source?: RemoteProject; login: string; onRefresh: (message: string) => void; t: T
}) {
  const next = nextStep(project, login, t)
  const recoveryWP = project.currentWP || project.recoveryRequest?.wp
  const firstPlan = project.planApprovals?.length === 1 && !project.decisions.length && !project.proposalReviews?.length ? project.planApprovals[0] : undefined
  const combined = project.planRevision && project.planRevision.wp === recoveryWP && project.recoveryRequest?.id === project.planRevision.requestId &&
    (!project.stopId || project.stopId === project.planRevision.stopId)
  const links = project.revisionLinks ?? []
  const visibleLinks = links.filter(link => link.status !== 'result' ||
    !project.decisions.some(d => d.wp === link.wp && d.requestId === link.requestId))
  const activePlan = currentPlan(project)
  const prepared = (project.preparedPlans ?? (recoveryWP && project.recoveryRequest?.wp === recoveryWP &&
    project.recoveryRequest.stopId === project.stopId && project.recoveryRequest.preparation?.status === 'draft' ? [recoveryWP] : []))
    .filter(wp => !project.planApprovals?.some(item => item.wp === wp) && !links.some(link => link.wp === wp) &&
      !(project.planRevision?.wp === wp && project.planRevision.approvedAt))
  return <article data-testid="project-card" data-project-id={project.id} className={panel + ' grid content-start gap-3'}>
    <div className="grid min-w-0 gap-1">
      {source && <p className="text-sm font-semibold"><RepositoryLink project={source} /></p>}
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="min-w-0 break-words text-lg font-semibold">
          <a data-testid="project-open" className="inline-flex items-center gap-2 hover:text-cyan-os" href={firstPlan ? executionLink(project.id, firstPlan.wp, firstPlan.revisionDigest) : projectLink(project.id)}>
            {project.name}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
          </a>
        </h2>
        <span className={project.status === 'in_progress' || project.status === 'complete' ? 'text-sm text-soft' : 'text-sm text-amber-os'}>{stage(project, t)}</span>
      </div>
      {source && <RepositoryStatus project={source} canRead t={t} />}
    </div>
    {!!project.planApprovals?.length && <ul className="grid gap-2">{project.planApprovals.map(plan => <li key={plan.wp}>
      <a data-testid="project-plan-approval" className={button + ' border-amber-os/60 text-amber-os'} href={executionLink(project.id, plan.wp, plan.revisionDigest)}>
        {t('Review the plan and resumption approval', '改訂計画を確認して再開を判断')} · {plan.wp}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
      </a></li>)}</ul>}
    {project.status !== 'unavailable' && project.status !== 'not_started' && <p className="text-sm text-soft">
      <span title={t('Completed work you can view', '閲覧できる作業の完了数')}>{t('Completed', '完了')} {project.completed} / {project.total}</span>
      {project.currentWP && <> · {project.currentWP}</>}
    </p>}
    {next && <p className="text-sm">{next}</p>}
    {project.reason && <p className="break-words text-sm text-soft">{recoveryReason(project.reason, t)}</p>}
    {activePlan && <ExecutionSummary plan={activePlan} owner={project.owner || ''} login={login} t={t} />}
    {combined && project.recoveryRequest?.preparation?.status === 'draft' && !project.planApprovals?.length && !project.planRevision?.approvedAt && <p data-testid="plan-draft-status" data-status="draft" className="text-sm">{t('Draft received from the recovery agent.', '復旧エージェントから改訂案が届きました。')}</p>}
    {project.currentWP && recoveryWP && !combined && <WorkRecovery key={recoveryWP + '/' + (project.stopId ?? '')} projectId={project.id}
      wp={recoveryWP} recovery={project} owner={project.owner || project.nextActor || t('the project owner', 'プロジェクトオーナー')}
      login={login} compact canReviewProposal={!!project.proposalReviews?.includes(recoveryWP)} onRefresh={onRefresh} t={t} />}
    {visibleLinks.length > 0 && <ul className="grid gap-2">{visibleLinks.map(link => <li key={link.wp}>
      <a data-testid={link.status === 'result' ? 'project-plan-result' : link.status === 'blocked' ? 'project-plan-blocked' : 'project-plan-wait'}
        className={primary} href={executionLink(project.id, link.wp, link.revisionDigest)}>
        {revisionLinkLabel(link.status, t)} · {link.wp}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
      </a></li>)}</ul>}
    {prepared.length > 0 && <ul className="grid gap-2">{prepared.map(wp => <li key={wp}>
      <a data-testid="project-plan-draft" className={primary} href={proposalLink(project.id, wp, project.recoveryRequest, true)}>
        {t('Read the revised plan draft', '改訂案の本文を確認')} · {wp}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
      </a></li>)}</ul>}
    {!!project.proposalReviews?.length && <ul className="grid gap-2">{project.proposalReviews.map(wp => <li key={wp}>
      <a data-testid="project-proposal-review" className={primary} href={proposalLink(project.id, wp, project.recoveryRequest)}>
        {t('Review proposal', '変更案を確認')} · {wp}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
      </a>
    </li>)}</ul>}
    {project.decisions.length > 0 && <ul className="grid gap-2">{project.decisions.map(decision => <li key={decision.requestId}>
      <a data-testid="project-decision" className={primary} href={projectLink(project.id, decision.requestId)}>
        {t('Review artifact', '成果物を確認')} · {decision.wp}<ArrowRight aria-hidden="true" className="size-4 shrink-0" />
      </a>
    </li>)}</ul>}
  </article>
}

function ProjectWorkspace({ language, login, hash }: { language: Language; login: string; hash: string }) {
  const t: T = (en, ja) => language === 'ja' ? ja : en
  const route = projectRoute(hash)
  const [index, setIndex] = useState<Index | null>(null)
  const [notice, setNotice] = useState('')
  const [failure, setFailure] = useState<unknown>(null)
  const [revision, setRevision] = useState(0)
  const [remoteRefresh, setRemoteRefresh] = useState(0)
  function refresh() {
    setIndex(null)
    setFailure(null)
    setRevision(value => value + 1)
  }
  function afterAction(message: string) {
    setNotice(message)
    refresh()
  }
  useEffect(() => {
    const controller = new AbortController()
    read<Index>('projects', { signal: controller.signal }).then(value => {
      if (!controller.signal.aborted) setIndex(value)
    }).catch(err => {
      if (!controller.signal.aborted) { setIndex(null); setFailure(err) }
    })
    return () => controller.abort()
  }, [revision])
  useEffect(() => {
    if (!index || hash.startsWith('#repositories/')) return
    const now = Date.now()
    const visible = route.id ? index.projects.filter(project => encodeURIComponent(project.id) === route.id) : index.projects
    const pending = visible.some(project => project.status !== 'complete' && (
      project.hasPendingRecovery || currentPlan(project)?.status === 'ready' || !!project.planApprovals?.length ||
      project.revisionLinks?.some(link => link.status !== 'blocked') || waitingForAgent(project.recoveryRequest, project.stopId)))
    const polling = pending ? window.setTimeout(() => setRevision(value => value + 1), 4000) : undefined
    const deadlines = visible.flatMap(project => [...project.decisions, ...(project.planApprovals ?? [])].map(decision => Date.parse(decision.expires)))
    const next = Math.min(...deadlines.filter(time => time > now))
    const timer = Number.isFinite(next) ? window.setTimeout(refresh, Math.min(next - now + 1, 2147483647)) : undefined
    if (!route.id) window.addEventListener('focus', refresh)
    return () => { window.clearTimeout(polling); window.clearTimeout(timer); window.removeEventListener('focus', refresh) }
  }, [index, route.id, hash])

  const back = <a data-testid="projects-back" href="#projects" className="inline-flex items-center gap-1 text-sm text-cyan-os hover:underline">
    <ArrowLeft aria-hidden="true" className="size-4" />{t('All projects', 'プロジェクト一覧に戻る')}</a>
  if (failure != null) return <>{route.id && back}<div role="alert">{explain(failure, t)}
    <button type="button" className={button + ' ml-2'} onClick={refresh}>{t('Refresh', '再取得')}</button>
    {failure instanceof ApiError && failure.status === 401 && <a href="/auth/login" className="ml-2 underline">{t('Sign in', 'サインイン')}</a>}</div></>
  if (!index) return <>{route.id && back}<p role="status">{t('Loading projects…', 'プロジェクトを読み込み中…')}</p></>
  const projects = index.projects.map(project => ({ ...project,
    decisions: project.decisions.filter(decision => Date.parse(decision.expires) > Date.now()),
    planApprovals: project.planApprovals?.filter(item => Date.parse(item.expires) > Date.now()) }))
  const remotes = { t, login, hash, legacyProjects: projects, refreshVersion: remoteRefresh, emptyLocal: !projects.length && !index.candidates.length }
  if (hash.startsWith('#repositories/')) return <RemoteProjects {...remotes} />
  if (route.id) {
    const project = projects.find(item => encodeURIComponent(item.id) === route.id)
    if (!project) return <>{back}<p role="alert">{t('This project is unavailable to you.', 'このプロジェクトは閲覧できません。')}</p></>
    const next = nextStep(project, login, t)
    const focused = !!(route.execution || route.proposal)
    return <section data-testid="project-detail" data-project-id={project.id} className="grid min-w-0 gap-4">
      <nav className="flex flex-wrap items-center gap-x-4 gap-y-1">{back}
        {focused && <a className="text-sm text-cyan-os underline" href={projectLink(project.id)}>{t('View project work', 'プロジェクトの作業を表示')}</a>}
      </nav>
      {!focused && <div>
        <h1 className="break-words text-2xl font-semibold">{project.name}</h1>
        <p className="mt-1 text-sm text-soft">{stage(project, t)}{project.status !== 'not_started' && next && <> · {next}</>}</p>
      </div>}
      {!focused && !!project.planApprovals?.length && <div className="flex flex-wrap gap-2">{project.planApprovals.map(item =>
        <a key={item.wp} data-testid="project-plan-approval" className={button + ' border-amber-os/60 text-amber-os'}
          href={executionLink(project.id, item.wp, item.revisionDigest)}>{t('Review the plan and resumption approval', '改訂計画を確認して再開を判断')} · {item.wp}</a>
      )}</div>}
      {notice && <p role="status" className="text-sm">{notice}</p>}
      {!focused && !route.request && <RemoteProjects {...remotes} legacyId={project.id} />}
      <RdadPage language={language} projectId={project.id} initialRequestId={route.request} initialProposalWP={route.proposal} initialProposalTarget={route.target} draftOnly={route.draftOnly} executionWP={route.execution} selectedRevision={route.revision} revisionLinks={project.revisionLinks} proposalReviews={project.proposalReviews} canStart={project.canStart}
        remoteHistoryOnly={project.remoteHistoryOnly}
        projectName={project.name} owner={project.owner || project.nextActor} myDecisions={project.decisions} onProjectRefresh={afterAction} />
    </section>
  }
  const count = projects.reduce((sum, project) => sum + project.decisions.length, 0)
  const approvals = projects.reduce((sum, project) => sum + (project.planApprovals?.length ?? 0), 0)
  const proposals = projects.reduce((sum, project) => sum + (project.proposalReviews?.length ?? 0), 0)
  return <section data-testid="project-list" className="grid min-w-0 gap-4">
    <div className="flex flex-wrap items-start justify-between gap-2">
      <div><h1 className="text-2xl font-semibold">{t('Projects', 'プロジェクト一覧')}</h1>
        <p className="mt-2 flex flex-wrap gap-x-2 text-soft">
          <span>{t('Awaiting your decision', '自分の判断待ち')}</span>
          <span>{(approvals > 0 || proposals > 0) && t('Artifacts ', '成果物 ')}<strong data-testid="my-decision-count" className="text-ink">{count}</strong>{t('', '件')}</span>
          {approvals > 0 && <span>{t('Restart plans ', '再開計画 ')}<strong data-testid="my-plan-approval-count" className="text-ink">{approvals}</strong>{t('', '件')}</span>}
          {proposals > 0 && <span>{t('Proposals ', '変更案 ')}<strong data-testid="my-proposal-count" className="text-ink">{proposals}</strong>{t('', '件')}</span>}
          {projects.some(project => project.status === 'unavailable') && <span>({t('available projects only', '取得できたプロジェクトのみ')})</span>}
        </p>
      </div>
      <button type="button" className={button} onClick={() => { refresh(); setRemoteRefresh(v => v + 1) }}><RefreshCw aria-hidden="true" className="size-4" />{t('Refresh', '更新')}</button>
    </div>
    {notice && <p role="status" className="text-sm">{notice}</p>}
    {!projects.length && index.candidates.length > 0 && <p className={panel}>{t('Choose a repository and plan below to register your first project.', 'リポジトリと計画を選んで最初のプロジェクトを登録してください。')}</p>}
    <RemoteProjects {...remotes} renderWorkList={sources => projects.length > 0 &&
      <div className="grid min-w-0 gap-3 md:grid-cols-2">{projects.map(project =>
        <ProjectCard key={project.id} project={project} source={sources.get(project.id)} login={login} onRefresh={afterAction} t={t} />
      )}</div>} />
    <Registration candidates={index.candidates} onRegistered={refresh} t={t} />
  </section>
}

export default function ProjectsPage({ language, login }: { language: Language; login: string }) {
  const [hash, setHash] = useState(() => window.location.hash)
  useEffect(() => {
    const change = () => setHash(window.location.hash)
    window.addEventListener('hashchange', change)
    return () => window.removeEventListener('hashchange', change)
  }, [])
  return <ProjectWorkspace key={hash} language={language} login={login} hash={hash} />
}
