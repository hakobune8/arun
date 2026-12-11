import { projectSignInURL } from './authNavigation'
import ReadFeedback from './ReadFeedback'
import { readAccessLost, useReadState } from './readState'
import { useCallback, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { RefreshCw } from 'lucide-react'
import ArtifactPreview from './ArtifactPreview'
import ExecutionPlan from './ExecutionPlan'
import ExecutionStop from './ExecutionStop'
import useDeadlineClock from './useDeadlineClock'
import ProposalReviewPanel from './ProposalReviewPanel'

import WorkRecovery from './WorkRecovery'
import { evidenceRecoveryStep, executionLink, proposalLink, proposalOutcome, proposalTarget, recoveryReason, revisionLinkLabel, revisionPending, waitingForAgent } from './recoveryState'
import type { PlanRevision, ProposalAction, RecoveryFields, RevisionLink } from './recoveryState'
import { ApiError, explain, read, shortCommit } from './rdadApi'
import type { Language, T } from './rdadApi'
type Action = 'approve' | 'return' | 'reject'
type Target = {
  contractVersion: string
  contractSHA256: string
  candidateSHA: string
  artifacts: { path: string; sha256: string }[]
  manifestSHA256: string
}
type Decision = { action: Action; actor: string; reason: string; at: string }
type Gate = {
  id: string; wp: string; target: Target; state: string; expires: string; owner: string
  allowedDecisions?: Action[]; decision?: Decision
}
type Condition = { artifact_sha256?: string; id: string; path: string; status: string; reason?: string }
type Verification = {
  status: string; manifest_sha256?: string; reason?: string
  manifest: {
    commit: string; contract_version: string; contract_sha256: string
    actual_os: string; target_os: string; arch: string; retry: boolean; conditions?: Condition[]; observed_at: string
    outputs?: { path: string; sha256?: string }[]
  }
}
type Attempt = {
  id: string; number: number; generation?: number; terminated?: boolean; state: string; baseSHA: string; candidateSHA?: string
  verification?: Verification; rechecks?: Verification[]
}
type Check = { attempt: Attempt; recheck: number; result: Verification }
type Publication = {
  status: string; remote: string; ref: string; expectedOld: string; observedSHA?: string
  executionId: string; candidateSHA: string; reason?: string
  recovery?: { owner: string; resumeCondition: string }
}
type Work = RecoveryFields & {
  id: string; state: string; reason?: string; blockedKind?: string; requestId?: string; attempts?: Attempt[]
  publications?: Record<string, Publication>
  recovery?: { owner: string; targetOS: string }
}
type BrowserObservation = {
  commit: string; image: string
  os: string; arch: string; browser: string; browserVersion: string; status: string
  executionID?: string; checks: { name: string; status: string }[]
}
type Comparison = { initial?: BrowserObservation; candidate?: BrowserObservation }
type Phase = {
  evidenceArchived?: boolean
  comparisons?: Record<string, Comparison>
  goal: string; phase: string; planVersion: string; planSHA256: string; activePlanSHA256?: string
  work: Record<string, Work>; requests?: Record<string, Gate>
  events?: { sequence: number; at: string; wp?: string; actor: string; action: string; reason?: string; requestId?: string; targetSHA256?: string; decision?: Action | ProposalAction; outcome?: string }[]
}
type Overview = {
  actor: string; role: string; owner: string; planVersion: string; expires: string; revoked: boolean
  operations: string[]; budget: { total: number; reserved: number; spent: number; remaining: number }
  gates: { wp: string; trigger: string; judge: string; requestId?: string; expires?: string }[]
  notice?: string
}
type Forecast = Overview['gates'][number]
type Snapshot = { phase: Phase | null; overview: Overview }
type Submission = { requestId: string; target: Target; action: Action; reason: string }

const panel = 'min-w-0 rounded-os border border-line bg-panel p-4'
const button = 'inline-flex min-h-10 items-center justify-center gap-2 rounded-os border border-line bg-panel-2 px-3 text-sm text-ink hover:border-cyan-os focus-visible:outline-cyan-os disabled:cursor-not-allowed disabled:opacity-45'

function actionName(action: Action, t: T) {
  return { approve: t('Approve', '承認'), return: t('Return for changes', '差戻し'), reject: t('Reject', '却下') }[action]
}

function when(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString()
}

function Item({ name, children }: { name: string; children: ReactNode }) {
  return <div className="min-w-0"><dt className="text-xs text-soft">{name}</dt><dd className="mt-1 break-all text-sm">{children}</dd></div>
}

function PublicationConflict({ operation, record, t }: { operation: string; record: Publication; t: T }) {
  const absent = '0000000000000000000000000000000000000000'
  const commit = (value?: string) => value === absent ? t('Ref absent', 'ref なし') : value ? shortCommit(value) : t('Unavailable', '記録なし')
  const condition = record.recovery?.resumeCondition
  const standardCondition = 'Review the remote ref and reconcile the competing change. Authorize a new publication grant with the reviewed ref and expected old commit before publishing again.'
  return <section data-testid="rdad-publication-conflict" className="min-w-0 rounded-os border border-amber-os p-3">
    <h3 className="font-semibold text-amber-os">{t('Publication conflict', '公開の競合')}</h3>
    <dl className="mt-3 grid min-w-0 gap-3 sm:grid-cols-2">
      <Item name={t('Remote', '公開先')}>{record.remote}</Item>
      <Item name={t('Target ref', '対象 ref')}><code>{record.ref}</code></Item>
      <Item name={t('Expected old commit', '公開前の想定コミット')}><code>{commit(record.expectedOld)}</code></Item>
      <Item name={t('Observed remote commit', '競合時に観測したコミット')}><code>{commit(record.observedSHA)}</code></Item>
      <Item name={t('Candidate commit', '候補コミット')}><code>{shortCommit(record.candidateSHA)}</code></Item>
      <Item name={t('Publication operation', '公開操作')}><code>{operation}</code></Item>
      <Item name={t('Recovery owner', '再開担当者')}>{record.recovery?.owner || t('Unavailable', '記録なし')}</Item>
      <Item name={t('Resume condition', '再開条件')}>{condition === standardCondition
        ? t(condition, '対象 ref を確認して競合した変更を調整してください。再度公開するには、確認した ref と公開前の想定コミットを指定した新しい公開権限を承認してください。')
        : condition || t('Unavailable', '記録なし')}</Item>
    </dl>
  </section>
}

function TargetView({ target, t, showArtifacts = true }: { target: Target; t: T; showArtifacts?: boolean }) {
  return <dl data-testid="rdad-target" className="grid min-w-0 gap-3 rounded-os border border-line bg-void p-3 sm:grid-cols-2">
    <Item name={t('Contract version', '契約版')}>{target.contractVersion}</Item>
    <Item name={t('Candidate commit', '候補 commit')}><code>{shortCommit(target.candidateSHA)}</code></Item>
    {showArtifacts && !!target.artifacts?.length && <div className="min-w-0 sm:col-span-2"><dt className="text-xs text-soft">{t('Artifacts', '成果物')}</dt>
      {target.artifacts.map(a => <dd key={a.path + a.sha256} className="mt-2 [overflow-wrap:anywhere] text-sm">{a.path}</dd>)}
    </div>}
  </dl>
}

function acceptanceStopped(request: Gate, overview: Overview, now: number) {
  return !request.decision && (request.state === 'revoked' || request.state === 'expired' || overview.revoked ||
    (request.state === 'pending' && (now >= Date.parse(request.expires) || now >= Date.parse(overview.expires) ||
      (overview.role === 'owner' && !overview.operations.includes('decide')))))
}

function DecisionForm({ request, overview, current, path, projectName, decisionExpires, onRefresh, onReview, refreshVersion, t }: {
  request: Gate; overview: Overview; current?: Check; path: string; projectName?: string; decisionExpires?: string; onRefresh: (message: string) => void
  onReview?: () => void; refreshVersion?: number; t: T
}) {
  const [reason, setReason] = useState('')
  const [sending, setSending] = useState(false)
  const [retry, setRetry] = useState<Submission | null>(null)
  const [saved, setSaved] = useState<Decision | null>(null)
  const [locked, setLocked] = useState(false)
  const [error, setError] = useState('')
  const [needsLogin, setNeedsLogin] = useState(false)
  const [unavailableArtifacts, setUnavailableArtifacts] = useState(() => new Set<string>())
  const updateArtifactAvailability = useCallback((digest: string, available: boolean) => {
    setUnavailableArtifacts(previous => {
      if (previous.has(digest) === !available) return previous
      const next = new Set(previous)
      if (available) next.delete(digest)
      else next.add(digest)
      return next
    })
  }, [])
  const activePost = useRef<AbortController | null>(null)
  useEffect(() => () => activePost.current?.abort(), [])
  const reasonTooLong = new TextEncoder().encode(reason.trim()).length > 2048
  const inFlight = useRef(false)
  const expires = Math.min(Date.parse(request.expires), Date.parse(overview.expires),
    decisionExpires ? Date.parse(decisionExpires) : Infinity)
  const [now, setNow] = useDeadlineClock(expires)
  const expired = !Number.isFinite(expires) || now >= expires

  const stopped = acceptanceStopped(request, overview, now)
  const decision = saved ?? request.decision
  const allowed = request.allowedDecisions ?? []
  const granted = (!path || !!decisionExpires) && allowed.length > 0 && overview.operations.includes('decide') && !overview.revoked
  const reviewable = request.state === 'pending' && !decision && granted && current?.result.status === 'Pass' && !expired
  const canDecide = reviewable && !locked && unavailableArtifacts.size === 0
  const needsReason = (action: Action) => !path || action !== 'approve'
  const payload = (action: Action): Submission => ({ requestId: request.id, target: request.target, action, reason: reason.trim() })

  async function submit(body: Submission) {
    if (inFlight.current || !canDecide || reasonTooLong || (needsReason(body.action) && !body.reason) || !allowed.includes(body.action)) return
    if (Date.now() >= expires) { setNow(Date.now()); return }
    inFlight.current = true
    setSending(true)
    setError('')
    const controller = new AbortController()
    activePost.current = controller
    try {
      const result = await read<Phase>(path + 'decide', {
        signal: controller.signal,
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      })
      if (controller.signal.aborted) return
      const acknowledgment = result.requests?.[request.id]?.decision
      if (!acknowledgment || acknowledgment.actor.toLowerCase() !== overview.actor.toLowerCase() || acknowledgment.action !== body.action || acknowledgment.reason !== body.reason) {
        setLocked(true)
        setError(t('Refresh to verify the recorded decision.', '更新して記録された判断を確認してください。'))
      } else {
        setSaved(acknowledgment)
        if (path) onRefresh(t('Your decision was recorded.', '判断を記録しました。'))
      }
      setRetry(null)
    } catch (err) {
      if (controller.signal.aborted) return
      if (path && err instanceof ApiError && [401, 403, 404, 409, 410].includes(err.status)) {
        setLocked(true)
        setRetry(null)
        setReason('')
        onRefresh(explain(err, t))
        return
      }
      setError(explain(err, t))
      setNeedsLogin(err instanceof ApiError && err.status === 401)
      if (err instanceof ApiError && err.status < 500) { setLocked(true); setRetry(null) }
      else setRetry(body)
    } finally {
      inFlight.current = false
      setSending(false)
    }
  }

  return <section id={requestElementId(request.id)} tabIndex={-1} data-testid="rdad-request" className="grid min-w-0 gap-3 border-t border-line pt-4">
    <div className="flex flex-wrap items-baseline justify-between gap-2"><h3 className="font-semibold">{path ? t('Artifact', '成果物') : t('Review this change', '変更の判断')}</h3>
      {!decision && (!path || request.state !== 'pending') && <span className="text-sm text-amber-os">{stopped ? t('Acceptance on hold', '受入判断は停止中') : request.state === 'pending' ? t('Awaiting a decision', '判断待ち') : request.state}</span>}</div>
    {stopped && <p className="text-sm">{t('The owner checks decision rights and the deadline.', 'オーナーが判断権限と期限を確認します。')}</p>}
    {path && <div className="grid gap-1 text-sm">
      <div className="rdad-meta font-semibold"><span>{projectName}</span><span className="text-soft">{request.wp}</span></div>
      <p className="text-soft">{t('Candidate', '候補')} <code className="text-ink">{shortCommit(request.target.candidateSHA)}</code></p>
      {request.target.artifacts.map(a => request.state === 'pending' && current?.result.status === 'Pass'
        ? <ArtifactPreview key={a.path + a.sha256} api={path} request={request.id} manifest={request.target.manifestSHA256} artifact={a}
          onAvailability={updateArtifactAvailability} refreshVersion={refreshVersion} t={t} />
        : <p key={a.path} className="break-words">{a.path}</p>)}
      <p>{current?.result.status === 'Pass' ? t('Independently verified', '独立検証に合格')
        : t('Matching independent verification is unavailable.', 'この候補の独立検証結果を確認できません。')}</p>
      {!decision && <dl className="rdad-facts mt-2"><div>
        <dt>{decisionExpires ? t('Your deadline', '回答期限') : t('Decision deadline', '判断期限')}</dt>
        <dd><time dateTime={decisionExpires ?? request.expires}>{when(decisionExpires ?? request.expires)}</time></dd>
      </div></dl>}
    </div>}
    <details open={path ? undefined : true}>
      <summary className="cursor-pointer text-sm text-cyan-os">{t('Verification details', '検証の詳細')}</summary>
      <dl className="my-3 grid gap-3 sm:grid-cols-3">
        <Item name={t('Request ID', '要求 ID')}>{request.id}</Item>
        <Item name={t('Decision owner', '判断責任者')}>{request.owner}</Item>
        <Item name={t('Decision deadline', '判断期限')}>{when(request.expires)}</Item>
      </dl>
      {granted && !decision && <dl data-testid="rdad-wp-permissions" className="rdad-facts mb-2 text-sm"><div>
        <dt>{t('Allowed decisions', '判断権限')}</dt>
        <dd className="rdad-meta">{allowed.map(action => <span key={action}>{actionName(action, t)}</span>)}</dd>
      </div></dl>}
      {(!path || !current) && <TargetView target={request.target} showArtifacts={!path} t={t} />}
      <div data-testid="rdad-current-verification" data-manifest-sha256={current?.result.manifest_sha256} className="mt-3 grid gap-2">
        <h4 className="text-sm font-semibold">{t('Verification result', '検証結果')}</h4>
        {current ? <CheckDetails check={current} t={t} /> : <p role="alert" className="text-sm text-amber-os">
          {t('No matching verification. Refresh to check.', '検証結果が候補と一致しません。更新してください。')}</p>}
      </div>
    </details>
    {decision ? <div role="status" className="break-words rounded-os border border-line p-3 text-sm">
      <strong>{actionName(decision.action, t)}</strong>
      <div className="rdad-meta text-soft"><span>{decision.actor}</span><time dateTime={decision.at}>{when(decision.at)}</time></div>
      {decision.reason && <p className="mt-1 whitespace-pre-wrap">{decision.reason}</p>}
      {saved && !path && <p className="mt-2 text-soft">{t('Refresh to view the updated phase.', '更新すると判断後の Phase を確認できます。')}</p>}
    </div> : request.state === 'pending' && <>
      {expired && <p role="status" className="text-sm text-amber-os">{t('Decision deadline passed.', '判断期限を過ぎています。')}</p>}
      {!granted && <p data-testid="rdad-wp-permissions" className="text-sm text-soft">{t('Read-only access', '閲覧のみ')}</p>}
      <label className="grid gap-1.5 text-sm">{path
        ? t('Reason (required for return or rejection)', '理由（差戻しまたは却下の場合は必須）')
        : t('Decision reason', '判断理由')}
        <textarea data-testid="rdad-reason" rows={2} maxLength={2048} value={reason} disabled={!canDecide || sending || !!retry}
          onChange={e => setReason(e.target.value)} className="w-full resize-y rounded-os border border-line bg-void p-2 text-ink focus:border-cyan-os" /></label>
      {unavailableArtifacts.size > 0 && <p role="status" className="text-sm text-amber-os">
        {t('Reopen unavailable artifacts before deciding.', '取得できない成果物を開き直してから判断してください。')}</p>}
      {locked && reviewable && onReview && <button type="button" className={button} onClick={onReview}>
        {t('Review the current candidate', '最新の候補を確認')}</button>}
      {reasonTooLong && <p className="text-sm text-amber-os">{t('The reason must fit in 2048 UTF-8 bytes.', '判断理由は UTF-8 で 2048 バイト以内にしてください。')}</p>}
      <div className="flex flex-wrap gap-2">{(['approve', 'return', 'reject'] as const).map(action =>
        <button key={action} type="button" data-testid={'rdad-' + action} disabled={!canDecide || sending || !!retry || reasonTooLong || (needsReason(action) && !reason.trim()) || !allowed.includes(action)}
          onClick={() => void submit(payload(action))} className={button}>{actionName(action, t)}</button>)}</div>
      {retry && <button type="button" disabled={sending || !canDecide} className={button} onClick={() => void submit(retry)}>{t('Resend the same decision', '同じ判断を再送')}</button>}
    </>}
    {error && <p role="alert" data-testid="rdad-error" className="break-words text-sm text-red-os">{error}</p>}
    {needsLogin && <a className="text-sm text-cyan-os underline" href={projectSignInURL()}>{t('Sign in', 'サインイン')}</a>}
  </section>
}

function checksFor(attempts: Attempt[]): Check[] {
  return attempts.flatMap(attempt => [
    ...(attempt.verification ? [{ attempt, recheck: 0, result: attempt.verification }] : []),
    ...(attempt.rechecks ?? []).map((result, i) => ({ attempt, recheck: i + 1, result })),
  ])
}

function CheckDetails({ check, t }: { check: Check; t: T }) {
  const { attempt, recheck, result } = check
  const manifest = result.manifest
  const files = new Map<string, Condition[]>((manifest.outputs ?? []).map(output => [output.path, []]))
  for (const condition of manifest.conditions ?? []) {
    const checks = files.get(condition.path) ?? []
    checks.push(condition)
    files.set(condition.path, checks)
  }
  return <div className="grid gap-2 rounded-os border border-line p-3">
    <div className="flex flex-wrap items-baseline justify-between gap-2 text-sm">
      <p className="font-medium">{recheck ? t('Reverification', '再検証') + ' #' + recheck : t('Initial verification', '初回検証')} <span className="text-soft">({t('Attempt', '試行')} #{attempt.number})</span></p>
      <strong>{result.status}</strong>
    </div>
    <dl className="grid min-w-0 gap-2 sm:grid-cols-2">
      <Item name={t('Attempt ID', '試行 ID')}>{attempt.id}</Item>
      <Item name={t('Candidate commit', '候補 commit')}><code>{shortCommit(manifest.commit)}</code></Item>
      <Item name={t('Contract version', '契約版')}>{manifest.contract_version}</Item>
      <Item name={t('Actual OS / architecture', '実行 OS / アーキテクチャ')}>{manifest.actual_os} / {manifest.arch}</Item>
      <Item name={t('Target OS', '対象 OS')}>{manifest.target_os}</Item>
      <Item name={t('Verified at', '検証日時')}>{when(manifest.observed_at)}</Item>
    </dl>
    {result.reason && <p className="break-words text-sm">{result.reason}</p>}
    {files.size > 0 && <section data-testid="rdad-verified-outputs" className="grid min-w-0 gap-2">
      <h5 className="text-xs text-soft">{t('Verification by file', '成果物別の検証')}</h5>
      <ul className="grid min-w-0 gap-2">{[...files].map(([file, checks]) => <li key={file} className="grid min-w-0 gap-1 rounded-os bg-void p-2">
        <code className="[overflow-wrap:anywhere] text-sm">{file}</code>
        {checks.length > 0 && <dl className="grid gap-1">{checks.map(c => <div key={c.id} className="grid grid-cols-[minmax(0,1fr)_auto] gap-1 text-sm">
          <dt className="[overflow-wrap:anywhere]">{c.id}</dt><dd className="font-semibold">{c.status}</dd>
          {c.reason && <dd className="col-span-2 break-words text-xs text-soft">{c.reason}</dd>}
        </div>)}</dl>}
      </li>)}</ul>
    </section>}
  </div>
}

function ExecutionEvidence({ work, plan, phase, overview, projectName, path, revisionLinks, myDecisions, reviewedTarget, onReviewTarget, onRefresh, t }: {
  work: Work; plan: PlanRevision; phase: Phase; overview: Overview; projectName: string; path: string
  reviewedTarget: string | null; onReviewTarget: (target: string) => void
  revisionLinks?: RevisionLink[]; myDecisions?: { wp: string; requestId: string; expires: string }[]; onRefresh: (message: string) => void; t: T
}) {
  const check = checksFor(work.attempts ?? []).find(record => record.attempt.id === plan.executionId &&
    record.result.manifest.commit === plan.candidateSHA && !!plan.manifestSHA256 && record.result.manifest_sha256 === plan.manifestSHA256)
  const currentRequest = work.requestId ? phase.requests?.[work.requestId] : undefined
  const matches = (gate: Gate) => gate.wp === work.id && !!check && !!matchingCheck(gate, [check])
  const gate = currentRequest && matches(currentRequest) ? currentRequest : undefined
  const decision = gate?.decision ?? Object.values(phase.requests ?? {}).find(r => r.decision && matches(r))?.decision
  const deadline = Math.min(Date.parse(overview.expires), Date.parse(gate?.expires ?? ''))
  const [now] = useDeadlineClock(deadline)
  const pending = work.state === 'awaiting_acceptance' && gate?.state === 'pending' && !decision && check?.result.status === 'Pass'
  const currentPlan = !phase.activePlanSHA256 || phase.activePlanSHA256 === plan.newPlanSHA256
  const resultListed = revisionLinks?.some(link => link.status === 'result' && link.wp === work.id &&
    link.revisionDigest === plan.revisionDigest && link.requestId === gate?.id)
  const eligible = pending && currentPlan && !overview.revoked && now < deadline && (resultListed || overview.operations.includes('decide'))
  // A new gate or different verified bytes must be opened explicitly on an already displayed plan.
  const target = pending && gate ? JSON.stringify([plan.revisionDigest, plan.executionId, gate.id, gate.target]) : null
  useEffect(() => {
    if (target && !reviewedTarget) onReviewTarget(target)
  }, [target, reviewedTarget, onReviewTarget])
  const changed = !!target && !!reviewedTarget && target !== reviewedTarget
  const myGrant = eligible && gate?.allowedDecisions?.length
    ? myDecisions?.find(d => overview.operations.includes('decide') && d.wp === work.id && d.requestId === gate.id && Date.parse(d.expires) > now) : undefined
  let label = t('Verified execution record', '実行結果の検証記録')
  let next = ''
  if (decision) {
    if (decision.action === 'approve') {
      label = t('Candidate accepted', '成果物は受入済み')
    } else if (decision.action === 'return') {
      label = t('Candidate returned for changes', '成果物は差戻し済み')
      next = t('The owner reviews the requested changes.', 'オーナーが差戻し理由を確認します。')
    } else {
      label = t('Candidate rejected', '成果物は却下済み')
      next = t('The owner reviews the rejection reason.', 'オーナーが却下理由を確認します。')
    }
  } else if (gate && work.state === 'awaiting_acceptance' && acceptanceStopped(gate, overview, now)) {
    label = t('Acceptance on hold', '受入判断は停止中')
    next = t('The owner checks decision rights and the deadline.', 'オーナーが判断権限と期限を確認します。')
  } else if (eligible) {
    label = t('Awaiting artifact review', '成果物の受入判断待ち')
    next = changed && myGrant ? t('The candidate has changed.', '判断対象が変わりました。')
      : myGrant ? t('Review the artifact below.', '成果物を確認してください。')
      : t('Waiting for ' + gate!.owner + ' or an authorized reviewer to decide.',
        gate!.owner + ' または判断権限を持つ担当者が回答します。')
  } else if (pending && currentPlan) {
    label = t('Acceptance on hold', '受入判断は停止中')
    next = t('The owner checks decision rights and the deadline.', 'オーナーが判断権限と期限を確認します。')
  } else if (work.state === 'verified' && check?.result.status === 'Pass') {
    label = t('Verification complete', '検証完了')
  } else {
    next = t('See project work for the next step.', '次の対応は作業一覧で確認できます。')
  }
  return <section className="grid min-w-0 gap-2">
    <strong role="status" data-testid="execution-plan-status" data-status="resumed">{label}</strong>
    {next && <p className="text-sm">{next}</p>}
    {decision && <div data-testid="execution-result-decision" className="grid gap-1 text-sm">
      <p className="rdad-meta text-soft"><span>{decision.actor}</span><time dateTime={decision.at}>{when(decision.at)}</time></p>{decision.reason && <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{decision.reason}</p>}</div>}
    {changed && target && myGrant ? <button data-testid="execution-review-current" type="button" className={button + ' justify-self-start'}
      onClick={() => onReviewTarget(target)}>{t('Review the current candidate', '最新の候補を確認')}</button>
      : gate && myGrant && target === reviewedTarget ? <DecisionForm key={target} request={gate} overview={overview}
      current={check} path={path} projectName={projectName} decisionExpires={myGrant.expires} onRefresh={onRefresh} t={t} />
      : <>{pending && gate?.target.artifacts.map(artifact =>
        <ArtifactPreview key={gate.id + artifact.path + artifact.sha256} api={path} request={gate.id} manifest={gate.target.manifestSHA256} artifact={artifact} t={t} />)}
        {check ? <details className="min-w-0 text-sm"><summary className="cursor-pointer">{t('Verification of the resumed work', '再開した作業の検証記録')}</summary>
          <CheckDetails check={check} t={t} /></details>
          : <p role="status" className="text-sm">{t('Refresh to check the evidence for this candidate.', '記録を更新して、この候補に対応する検証結果を確認してください。')}</p>}</>}
  </section>
}

function BrowserComparison({ comparison, t }: { comparison: Comparison; t: T }) {
  return <section data-testid="rdad-browser-comparison" className="grid min-w-0 gap-2">
    <h3 className="text-sm font-semibold">{t('Browser verification', 'ブラウザ検証')}</h3>
    <div className="grid min-w-0 gap-3 md:grid-cols-2">
      {(['initial', 'candidate'] as const).map(role => {
        const observation = comparison[role]
        return <section key={role} data-testid={'rdad-browser-' + role} className="grid min-w-0 content-start gap-2 rounded-os border border-line p-3">
          <h4 className="text-sm font-medium">{role === 'initial' ? t('Initial version', '初期版') : t('Candidate version', '修正候補')}</h4>
          {observation ? <>
            <dl className="grid min-w-0 gap-2">
              <Item name={t('Result', '検証結果')}>{observation.status}</Item>
              <Item name="Commit"><code>{shortCommit(observation.commit)}</code></Item>
              <Item name={t('Browser', 'ブラウザ')}>{observation.browser} {observation.browserVersion}</Item>
              <Item name={t('Actual OS / architecture', '実行 OS / アーキテクチャ')}>{observation.os} / {observation.arch}</Item>
              <Item name={t('Worker image', 'ワーカーイメージ')}><code>{observation.image.split('@sha256:')[0]}</code></Item>
              {observation.executionID && <Item name={t('Execution ID', '実行 ID')}><code>{observation.executionID}</code></Item>}
            </dl>
            <h5 className="text-xs text-soft">{t('Checks', '条件別結果')}</h5>
            <dl className="grid min-w-0 gap-1">{observation.checks.map(check =>
              <div key={check.name} className="flex justify-between gap-2 break-words text-sm"><dt>{check.name}</dt><dd>{check.status}</dd></div>)}</dl>
          </> : <p className="text-sm text-soft">{t('Verification evidence unavailable.', '検証記録を確認できません。')}</p>}
        </section>
      })}
    </div>
  </section>
}

function Attempts({ attempts, checks, wp, archivePath, t }: { wp: string; archivePath?: string; attempts: Attempt[]; checks: Check[]; t: T }) {
  return <details data-testid="rdad-verification-history" className="min-w-0 rounded-os border border-line p-3">
    <summary className="cursor-pointer text-sm font-medium">{t('Verification history', '検証履歴')} ({checks.length})</summary>
    {attempts.filter(a => !a.verification && !a.rechecks?.length).map(a => <p key={a.id} className="mt-2 break-all text-sm">
      <span>{t('Attempt', '試行')} #{a.number}</span> <span className="text-soft">({a.state})</span><code className="block text-xs">{a.id}</code></p>)}
    {checks.map(check => <div key={check.attempt.id + '/' + check.recheck} className="mt-2" data-testid="rdad-verification-record"
      data-manifest-sha256={check.result.manifest_sha256} data-kind={check.recheck ? 'recheck' : 'initial'}>
      <CheckDetails check={check} t={t} />
      {archivePath && check.result.manifest_sha256 && <>
        {(check.result.manifest.conditions ?? []).map(row => row.artifact_sha256 && <ArtifactPreview key={'condition/' + row.id}
          api={archivePath} manifest={check.result.manifest_sha256!} member={{ wp, kind: 'condition', name: row.id }}
          artifact={{ path: row.path, sha256: row.artifact_sha256 }} t={t} />)}
        {(check.result.manifest.outputs ?? []).map(row => row.sha256 && <ArtifactPreview key={'output/' + row.path}
          api={archivePath} manifest={check.result.manifest_sha256!} member={{ wp, kind: 'output', name: row.path }}
          artifact={{ path: row.path, sha256: row.sha256 }} t={t} />)}
        <a className="text-sm text-cyan-os underline" href={'/api/rdad/' + archivePath + 'evidence?' + new URLSearchParams({
          wp, manifest: check.result.manifest_sha256, download: '1',
        })}>{t('Download signed evidence', '署名付き証拠をダウンロード')}</a>
      </>}
    </div>)}
  </details>
}

function matchingCheck(request: Gate, checks: Check[]) {
  return checks.find(({ result }) => !!result.manifest_sha256
    && result.manifest_sha256 === request.target.manifestSHA256
    && result.manifest.commit === request.target.candidateSHA
    && result.manifest.contract_version === request.target.contractVersion
    && result.manifest.contract_sha256 === request.target.contractSHA256)
}

function workLabel(state: string, t: T) {
  switch (state) {
    case 'awaiting_acceptance': return t('Awaiting a decision', '判断待ち')
    case 'accepted': return t('Accepted', '受入済み')
    case 'verified': return t('Verified', '検証済み')
    case 'blocked': return t('Stopped', '停止')
    case 'failed': return t('Failed', '失敗')
    case 'rejected': return t('Rejected', '却下')
    case 'changes_requested': return t('Changes requested', '差戻し')
    case 'pending': return t('Queued', '待機中')
    case 'awaiting_proposal': return t('Preparing a change', '変更案を準備中')
    case 'indeterminate': return t('Awaiting reconciliation', '結果の確認待ち')
    case 'verifying': return t('Verifying', '検証中')
    case 'building': return t('In progress', '進行中')
    case 'reconciling': return t('Checking execution results', '実行結果を照合中')
    case 'cancel_requested': return t('Canceling', '取消処理中')
    case 'canceled': return t('Canceled', '取消済み')
    default: return state
  }
}

function phaseRequestPending(phase: Phase | null | undefined, work: Work) {
  const gate = work.requestId && phase?.requests?.[work.requestId]
  return !!gate && gate.state === 'pending' && gate.target.manifestSHA256 === work.planRevision?.manifestSHA256 &&
    Date.parse(gate.expires) > Date.now()
}

function requestElementId(id: string) {
  return 'rdad-decision-' + id
}

function reviewTargetKey(request: Gate) {
  const { candidateSHA, contractSHA256, manifestSHA256 } = request.target
  return [request.id, candidateSHA, contractSHA256, manifestSHA256].join('/')
}

function scheduledRequest(snapshot: Snapshot, gate: Forecast) {
  const { phase, overview } = snapshot
  if (!phase || overview.revoked || phase.planVersion !== overview.planVersion
    || gate.trigger !== 'awaiting_decision' || !gate.requestId) return
  const work = phase.work[gate.wp]
  const request = phase.requests?.[gate.requestId]
  if (work?.state !== 'awaiting_acceptance' || work.requestId !== gate.requestId
    || request?.wp !== work.id || request.id !== gate.requestId || request.state !== 'pending' || request.decision) return
  const check = matchingCheck(request, checksFor(work.attempts ?? []))
  if (check?.result.status === 'Pass') return request
}

function decisionDeadline(overview: Overview, gate: Forecast, request: Gate) {
  return Math.min(Date.parse(overview.expires), Date.parse(request.expires), Date.parse(gate.expires ?? request.expires))
}

function ScheduledDecision({ gate, snapshot, onReview }: {
  gate: Forecast; snapshot: Snapshot; onReview: (request: Gate) => void
}) {
  const request = scheduledRequest(snapshot, gate)
  const expires = request ? decisionDeadline(snapshot.overview, gate, request) : NaN
  const [now] = useDeadlineClock(expires)
  if (!request || !(now < expires)) return <strong>{gate.wp}</strong>
  return <button type="button" className="min-w-0 break-all text-left font-semibold text-cyan-os underline focus-visible:outline-cyan-os"
    aria-controls={requestElementId(request.id)} onClick={() => onReview(request)}>{gate.wp}</button>
}

function Grant({ snapshot, onReview, t }: { snapshot: Snapshot; onReview: (request: Gate) => void; t: T }) {
  const { overview } = snapshot
  const triggers: Record<string, string> = {
    awaiting_decision: t('Ready for a decision', '判断待ち'),
    after_verification: t('After independent verification', '独立検証通過後'),
    completed: t('Decided', '判断済み'), blocked: t('Blocked', '停止中'),
  }
  const budget = overview.budget
  return <section className={panel}>
    <h2 className="mb-3 font-semibold">{t('Grant and upcoming gates', '委譲権限と判断予定')}</h2>
    <dl className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <Item name={t('Signed in as', 'ログイン中')}><span className="rdad-meta"><span>{overview.actor}</span><span className="text-soft">{overview.role}</span></span></Item>
      <Item name={t('Grant owner', '委譲元')}>{overview.owner}</Item>
      <Item name={t('Plan version', '計画版')}>{overview.planVersion}</Item>
      <Item name={t('Grant expires', '委譲期限')}>{when(overview.expires)}{overview.revoked && <span className="block text-amber-os">{t('Revoked', '取消済み')}</span>}</Item>
      <Item name={t('Permitted operations across WPs', 'WP 全体の許可操作')}>{overview.operations?.join(', ') || '—'}</Item>
    </dl>
    <div className="my-4 grid grid-cols-2 gap-2 rounded-os bg-void p-3 text-sm sm:grid-cols-4">
      {[[t('Budget', '総予算'), budget.total], [t('Reserved', '予約済み'), budget.reserved], [t('Spent', '消費済み'), budget.spent], [t('Remaining', '残予算'), budget.remaining]].map(([name, value]) =>
        <div key={name}><div className="text-xs text-soft">{name}</div><div>{value}</div></div>)}
    </div>
    <h3 className="text-sm font-medium">{t('Scheduled decisions', '判断予定')}</h3>
    {overview.gates?.length ? <ul className="mt-2 grid gap-2">{overview.gates.map(g =>
      <li key={g.wp} className="flex flex-wrap gap-x-3 gap-y-1 break-all text-sm"><ScheduledDecision gate={g} snapshot={snapshot} onReview={onReview} />
        <span>{triggers[g.trigger] ?? g.trigger}</span><span>{t('Judge', '判断者')} {g.judge}</span>
        {g.expires && <span>{t('Due', '期限')} <time dateTime={g.expires}>{when(g.expires)}</time></span>}</li>)}</ul> :
      <p className="mt-1 text-sm text-soft">{t('None scheduled.', '予定なし')}</p>}
    {overview.notice && <p className="mt-2 break-words text-sm text-amber-os">{overview.notice}</p>}
  </section>
}

export default function RdadPage({ language, projectId, projectName, initialRequestId, initialProposalWP, initialProposalTarget, draftOnly, executionWP, selectedRevision, revisionLinks, proposalReviews, canStart, remoteHistoryOnly, owner, myDecisions, onProjectRefresh, refreshVersion = 0, onAccessLost }: {
  language: Language; projectId?: string; projectName?: string; initialRequestId?: string; canStart?: boolean; remoteHistoryOnly?: boolean; owner?: string
  initialProposalWP?: string; initialProposalTarget?: string; draftOnly?: boolean; executionWP?: string; selectedRevision?: string; proposalReviews?: string[]
  revisionLinks?: RevisionLink[]; myDecisions?: { wp: string; requestId: string; expires: string }[]
  onProjectRefresh?: (message: string) => void
  refreshVersion?: number; onAccessLost?: () => void
}) {
  const t: T = (en, ja) => language === 'ja' ? ja : en
  const path = projectId ? 'projects/' + encodeURIComponent(projectId) + '/' : ''
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState<unknown>(null)
  const startPost = useRef<AbortController | null>(null)
  useEffect(() => () => startPost.current?.abort(), [])
  const [revision, setRevision] = useState(0)
  const [reading, updateRead] = useReadState<Snapshot>()
  const snapshot = reading.value
  const accessLost = reading.error != null && readAccessLost(reading.error)
  useEffect(() => { if (accessLost) onAccessLost?.() }, [accessLost, onAccessLost])
  // A background recovery update may change a different WP's decision target.
  // Keep new requests behind explicit review before enabling their actions.
  const reviewedRequests = useRef<Set<string> | null>(null)
  const [reviewedExecutionTarget, setReviewedExecutionTarget] = useState<string | null>(null)
  const requested = useRef<{ id: string; target?: Target } | null>(initialRequestId ? { id: initialRequestId } : null)
  const [selectionChanged, setSelectionChanged] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    const init = { signal: controller.signal }
    updateRead({ type: 'start' })
    Promise.all([read<Overview>(path + 'overview', init), read<Phase>(path + 'state', init).catch(err => {
      if (err instanceof ApiError && err.status === 404) return null
      throw err
    })]).then(([overview, phase]) => {
      if (controller.signal.aborted) return
      if (projectId && executionWP && !selectedRevision) {
        const plan = phase?.work[executionWP]?.planRevision
        if (plan?.revisionDigest && plan.wp === executionWP && plan.projectId === projectId) {
          window.location.replace(executionLink(projectId, executionWP, plan.revisionDigest))
          return
        }
      }
      if (projectId && initialProposalWP) {
        const work = phase?.work[initialProposalWP]
        const proposal = work?.recoveryRequest
        const identity = proposalTarget(proposal)
        if (proposal?.projectId === projectId && proposal.wp === initialProposalWP && identity &&
          (!initialProposalTarget || identity === initialProposalTarget) && (!draftOnly || proposal.review?.action === 'approve')) {
          const plan = work?.planRevision
          const revision = plan?.requestId === proposal.id && plan.proposalDigest === proposal.proposalDigest ? plan.revisionDigest : undefined
          if (!initialProposalTarget || (revision && !selectedRevision)) {
            // Pin both the signed proposal and the executable revision across reloads and conflicts.
            const link = proposalLink(projectId, initialProposalWP, proposal, draftOnly)
            const pinned = selectedRevision || revision
            window.location.replace(link + (pinned ? '&' + new URLSearchParams({ revision: pinned }) : ''))
            return
          }
        }
      }
      if (reviewedRequests.current === null) {
        reviewedRequests.current = new Set(Object.values(phase?.requests ?? {})
          .filter(request => request.state === 'pending' && request.target).map(reviewTargetKey))
      }
      updateRead({ type: 'success', value: { overview, phase } })
    }).catch(error => {
      if (!controller.signal.aborted) updateRead({ type: 'failure', error })
    })
    return () => controller.abort()
  }, [revision, refreshVersion, path, projectId, initialProposalWP, initialProposalTarget, draftOnly, executionWP, selectedRevision, updateRead])

  useEffect(() => {
    const visible = Object.values(snapshot?.phase?.work ?? {})
    if (!projectId && !visible.some(work => work.state === 'cancel_requested')) return
    const pending = visible.some(work => {
      if (executionWP && work.id !== executionWP) return false
      if (initialProposalWP && (work.id !== initialProposalWP || initialProposalTarget !== proposalTarget(work.recoveryRequest))) return false
      if (work.state === 'cancel_requested') return true
      const plan = work.planRevision
      if (selectedRevision && plan?.revisionDigest !== selectedRevision) return false
      if (plan?.status === 'ready') return true
      const current = !snapshot?.phase?.activePlanSHA256 || snapshot.phase.activePlanSHA256 === plan?.newPlanSHA256
      return (current && (revisionPending(plan) || (plan?.status === 'resumed' && work.state === 'awaiting_acceptance' &&
        phaseRequestPending(snapshot?.phase, work)))) || waitingForAgent(work.recoveryRequest, work.stopId)
    })
    if (!pending) return
    const timer = window.setTimeout(() => setRevision(value => value + 1), 4000)
    return () => window.clearTimeout(timer)
  }, [projectId, snapshot, initialProposalWP, initialProposalTarget, executionWP, selectedRevision])

  useEffect(() => {
    const selected = requested.current
    if (!selected || !snapshot) return
    requested.current = null
    const gate = snapshot.overview.gates.find(row => row.requestId === selected.id)
    const current = gate && scheduledRequest(snapshot, gate)
    const mayReview = selected.target || (current?.allowedDecisions?.length && myDecisions?.some(item =>
      item.requestId === current.id && Date.parse(item.expires) > Date.now()))
    if (gate && current && mayReview && (!selected.target || (current.target.candidateSHA === selected.target.candidateSHA
      && current.target.manifestSHA256 === selected.target.manifestSHA256))
      && Date.now() < decisionDeadline(snapshot.overview, gate, current)) {
      const target = document.getElementById(requestElementId(current.id))
      if (target) {
        target.focus({ preventScroll: true })
        target.scrollIntoView({ block: 'start' })
        return
      }
    }
    if (!snapshot.phase?.requests?.[selected.id]?.decision) setSelectionChanged(true)
  }, [snapshot, myDecisions])

  function refresh(selected?: Gate) {
    if (selected) {
      reviewedRequests.current = null
      requested.current = selected
      setSelectionChanged(false)
      // Selecting a new review target clears the previous form and reason.
      updateRead({ type: 'reset' })
    }
    setRevision(v => v + 1)
  }

  async function start() {
    if (!canStart || starting || !projectId || snapshot?.phase) return
    setStarting(true)
    setStartError(null)
    const controller = new AbortController()
    startPost.current = controller
    try {
      // Each registered project has one phase and its own operation ledger.
      await read(path + 'start', { method: 'POST', signal: controller.signal,
        headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ key: 'web-start' }) })
      if (!controller.signal.aborted) onProjectRefresh?.(t('Phase started.', 'Phase を開始しました。'))
    } catch (err) {
      if (!controller.signal.aborted) {
        if (err instanceof ApiError && [401, 403, 404, 409, 410].includes(err.status)) onProjectRefresh?.(explain(err, t))
        else setStartError(err)
      }
    } finally { if (!controller.signal.aborted) setStarting(false) }
  }

  const phase = snapshot?.phase
  const feedback = <ReadFeedback state={reading} onRetry={reading.value ? undefined : () => refresh()} t={t} />
  function executionPanel(work: Work, plan: PlanRevision) {
    if (!projectId || !phase || !snapshot || !onProjectRefresh || work.id !== plan.wp ||
      plan.projectId !== projectId || plan.phase !== phase.phase) return null
    const overview = snapshot.overview
    const request = work.recoveryRequest
    const source = [request, ...(work.recoveryHistory ?? [])].find(item => item && item.projectId === projectId &&
      item.wp === work.id && item.stopId === plan.stopId && item.id === plan.requestId && item.proposalDigest === plan.proposalDigest &&
      item.review?.action === 'approve' && item.review.proposalDigest === plan.proposalDigest &&
      item.preparation?.id === plan.preparationId && item.preparation?.status === 'draft')
    const authorized = overview.actor.toLowerCase() === overview.owner.toLowerCase() && !overview.revoked &&
      work.stopId === plan.stopId && !!source && source === request && phase.planSHA256 === plan.oldPlanSHA256
    return <ExecutionPlan key={selectedRevision || plan.wp} projectId={projectId} name={projectName || projectId} plan={plan}
      owner={overview.owner} login={overview.actor} revision={selectedRevision} source={source} authorized={authorized} grantExpiry={overview.expires}
      onRefresh={onProjectRefresh} t={t}>
      {plan.status === 'resumed' && <><ExecutionEvidence work={work} plan={plan} phase={phase} overview={overview} projectName={projectName || projectId}
        path={path} revisionLinks={revisionLinks} myDecisions={myDecisions} reviewedTarget={reviewedExecutionTarget} onReviewTarget={setReviewedExecutionTarget} onRefresh={onProjectRefresh} t={t} /><div className="grid gap-2 rounded-os border border-line p-3 text-sm">
          <h2 className="font-semibold">{t('Project budget', 'プロジェクトの予算')}</h2>
          <dl className="rdad-facts grid-cols-3 gap-x-3">
            <Item name={t('Spent', '消費')}>{overview.budget.spent}</Item>
            <Item name={t('Reserved', '予約中')}>{overview.budget.reserved}</Item>
            <Item name={t('Remaining', '残額')}>{overview.budget.remaining}</Item>
          </dl>
        </div></>}
    </ExecutionPlan>
  }
  if (projectId && executionWP && snapshot) {
    const work = phase?.work[executionWP]
    return <div className="grid min-w-0 gap-3">
      {feedback}
      {work?.planRevision && executionPanel(work, work.planRevision) ||
        <p role="status">{t('The selected execution plan is unavailable. Check current project work.', '選んだ実行計画を取得できません。プロジェクトの現在の作業を確認してください。')}</p>}
    </div>
  }
  if (projectId && initialProposalWP && snapshot && onProjectRefresh) {
    const work = phase?.work[initialProposalWP]
    const current = work?.recoveryRequest
    const selected = [current, ...(work?.recoveryHistory ?? [])].find(request => request &&
      request.projectId === projectId && request.wp === initialProposalWP && !!initialProposalTarget &&
      proposalTarget(request) === initialProposalTarget && (!draftOnly || request.review?.action === 'approve'))
    const overview = snapshot.overview
    const mine = !!overview.owner && overview.actor.toLowerCase() === overview.owner.toLowerCase()
    const actionable = current && current.wp === initialProposalWP && current.projectId === projectId &&
      current.status === 'proposal' && !current.review && !!current.proposalDigest && current.stopId === work?.stopId &&
      !!work?.canRequestRecovery && !!proposalReviews?.includes(initialProposalWP) && mine && !overview.revoked &&
      phase?.planVersion === overview.planVersion
    if (selected && work?.planRevision?.requestId === selected.id && work.planRevision.proposalDigest === selected.proposalDigest) {
      const combined = executionPanel(work, work.planRevision)
      if (combined) return <>{feedback}{combined}</>
    }
    return <div className="grid min-w-0 gap-3">
      {feedback}
      {selected ? <ProposalReviewPanel key={initialProposalTarget} projectId={projectId} projectName={projectName || projectId}
        request={selected} phase={phase?.phase || ''} login={overview.actor} owner={overview.owner}
        hasExecutionPlan={work?.planRevision?.requestId === selected.id} currentStop={selected === current && selected.stopId === work?.stopId} canReview={!!actionable && selected === current}
        expires={overview.expires} onRefresh={onProjectRefresh} t={t} />
        : <p role="status" className="text-sm">{t('The selected proposal is no longer available. Check the project’s current work.',
          '選んだ変更案を取得できません。プロジェクトの現在の作業を確認してください。')}</p>}
      {actionable && current !== selected && <a className={button + ' justify-self-start'} href={proposalLink(projectId, initialProposalWP, current)}>
        {t('Review the current proposal', '最新の変更案を確認して判断')}</a>}
    </div>
  }
  const linkedRequest = initialRequestId ? phase?.requests?.[initialRequestId] : undefined
  const linkedRequestStatus = linkedRequest?.decision
    ? t('This request already has a decision.', 'この依頼は判断済みです。')
    : linkedRequest && (linkedRequest.state === 'expired' || Date.parse(linkedRequest.expires) <= Date.now())
      ? t('The request has expired.', 'この依頼は期限切れです。')
      : linkedRequest?.state === 'superseded' ? t('This request has been replaced.', 'この依頼は新しい版に更新されました。') : ''
  const linkedWork = linkedRequest && phase?.work[linkedRequest.wp]
  const showLinkedDecision = linkedWork?.requestId === initialRequestId && linkedRequest &&
    (linkedRequest.decision || (linkedRequest.state === 'pending' && !linkedRequestStatus))
  if (projectId && initialRequestId && snapshot && !showLinkedDecision) {
    return <section className={panel + ' grid justify-items-start gap-3'}>
      {feedback}
      <p role="status">{linkedRequestStatus || t('This request is no longer available.', 'この依頼は現在操作できません。')}</p>
      <a className={button} href={'#projects/' + encodeURIComponent(projectId)}>{t('Open project', 'プロジェクトを開く')}</a>
    </section>
  }
  const status = !linkedRequest?.decision && (linkedRequestStatus || (selectionChanged
    ? t('This decision is no longer current. Check the schedule.', '判断要求が更新または終了しました。判断予定を確認してください。') : ''))
  const Title = projectId ? 'h2' : 'h1'
  return <div className="grid min-w-0 gap-4">
    <header className="flex min-w-0 flex-wrap items-center justify-between gap-3">
      <div className="min-w-0"><Title className="break-all text-xl font-semibold">{phase?.phase ?? t('RDAD phase', 'RDAD Phase')}</Title>
        {phase && <p className="rdad-meta text-sm text-soft"><span>{phase.goal}</span><span>{phase.planVersion}</span></p>}</div>
      <button type="button" data-testid="rdad-refresh" className={button} onClick={() => projectId ? onProjectRefresh?.('') : refresh()}>
        <RefreshCw className="size-4" />{t('Refresh', '更新')}</button>
    </header>
    {feedback}
    {snapshot && <>
      {projectId ? <details className={panel}>
        <summary className="cursor-pointer text-sm">{t('Permissions and scheduled decisions', '権限と判断予定')}</summary>
        <Grant snapshot={snapshot} onReview={refresh} t={t} />
      </details> : <Grant snapshot={snapshot} onReview={refresh} t={t} />}
      {status && <p role="status" className="text-sm text-amber-os">{status}</p>}
      {!phase && <div className={panel + ' grid justify-items-start gap-3'}><p>{remoteHistoryOnly
        ? t('Previous registration. Open the linked repository to view the source issues.', '以前の登録履歴です。起点 Issue は紐付け先のリポジトリで確認できます。')
        : t('Phase not started.', 'Phase 開始前')}</p>
        {!remoteHistoryOnly && projectId && (canStart
          ? <button data-testid="project-start" type="button" className={button} onClick={() => void start()} disabled={starting}>{t('Start phase', 'Phase を開始')}</button>
          : <p className="text-sm text-soft">{t('Waiting for the project owner to start.', 'プロジェクトオーナーの開始を待っています。')} {owner || snapshot.overview.owner}</p>)}
        {startError != null && <p role="alert">{explain(startError, t)}</p>}
      </div>}
      {phase && Object.values(phase.work).filter(work => !initialRequestId || work.requestId === initialRequestId).map(work => {
        const request = work.requestId ? phase.requests?.[work.requestId] : undefined
        const evidenceHeld = work.blockedKind === 'signed_evidence'
        const stoppedGate = work.state === 'awaiting_acceptance' && request && acceptanceStopped(request, snapshot.overview, Date.now())
        const myDecision = work.state === 'awaiting_acceptance' && request?.state === 'pending' &&
          myDecisions?.some(item => item.requestId === request.id)
        const comparison = phase.comparisons?.[work.id]
        const earlierProposals = work.recoveryHistory?.filter(record => record.proposalDigest) ?? []
        const attempts = work.attempts ?? []
        const execution = attempts.at(-1)
        const canStop = execution?.generation && !execution.terminated && ['building','verifying','reconciling'].includes(work.state) &&
          snapshot.overview.role === 'owner' && snapshot.overview.operations.includes('cancel') &&
          !snapshot.overview.revoked && Date.now() < Date.parse(snapshot.overview.expires)
        const checks = checksFor(attempts)
        const current = request && matchingCheck(request, checks)
        const revisionLink = revisionLinks?.find(link => link.wp === work.id && link.revisionDigest === work.planRevision?.revisionDigest)
        const prior = Object.values(phase.requests ?? {}).filter(r => r.wp === work.id && r.id !== request?.id)
        return <article key={work.id} data-testid="rdad-work" className={panel + ' grid gap-4'}>
          <div className="flex flex-wrap items-baseline justify-between gap-2"><h2 className="break-all text-lg font-semibold">{work.id}</h2>
            <span className="break-all text-sm text-cyan-os">{stoppedGate ? t('Acceptance on hold', '受入判断は停止中') :
              myDecision ? t('Your decision needed', 'あなたの判断待ち') : work.state === 'awaiting_proposal' && work.stopId
                ? t('Stopped', '停止') : workLabel(work.state, t)}</span></div>
          {work.state === 'awaiting_proposal' && !work.stopId && <p className="text-sm">{t('ARUN is working.', 'ARUN が作業中です。')}</p>}
          {canStop && execution && <ExecutionStop key={execution.id} target={work.id + ' / ' + execution.id}
            save={async (reason, key) => {
              await read(path + 'cancel', {method: 'POST', headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({key, wp: work.id, executionId: execution.id, generation: execution.generation, reason, activeOnly: true})})
              setRevision(value => value + 1)
            }} t={t} />}
          {work.state === 'blocked' && work.reason && /^(no worker for required OS|missing capability|isolated Native worker unavailable)/.test(work.reason) &&
            <p className="text-sm text-amber-os">{t('Target unverified. A compatible execution environment is required.', '対象は未検証です。実行要件を満たす環境が必要です。')}</p>}
          {work.reason && <p className="break-words text-sm text-amber-os">{recoveryReason(work.reason, t)}</p>}
          {evidenceHeld && <p className="text-sm">{evidenceRecoveryStep(snapshot.overview.owner, snapshot.overview.actor, t)}</p>}
          {!evidenceHeld && projectId && onProjectRefresh && (!work.planRevision?.approvedAt || work.stopId && work.stopId !== work.planRevision.stopId) && <WorkRecovery key={work.stopId ?? ''} projectId={projectId} wp={work.id} recovery={work}
            owner={snapshot.overview.owner} login={snapshot.overview.actor} canReviewProposal={!!proposalReviews?.includes(work.id)} onRefresh={onProjectRefresh} t={t} />}
          {projectId && work.recoveryRequest?.proposalDigest && (!work.planRevision?.approvedAt || work.planRevision.requestId !== work.recoveryRequest.id) && <a className={button + ' justify-self-start'}
            href={proposalLink(projectId, work.id, work.recoveryRequest)}>
            {proposalReviews?.includes(work.id) && !work.recoveryRequest.review
              ? t('Review proposal', '変更案を確認') : t('Proposal record', '変更案の記録')}</a>}
          {projectId && earlierProposals.length > 0 && <details className="min-w-0 border-t border-line pt-3">
            <summary className="cursor-pointer text-sm">{t('Earlier plan proposals', '過去の変更案')} ({earlierProposals.length})</summary>
            <ul className="mt-2 grid gap-2 text-sm">{earlierProposals.map(record =>
              <li key={record.id}><a className="text-cyan-os underline" href={proposalLink(projectId, work.id, record)}>
                {record.review ? proposalOutcome(record.review.action, t) : t('View previous proposal', '過去の変更案を表示')}
              </a>{record.requestedAt && <time className="ml-2 text-soft" dateTime={record.requestedAt}>{when(record.requestedAt)}</time>}</li>)}</ul></details>}
          {projectId && work.planRevision && !work.planRevision.approvedAt && <a className={button + ' justify-self-start'} href={executionLink(projectId, work.id, work.planRevision.revisionDigest)}>
            {t('Restart plan', '再開計画')}</a>}
          {projectId && revisionLink && revisionLink.status !== 'result' && <a className={button + ' justify-self-start'}
            href={executionLink(projectId, work.id, revisionLink.revisionDigest)}>{revisionLinkLabel(revisionLink.status, t)}</a>}
          {work.state === 'blocked' && work.recovery && !work.stopId && !work.recoveryRequest && <>
            <dl className="grid gap-3 sm:grid-cols-2">
              <Item name={t('Recovery owner', '再開担当')}>{work.recovery.owner}</Item>
              <Item name={t('Target OS', '対象 OS')}>{work.recovery.targetOS}</Item>
            </dl>
            {work.blockedKind === 'preflight' && <p className="text-sm text-soft">
              {t('Once the execution requirements are met, the owner can check whether work can restart.', '実行条件が整ったら、オーナーが再開できるか確認します。')}
            </p>}
          </>}
          {Object.entries(work.publications ?? {}).filter(([, record]) => record.status === 'conflict').map(([operation, record]) =>
            <PublicationConflict key={operation} operation={operation} record={record} t={t} />)}
          {comparison && <BrowserComparison comparison={comparison} t={t} />}
          <Attempts wp={work.id} archivePath={phase?.evidenceArchived ? path : undefined} attempts={attempts} checks={checks} t={t} />
          {request && !evidenceHeld && (projectId && request.state === 'pending' && !!request.allowedDecisions?.length && !reviewedRequests.current?.has(reviewTargetKey(request))
            ? <div className="grid justify-items-start gap-2 text-sm">
              <p>{t('Candidate updated.', '候補が更新されました。')}</p>
              <button type="button" className={button} onClick={() => refresh(request)}>{t('Review the current candidate', '最新の候補を確認')}</button>
            </div> : <DecisionForm key={reviewTargetKey(request)} request={request} overview={snapshot.overview} current={current} path={path} projectName={projectName} decisionExpires={myDecisions?.find(item => item.requestId === request.id)?.expires} onRefresh={message => onProjectRefresh?.(message)}
              onReview={projectId ? () => refresh(request) : undefined} refreshVersion={refreshVersion} t={t} />)}
          {!!prior.length && <details className="min-w-0 border-t border-line pt-3">
            <summary className="cursor-pointer text-sm">{t('Earlier gate requests', '過去の判断要求')} ({prior.length})</summary>
            {prior.map(r => <div key={r.id} className="mt-3 grid min-w-0 gap-2">
              <p className="rdad-meta text-sm"><code>{r.id}</code><span className="text-soft">{r.state}</span></p><TargetView target={r.target} t={t} />
              {r.decision && <div className="grid gap-1 text-sm">
                <p className="rdad-meta"><strong>{actionName(r.decision.action, t)}</strong><span>{r.decision.actor}</span><time dateTime={r.decision.at}>{when(r.decision.at)}</time></p>
                {r.decision.reason && <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{r.decision.reason}</p>}
              </div>}
            </div>)}</details>}
        </article>
      })}
      {!!phase?.events?.length && <details className={panel}>
        <summary className="cursor-pointer font-medium">{t('Phase history', 'Phase 履歴')} ({phase.events.length})</summary>
        <ol className="mt-3 grid gap-2">{phase.events.map(e => <li key={e.sequence} className="grid gap-1 border-t border-line pt-2 text-sm">
          <p className="font-medium">{e.action === 'recovery_proposal_reviewed' ? t('Plan proposal decision recorded', '変更案への判断を記録') : e.action === 'plan_revision_approved' ? t('Revised execution plan approved', '改訂した実行計画を承認') : e.action}</p>
          <p className="rdad-meta text-soft"><time dateTime={e.at}>{when(e.at)}</time><span>{e.actor}</span>{e.wp && <span>{e.wp}</span>}</p>
          {projectId && e.action === 'plan_revision_approved' && e.wp && e.targetSHA256 && phase.work[e.wp]?.planRevision?.revisionDigest === e.targetSHA256 &&
            <a data-testid="execution-plan-record" className="justify-self-start text-cyan-os underline" href={executionLink(projectId, e.wp, e.targetSHA256)}>{t('View the approved plan and result', '承認済みの計画と実行記録を見る')}</a>}
          {e.requestId && <dl className="rdad-facts text-xs"><div><dt>{t('Request ID', '要求 ID')}</dt>
            <dd className="rdad-meta"><code>{e.requestId}</code>
              {e.action === 'recovery_proposal_reviewed' && (e.decision === 'approve' || e.decision === 'decline')
                ? <span>{proposalOutcome(e.decision, t)}</span> : <>{e.decision && e.decision !== 'decline' && <span>{actionName(e.decision, t)}</span>}{e.outcome && <span>{e.outcome}</span>}</>}
            </dd></div></dl>}
          {e.reason && <p className="whitespace-pre-wrap break-words text-soft">{e.reason}</p>}
        </li>)}</ol></details>}
    </>}
  </div>
}
