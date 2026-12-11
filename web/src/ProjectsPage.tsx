import { GitHubNotification } from './GitHubNotification'
import type { NotificationStatus } from './GitHubNotification'
import ReadFeedback from './ReadFeedback'
import { useReadState } from './readState'
import { useEffect, useState } from 'react'
import { ArrowLeft, RefreshCw } from 'lucide-react'
import RdadPage from './RdadPage'
import RemoteProjects, { RepositoryAction, RepositoryLink, RepositoryStatus } from './RemoteProjects'
import type { RemoteProject } from './RemoteProjects'
import { ProjectVisibilityAction } from './ProjectVisibility'
import { useProjectVisibility, workVisibilityKey } from './useProjectVisibility'
import type { ProjectVisibility } from './useProjectVisibility'
import WorkRecovery from './WorkRecovery'
import { ExecutionSummary } from './ExecutionPlan'
import { evidenceRecoveryStep, executionLink, pendingWorker, proposalLink, recoveryReason, revisionLinkLabel, signedEvidenceUnavailable, waitingForAgent } from './recoveryState'
import type { RecoveryFields, RevisionLink } from './recoveryState'
import { explain, read } from './rdadApi'
import type { Language, T } from './rdadApi'

type WorkStatus = 'not_started' | 'pending' | 'in_progress' | 'awaiting_proposal' | 'decision_required' | 'stopping' | 'stopped' | 'complete'
type ProjectChoice = { id: string; name: string }
type DecisionLink = { wp: string; requestId: string; expires: string }
type Project = ProjectChoice & RecoveryFields & {
  notification?: NotificationStatus
  owner?: string
  hasPendingRecovery?: boolean
  hasPendingProposal?: boolean
  preparingProposal?: boolean
  proposalReviews?: string[]
  preparedPlans?: string[]
  planApprovals?: { wp: string; revisionDigest: string; expires: string }[]
  revisionLinks?: RevisionLink[]
  phase: string
  status: 'not_started' | 'in_progress' | 'decision_required' | 'stopping' | 'stopped' | 'complete' | 'unavailable'
  completed: number
  total: number
  work?: { id: string; status: WorkStatus }[]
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
  return { id: match?.[1], stop: params.get('stop') ?? undefined, request: params.get('request') ?? undefined, proposal: params.get('proposal') ?? undefined, target: params.get('target') ?? undefined, draftOnly: params.get('view') === 'draft', execution: params.get('execution') ?? undefined, revision: params.get('revision') ?? undefined }
}

function awaitingUsageReconciliation(project: Project) {
  return project.status === 'stopped' && project.reason === 'registered worker stopped; reconcile outstanding usage before reassignment'
}

function stage(project: Project, t: T) {
  switch (project.status) {
    case 'not_started': return project.remoteHistoryOnly ? t('Previous registration', '以前の登録履歴') : t('Not started', '開始前')
    case 'in_progress': return project.preparingProposal ? t('Preparing a change', '変更案を準備中') : t('In progress', '進行中')
    case 'decision_required': return project.decisions.length || project.proposalReviews?.length || project.planApprovals?.length
      ? t('Your decision needed', 'あなたの判断待ち') : t('Awaiting a decision', '判断待ち')
    case 'stopping': return t('Checking worker shutdown', '停止確認中')
    case 'stopped': return awaitingUsageReconciliation(project)
      ? t('Stopped: awaiting usage reconciliation', '停止：利用量の照合待ち') : t('Stopped', '停止')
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
  if (project.remoteHistoryOnly) return t('See source issues in the repository.', '起点 Issue はリポジトリで確認できます。')
  if (awaitingUsageReconciliation(project)) {
    const actor = project.owner || project.nextActor
    if (actor && actor.toLowerCase() === login.toLowerCase()) {
      return t('Reconcile the outstanding usage. Work can restart only after reconciliation is complete.',
        'あなたが利用量を照合します。照合が済んでから再開できます。')
    }
    const owner = actor || t('The project owner', 'プロジェクトオーナー')
    return t(owner + ' reconciles the outstanding usage. Work can restart only after reconciliation is complete.',
      owner + 'が利用量を照合します。照合が済んでから再開できます。')
  }
  if (project.status === 'stopped' && project.reason === signedEvidenceUnavailable) {
    return evidenceRecoveryStep(project.owner || project.nextActor || '', login, t)
  }
  if (project.status === 'stopping') return t('ARUN checks worker termination and settles usage.', 'ARUN がワーカーの終了と費用を照合します。')
  if (currentPlan(project) && !project.decisions.length) return ''
  const actor = project.nextActor || t('the project owner', 'プロジェクトオーナー')
  switch (project.status) {
    case 'not_started': return project.canStart
      ? t('Open this project to start its phase.', 'プロジェクトを開いて Phase を開始してください。')
      : t(actor + ' starts the phase.', actor + ' が Phase を開始します。')
    case 'decision_required':
      if (project.decisions.length || project.proposalReviews?.length || project.planApprovals?.length) return ''
      return t(actor + ' will decide.', actor + ' が判断します。')
    case 'stopped': {
      if (project.stopId || (project.recoveryRequest && !project.planRevision?.approvedAt)) return ''
      const mine = actor.toLowerCase() === login.toLowerCase()
      const recovery = stoppedWorkGuidance(project.reason ?? '', mine ? t('you', 'あなた') : actor, t)
      if (recovery) return recovery
      return mine ? t('Review the stop reason and recovery instructions.', '停止理由と再開条件を確認してください。')
        : t(actor + ' will review the stop reason.', actor + ' が停止理由を確認します。')
    }
    case 'in_progress': return pendingWorker(project.reason) ? '' : t('ARUN is working.', 'ARUN が作業中です。')
    case 'complete': return ''
    case 'unavailable': return t('Refresh to check again. Contact your operator if this continues.', '再取得してください。取得できない場合は運用担当者に連絡してください。')
  }
}

function stoppedWorkGuidance(reason: string, owner: string, t: T) {
  const engine = /^execution adapter unavailable: (.+)$/.exec(reason)?.[1]
  if (engine && engine !== 'native' && engine !== 'codex') {
    return t('Engine “' + engine + '” is unavailable. Restart requires ' + owner + ' to approve a plan with an available engine.',
      '「' + engine + '」は利用できません。' + owner + 'が別の実行環境を使う計画を承認すると再開できます。')
  }
  if (engine || /^(no worker for required OS|missing capability|isolated Native worker unavailable)/.test(reason)) {
    return t('Once a compatible environment is ready, ' + owner + ' can check whether work can restart.',
      '計画に合う環境が整ったら、' + owner + 'が再開できるか確認します。')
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
    <label className="grid min-w-0 flex-1 gap-1 text-sm text-soft">{t('Repository and plan', 'リポジトリと計画')}
      <select data-testid="project-choice" className="min-h-10 w-full rounded-os border border-line bg-void px-2 text-ink"
        value={choice.id} onChange={event => setSelected(event.target.value)} disabled={busy}>
        {candidates.map(item => <option value={item.id} key={item.id}>{item.name}</option>)}
      </select>
    </label>
    <button data-testid="project-register" className={button} disabled={busy}>{t('Register project', 'プロジェクトを登録')}</button>
    {error != null && <p role="alert" className="w-full text-red-os">{explain(error, t)}</p>}
  </form>
}

function ProjectProgress({ project, t }: { project: Project; t: T }) {
  const progress = t('Completed', '完了') + ' ' + project.completed + ' / ' + project.total
  if (project.remoteHistoryOnly || project.status === 'unavailable') return null
  if (!project.work?.length) return project.status !== 'not_started' && <p className="rdad-meta text-sm text-soft">
    <span title={t('Completed work you can view', '閲覧できる作業の完了数')}>{progress}</span>
    {project.currentWP && <span>{project.currentWP}</span>}
  </p>
  const labels: Record<WorkStatus, string> = {
    not_started: t('Not started', '未着手'),
    pending: t('Queued', '着手待ち'),
    in_progress: t('In progress', '進行中'),
    awaiting_proposal: t('Preparing a change', '変更案を準備中'),
    decision_required: t('Awaiting a decision', '判断待ち'),
    stopping: t('Stopping worker', '停止確認中'),
    stopped: t('Stopped', '停止'),
    complete: t('Complete', '完了'),
  }
  return <section aria-label={t('Work package progress', '工程の進捗')} className="grid min-w-0 gap-2">
    <p className="rdad-meta justify-between text-xs text-soft"><span>{project.phase}</span>
      <span title={t('Completed work you can view', '閲覧できる作業の完了数')}>{progress}</span></p>
    <ol role="list" className="flex flex-wrap gap-1.5">{project.work.map(work => {
      const current = work.id === project.currentWP
      return <li key={work.id} aria-current={current ? 'step' : undefined}
        className={'rdad-meta min-w-0 gap-x-1.5 rounded-os border px-2 py-1 text-xs ' +
          (current ? 'border-cyan-os/70 bg-panel-2 text-ink' : 'border-line text-soft')}>
        <span className={current ? 'font-semibold' : undefined}>{work.id}</span>
        <span className={work.status === 'complete' ? 'text-green-os' : undefined}>{labels[work.status]}</span>
      </li>
    })}</ol>
  </section>
}

function ProjectCard({ project, source, login, onRefresh, restore, t }: {
  project: Project; source?: RemoteProject; login: string; onRefresh: (message: string) => void; restore?: ProjectVisibility; t: T
}) {
  const next = nextStep(project, login, t)
  const usagePending = awaitingUsageReconciliation(project)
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
  return <article data-testid="project-card" data-project-id={project.id} className={panel + ' project-card'}>
    <header className="grid min-w-0 content-start gap-1">
      <div className="project-card-heading">
        <h2 className="min-w-0 [overflow-wrap:anywhere] text-lg font-semibold">
          <a data-testid="project-open" className="underline decoration-line underline-offset-2 hover:text-cyan-os" href={firstPlan ? executionLink(project.id, firstPlan.wp, firstPlan.revisionDigest) : projectLink(project.id)}>
            {project.name}
          </a>
        </h2>
        <span className={project.status === 'in_progress' || project.status === 'complete' ? 'text-sm text-soft' : 'text-sm text-amber-os'}>{stage(project, t)}</span>
      </div>
      {source && source.fullName !== project.name && <p className="text-sm"><RepositoryLink project={source} /></p>}
      {source && source.fullName === project.name && <p className="text-sm"><RepositoryLink project={source} label={t('Open linked repository', '紐付け先を開く')} /></p>}
    </header>
    <div className="grid min-w-0 content-start gap-2">
      {next && <p className={usagePending ? 'break-words text-sm font-medium' : 'text-sm'}>{next}</p>}
      {source && <RepositoryStatus project={source} canRead t={t} />}
      <ProjectProgress project={project} t={t} />
      {!usagePending && project.reason && <p className="break-words text-sm text-soft">{recoveryReason(project.reason, t)}</p>}
      {!usagePending && activePlan && <ExecutionSummary plan={activePlan} owner={project.owner || ''} login={login} t={t} />}
      {!usagePending && combined && project.recoveryRequest?.preparation?.status === 'draft' && !project.planApprovals?.length && !project.planRevision?.approvedAt && <p data-testid="plan-draft-status" data-status="draft" className="text-sm">{t('Draft received from the recovery agent.', '復旧エージェントから改訂案が届きました。')}</p>}
    </div>
    <div className="grid min-w-0 content-start gap-2">
      {source && <RepositoryAction project={source} canRead t={t} />}
      {!!project.planApprovals?.length && <ul className="grid gap-2">{project.planApprovals.map(plan => <li key={plan.wp}>
        <a data-testid="project-plan-approval" className={button + ' border-amber-os/60 text-amber-os'} href={executionLink(project.id, plan.wp, plan.revisionDigest)}>
          {t('Review restart plan', '再開計画を確認')} ({plan.wp})
        </a></li>)}</ul>}
      {!usagePending && project.currentWP && recoveryWP && !combined && <WorkRecovery key={recoveryWP + '/' + (project.stopId ?? '')} projectId={project.id}
        wp={recoveryWP} recovery={project} owner={project.owner || project.nextActor || t('the project owner', 'プロジェクトオーナー')}
        login={login} compact canReviewProposal={!!project.proposalReviews?.includes(recoveryWP)} onRefresh={onRefresh} t={t} />}
      {!usagePending && visibleLinks.length > 0 && <ul className="grid gap-2">{visibleLinks.map(link => <li key={link.wp}>
        <a data-testid={link.status === 'result' ? 'project-plan-result' : link.status === 'blocked' ? 'project-plan-blocked' : 'project-plan-wait'}
          className={primary} href={executionLink(project.id, link.wp, link.revisionDigest)}>
          {revisionLinkLabel(link.status, t)} ({link.wp})
        </a></li>)}</ul>}
      {!usagePending && prepared.length > 0 && <ul className="grid gap-2">{prepared.map(wp => <li key={wp}>
        <a data-testid="project-plan-draft" className={primary} href={proposalLink(project.id, wp, project.recoveryRequest, true)}>
          {t('Read draft', '改訂案を読む')} ({wp})
        </a></li>)}</ul>}
      {!!project.proposalReviews?.length && <ul className="grid gap-2">{project.proposalReviews.map(wp => <li key={wp}>
        <a data-testid="project-proposal-review" className={primary} href={proposalLink(project.id, wp, project.recoveryRequest)}>
          {t('Review proposal', '変更案を確認')} ({wp})
        </a>
      </li>)}</ul>}
      {project.decisions.length > 0 && <ul className="grid gap-2">{project.decisions.map(decision => <li key={decision.requestId}>
        <a data-testid="project-decision" className={primary} href={projectLink(project.id, decision.requestId)}>
          {t('Review artifact', '成果物を確認')} ({decision.wp})
        </a>
      </li>)}</ul>}
      {restore && <ProjectVisibilityAction project={workVisibilityKey(project.id)} visibility={restore} t={t} />}
    </div>
  </article>
}

function ProjectWorkspace({ language, login, hash, visibility }: { language: Language; login: string; hash: string; visibility: ProjectVisibility }) {
  const t: T = (en, ja) => language === 'ja' ? ja : en
  const route = projectRoute(hash)
  const [reading, updateRead] = useReadState<Index>()
  const index = reading.value
  const [rfcDecisions, setRFCDecisions] = useState(0)
  const [notice, setNotice] = useState('')
  const [unavailableId, setUnavailableId] = useState<string>()
  const [detailRefresh, setDetailRefresh] = useState(0)
  const [revision, setRevision] = useState(0)
  const [remoteRefresh, setRemoteRefresh] = useState(0)
  function refresh() {
    setRevision(value => value + 1)
  }
  function afterAction(message: string) {
    setNotice(message)
    setDetailRefresh(value => value + 1)
    refresh()
  }
  useEffect(() => {
    const controller = new AbortController()
    updateRead({ type: 'start' })
    read<Index>('projects', { signal: controller.signal }).then(value => {
      if (!controller.signal.aborted) updateRead({ type: 'success', value })
    }).catch(error => {
      if (!controller.signal.aborted) updateRead({ type: 'failure', error })
    })
    return () => controller.abort()
  }, [revision, updateRead])
  useEffect(() => {
    setUnavailableId(undefined)
  }, [route.id])
  useEffect(() => {
    if (!index || hash.startsWith('#repositories/')) return
    const now = Date.now()
    const visible = route.id ? index.projects.filter(project => encodeURIComponent(project.id) === route.id) : index.projects
    const pending = visible.some(project => project.status !== 'complete' && (
      awaitingUsageReconciliation(project) || project.status === 'in_progress' || project.hasPendingProposal || project.hasPendingRecovery ||
      currentPlan(project)?.status === 'ready' || !!project.planApprovals?.length ||
      project.revisionLinks?.some(link => link.status !== 'blocked') || waitingForAgent(project.recoveryRequest, project.stopId)))
    const polling = pending ? window.setTimeout(() => setRevision(value => value + 1), 4000) : undefined
    const deadlines = visible.flatMap(project => [...project.decisions, ...(project.planApprovals ?? [])].map(decision => Date.parse(decision.expires)))
    const next = Math.min(...deadlines.filter(time => time > now))
    const timer = Number.isFinite(next) ? window.setTimeout(refresh, Math.min(next - now + 1, 2147483647)) : undefined
    function refreshOnFocus() {
      setRevision(value => value + 1)
      setRemoteRefresh(value => value + 1)
    }
    if (!route.id) window.addEventListener('focus', refreshOnFocus)
    return () => { window.clearTimeout(polling); window.clearTimeout(timer); window.removeEventListener('focus', refreshOnFocus) }
  }, [index, route.id, hash])

  const back = <a data-testid="projects-back" href="#projects" className="inline-flex items-center gap-1 text-sm text-cyan-os hover:underline">
    <ArrowLeft aria-hidden="true" className="size-4" />{t('All projects', 'プロジェクト一覧に戻る')}</a>
  const feedback = <ReadFeedback state={reading} onRetry={index ? undefined : refresh} t={t} />
  if (!index) return <>{route.id && back}{feedback}</>
  const projects = index.projects.map<Project>(project => awaitingUsageReconciliation(project)
    ? { ...project, decisions: [], planApprovals: [], proposalReviews: [], canStart: false }
    : { ...project,
      decisions: project.decisions.filter(decision => Date.parse(decision.expires) > Date.now()),
      planApprovals: project.planApprovals?.filter(item => Date.parse(item.expires) > Date.now()) })
  const remotes = { t, login, hash, visibility, legacyProjects: projects, refreshVersion: remoteRefresh, emptyLocal: !projects.length && !index.candidates.length }
  if (hash.startsWith('#repositories/')) return <RemoteProjects {...remotes} />
  if (route.id) {
    const project = projects.find(item => encodeURIComponent(item.id) === route.id)
    if (!project || unavailableId === route.id) return <>{back}<p role="alert">{t('This project is unavailable to you.', 'このプロジェクトは閲覧できません。')}</p></>
    const next = nextStep(project, login, t)
    const usagePending = awaitingUsageReconciliation(project)
    const focused = !!(route.execution || route.proposal)
    const reviewingDecision = project.status === 'decision_required' && project.decisions.some(item => item.requestId === route.request)
    if (route.stop && (project.stopId !== route.stop || !project.canRequestRecovery)) return <>{back}
      <p role="status">{t('This request is no longer available.', 'この依頼は現在操作できません。')}</p>
      <a href={projectLink(project.id)} className={primary}>{t('Open project', 'プロジェクトを開く')}</a></>
    return <section data-testid="project-detail" data-project-id={project.id} className="grid min-w-0 gap-4">
      <nav className="flex flex-wrap items-center gap-x-4 gap-y-1">{back}
        {focused && <a className="text-sm text-cyan-os underline" href={projectLink(project.id)}>{t('Project work', '作業一覧')}</a>}
      </nav>
      {feedback}
      {(!focused || usagePending) && <div>
        <h1 className="break-words text-2xl font-semibold">{project.name}</h1>
        {!reviewingDecision && <div className="mt-1 grid gap-1 text-sm">
          <p className="text-soft">{stage(project, t)}</p>
          {project.status !== 'not_started' && next && <p className="break-words">{next}</p>}
        </div>}
      </div>}
      {!focused && !!project.planApprovals?.length && <div className="flex flex-wrap gap-2">{project.planApprovals.map(item =>
        <a key={item.wp} data-testid="project-plan-approval" className={button + ' border-amber-os/60 text-amber-os'}
          href={executionLink(project.id, item.wp, item.revisionDigest)}>{t('Review restart plan', '再開計画を確認')} ({item.wp})</a>
      )}</div>}
      {notice && <p role="status" className="text-sm">{notice}</p>}
      <GitHubNotification notification={project.notification} t={t} />
      {!focused && !route.request && <>
        <RemoteProjects {...remotes} legacyId={project.id} />
        {!project.remoteHistoryOnly && <ProjectVisibilityAction project={workVisibilityKey(project.id)} visibility={visibility} returnToList t={t} />}
      </>}
      {!usagePending && <RdadPage key={JSON.stringify([project.id, route.request])} language={language} projectId={project.id} initialRequestId={route.request} initialProposalWP={route.proposal} initialProposalTarget={route.target} draftOnly={route.draftOnly} executionWP={route.execution} selectedRevision={route.revision} revisionLinks={project.revisionLinks} proposalReviews={project.proposalReviews} canStart={project.canStart}
        remoteHistoryOnly={project.remoteHistoryOnly} refreshVersion={detailRefresh} onAccessLost={() => setUnavailableId(route.id)}
        projectName={project.name} owner={project.owner || project.nextActor} myDecisions={project.decisions} onProjectRefresh={afterAction} />}
    </section>
  }
  const count = projects.reduce((sum, project) => sum + project.decisions.length, 0)
  const approvals = projects.reduce((sum, project) => sum + (project.planApprovals?.length ?? 0), 0)
  const proposals = projects.reduce((sum, project) => sum + (project.proposalReviews?.length ?? 0), 0)
  const hiddenDecisions = projects
    .filter(project => visibility.hidden.has(workVisibilityKey(project.id)))
    .reduce((sum, project) => sum + project.decisions.length + (project.planApprovals?.length ?? 0) + (project.proposalReviews?.length ?? 0), 0)
  return <section data-testid="project-list" className="grid min-w-0 gap-4">
    <div className="flex flex-wrap items-start justify-between gap-2">
      <div><h1 className="text-2xl font-semibold">{t('Projects', 'プロジェクト一覧')}</h1>
        <p className="mt-2 flex flex-wrap gap-x-2 text-soft">
          <span>{t('Awaiting your decision', '自分の判断待ち')}</span>
          <span>{(approvals > 0 || proposals > 0 || rfcDecisions > 0) && t('Artifacts ', '成果物 ')}<strong data-testid="my-decision-count" className="text-ink">{count}</strong>{t('', '件')}</span>
          {approvals > 0 && <span>{t('Restart plans ', '再開計画 ')}<strong data-testid="my-plan-approval-count" className="text-ink">{approvals}</strong>{t('', '件')}</span>}
          {proposals > 0 && <span>{t('Proposals ', '変更案 ')}<strong data-testid="my-proposal-count" className="text-ink">{proposals}</strong>{t('', '件')}</span>}
          {rfcDecisions > 0 && <span>RFC <strong data-testid="my-rfc-count" className="text-ink">{rfcDecisions}</strong>{t('', '件')}</span>}
          {projects.some(project => project.status === 'unavailable') && <span>({t('available projects only', '取得できたプロジェクトのみ')})</span>}
        </p>
      </div>
      <button type="button" className={button} onClick={() => { refresh(); setRemoteRefresh(v => v + 1) }}><RefreshCw aria-hidden="true" className="size-4" />{t('Refresh', '更新')}</button>
    </div>
    {feedback}
    {notice && <p role="status" className="text-sm">{notice}</p>}
    <RemoteProjects {...remotes} hiddenDecisions={hiddenDecisions} onRFCDecisions={setRFCDecisions}
      renderWorkCards={(sources, showHidden, archived) => projects
        .filter(project => !archived.has(project.id) && visibility.hidden.has(workVisibilityKey(project.id)) === showHidden)
        .map(project => <ProjectCard key={project.id} project={project} source={sources.get(project.id)} login={login}
          onRefresh={afterAction} restore={showHidden ? visibility : undefined} t={t} />)}
      />
    <Registration candidates={index.candidates} onRegistered={refresh} t={t} />
  </section>
}

export default function ProjectsPage({ language, login }: { language: Language; login: string }) {
  const [hash, setHash] = useState(() => window.location.hash)
  const visibility = useProjectVisibility(login)
  useEffect(() => {
    const change = () => setHash(window.location.hash)
    window.addEventListener('hashchange', change)
    return () => window.removeEventListener('hashchange', change)
  }, [])
  return <ProjectWorkspace key={hash} language={language} login={login} hash={hash} visibility={visibility} />
}
