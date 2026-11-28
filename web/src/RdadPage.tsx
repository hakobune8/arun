import { useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { RefreshCw } from 'lucide-react'

type T = (en: string, ja: string) => string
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
type Condition = { id: string; path: string; status: string; expected_sha256: string; artifact_sha256?: string; reason?: string }
type Verification = {
  status: string; manifest_sha256?: string; reason?: string
  manifest: {
    commit: string; contract_version: string; contract_sha256: string
    actual_os: string; target_os: string; arch: string; retry: boolean; conditions?: Condition[]; observed_at: string
    outputs?: { path: string; sha256: string }[]
  }
}
type Attempt = {
  id: string; number: number; state: string; baseSHA: string; candidateSHA?: string
  verification?: Verification; rechecks?: Verification[]
}
type Check = { attempt: Attempt; recheck: number; result: Verification }
type Publication = {
  status: string; remote: string; ref: string; expectedOld: string; observedSHA?: string
  executionId: string; candidateSHA: string; reason?: string
  recovery?: { owner: string; resumeCondition: string }
}
type Work = {
  id: string; state: string; reason?: string; blockedKind?: string; requestId?: string; attempts?: Attempt[]
  publications?: Record<string, Publication>
  recovery?: { owner: string; targetOS: string }
}
type BrowserObservation = {
  commit: string; artifactSHA256: string; image: string; verifierSHA256: string
  os: string; arch: string; browser: string; browserVersion: string; status: string; receiptSHA256: string
  executionID?: string; manifestSHA256?: string; checks: { name: string; status: string }[]
}
type Comparison = { initial?: BrowserObservation; candidate?: BrowserObservation }
type Phase = {
  comparisons?: Record<string, Comparison>
  goal: string; phase: string; planVersion: string; planSHA256: string
  work: Record<string, Work>; requests?: Record<string, Gate>
  events?: { sequence: number; at: string; wp?: string; actor: string; action: string; reason?: string; requestId?: string; targetSHA256?: string; decision?: Action; outcome?: string }[]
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

class ApiError extends Error {
  status: number
  constructor(status: number, detail: string) {
    super(detail)
    this.status = status
  }
}

async function read<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch('/api/rdad/' + path, { cache: 'no-store', ...init })
  if (!res.ok) {
    const problem = await res.json().catch(() => ({}))
    throw new ApiError(res.status, typeof problem.error === 'string' ? problem.error : res.statusText)
  }
  return res.json()
}

function explain(err: unknown, t: T): string {
  if (err instanceof ApiError) {
    const hints: Record<number, string> = {
      401: t('Sign in again.', '再度サインインしてください。'),
      403: t('Permission denied. Review the current grant.', '権限がありません。現在の委譲内容を確認してください。'),
      409: t('This request has changed or already has a decision. Refresh to review it.', '判断対象の変更または判断の競合があります。更新して確認してください。'),
      410: t('This request has expired.', 'この判断要求は期限切れです。'),
    }
    return [String(err.status), hints[err.status], err.message].filter(Boolean).join(' · ')
  }
  return t('The server response could not be confirmed.', 'サーバーの応答を確認できませんでした。')
}

function PublicationConflict({ operation, record, t }: { operation: string; record: Publication; t: T }) {
  const absent = '0000000000000000000000000000000000000000'
  const commit = (value?: string) => value === absent ? t('Ref absent', 'ref なし') : value || t('Unavailable', '記録なし')
  const condition = record.recovery?.resumeCondition
  const standardCondition = 'Review the remote ref and reconcile the competing change. Authorize a new publication grant with the reviewed ref and expected old commit before publishing again.'
  return <section data-testid="rdad-publication-conflict" className="min-w-0 rounded-os border border-amber-os p-3">
    <h3 className="font-semibold text-amber-os">{t('Publication conflict', '公開の競合')}</h3>
    <dl className="mt-3 grid min-w-0 gap-3 sm:grid-cols-2">
      <Item name={t('Remote', '公開先')}>{record.remote}</Item>
      <Item name={t('Target ref', '対象 ref')}><code>{record.ref}</code></Item>
      <Item name={t('Expected old commit', '公開前の想定コミット')}><code>{commit(record.expectedOld)}</code></Item>
      <Item name={t('Observed remote commit', '競合時に観測したコミット')}><code>{commit(record.observedSHA)}</code></Item>
      <Item name={t('Candidate commit', '候補コミット')}><code>{record.candidateSHA}</code></Item>
      <Item name={t('Publication operation', '公開操作')}><code>{operation}</code></Item>
      <Item name={t('Recovery owner', '再開担当者')}>{record.recovery?.owner || t('Unavailable', '記録なし')}</Item>
      <Item name={t('Resume condition', '再開条件')}>{condition === standardCondition
        ? t(condition, '対象 ref を確認して競合した変更を調整してください。再度公開するには、確認した ref と公開前の想定コミットを指定した新しい公開権限を承認してください。')
        : condition || t('Unavailable', '記録なし')}</Item>
    </dl>
  </section>
}

function TargetView({ target, t }: { target: Target; t: T }) {
  return <dl data-testid="rdad-target" className="grid min-w-0 gap-3 rounded-os border border-line bg-void p-3 sm:grid-cols-2">
    <Item name={t('Contract version', '契約版')}>{target.contractVersion}</Item>
    <Item name={t('Candidate commit', '候補 commit')}><code>{target.candidateSHA}</code></Item>
    <Item name="Contract SHA-256"><code>{target.contractSHA256}</code></Item>
    <Item name="Manifest SHA-256"><code>{target.manifestSHA256}</code></Item>
    <div className="min-w-0 sm:col-span-2"><dt className="text-xs text-soft">{t('Artifacts', '成果物')}</dt>
      {(target.artifacts ?? []).map(a => <dd key={a.path + a.sha256} className="mt-2 grid gap-1 break-all text-sm"><span>{a.path}</span><code>{a.sha256}</code></dd>)}
    </div>
  </dl>
}

function useDeadlineClock(expires: number) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const check = () => setNow(Date.now())
    const timer = Number.isFinite(expires) && expires > now
      ? window.setTimeout(check, Math.min(Math.max(0, expires - Date.now() + 1), 2147483647))
      : undefined
    window.addEventListener('focus', check)
    return () => { window.clearTimeout(timer); window.removeEventListener('focus', check) }
  }, [expires, now])

  return [now, setNow] as const
}

function DecisionForm({ request, overview, current, t }: { request: Gate; overview: Overview; current?: Check; t: T }) {
  const [reason, setReason] = useState('')
  const [sending, setSending] = useState(false)
  const [retry, setRetry] = useState<Submission | null>(null)
  const [saved, setSaved] = useState<Decision | null>(null)
  const [locked, setLocked] = useState(false)
  const [error, setError] = useState('')
  const [needsLogin, setNeedsLogin] = useState(false)
  const reasonTooLong = new TextEncoder().encode(reason.trim()).length > 2048
  const inFlight = useRef(false)
  const expires = Math.min(Date.parse(request.expires), Date.parse(overview.expires))
  const [now, setNow] = useDeadlineClock(expires)
  const expired = !Number.isFinite(expires) || now >= expires

  const decision = saved ?? request.decision
  const allowed = request.allowedDecisions ?? []
  const granted = allowed.length > 0 && overview.operations.includes('decide') && !overview.revoked
  const canDecide = request.state === 'pending' && !decision && granted && current?.result.status === 'Pass' && !expired && !locked
  const payload = (action: Action): Submission => ({ requestId: request.id, target: request.target, action, reason: reason.trim() })

  async function submit(body: Submission) {
    if (inFlight.current || !canDecide || reasonTooLong || !body.reason || !allowed.includes(body.action)) return
    if (Date.now() >= expires) { setNow(Date.now()); return }
    inFlight.current = true
    setSending(true)
    setError('')
    try {
      const result = await read<Phase>('decide', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      })
      const acknowledgment = result.requests?.[request.id]?.decision
      if (!acknowledgment || acknowledgment.actor.toLowerCase() !== overview.actor.toLowerCase() || acknowledgment.action !== body.action || acknowledgment.reason !== body.reason) {
        setLocked(true)
        setError(t('Refresh to verify the recorded decision.', '更新して記録された判断を確認してください。'))
      } else {
        setSaved(acknowledgment)
      }
      setRetry(null)
    } catch (err) {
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
    <div className="flex flex-wrap items-baseline justify-between gap-2"><h3 className="font-semibold">Human Gate</h3>
      <span className="text-sm text-amber-os">{decision ? actionName(decision.action, t) : request.state}</span></div>
    <dl className="grid gap-3 sm:grid-cols-3">
      <Item name={t('Request ID', '要求 ID')}>{request.id}</Item>
      <Item name={t('Decision owner', '判断責任者')}>{request.owner}</Item>
      <Item name={t('Decision deadline', '判断期限')}>{when(request.expires)}</Item>
    </dl>
    <TargetView target={request.target} t={t} />
    <div data-testid="rdad-current-verification" data-manifest-sha256={current?.result.manifest_sha256} className="grid gap-2">
      <h4 className="text-sm font-semibold">{t('Verification for this decision', 'この判断対象の検証結果')}</h4>
      {current ? <CheckDetails check={current} t={t} /> : <p role="alert" className="text-sm text-amber-os">
        {t('The matching verification is unavailable. Refresh to review this request.', '対象の manifest と一致する検証結果がありません。更新して確認してください。')}</p>}
    </div>
    {decision ? <div role="status" className="break-words rounded-os border border-line p-3 text-sm">
      <strong>{actionName(decision.action, t)}</strong> · {decision.actor} · {when(decision.at)}
      <p className="mt-1 whitespace-pre-wrap">{decision.reason}</p>
      {saved && <p className="mt-2 text-soft">{t('Refresh to view the updated phase.', '更新すると判断後の Phase を確認できます。')}</p>}
    </div> : request.state === 'pending' && <>
      {expired && <p role="status" className="text-sm text-amber-os">{t('Decision deadline passed.', '判断期限を過ぎています。')}</p>}
      <p data-testid="rdad-wp-permissions" className="text-sm text-soft">{granted
        ? t('Your decisions for this WP', 'この WP で可能な判断') + ' · ' + allowed.map(action => actionName(action, t)).join(', ')
        : t('You have read-only access to this WP request.', 'この WP の判断要求は閲覧のみです。')}</p>
      <label className="grid gap-1.5 text-sm">{t('Decision reason', '判断理由')}
        <textarea data-testid="rdad-reason" rows={2} maxLength={2048} value={reason} disabled={!canDecide || sending || !!retry}
          onChange={e => setReason(e.target.value)} className="w-full resize-y rounded-os border border-line bg-void p-2 text-ink focus:border-cyan-os" /></label>
      {reasonTooLong && <p className="text-sm text-amber-os">{t('The reason must fit in 2048 UTF-8 bytes.', '判断理由は UTF-8 で 2048 バイト以内にしてください。')}</p>}
      <div className="flex flex-wrap gap-2">{(['approve', 'return', 'reject'] as const).map(action =>
        <button key={action} type="button" data-testid={'rdad-' + action} disabled={!canDecide || sending || !!retry || reasonTooLong || !reason.trim() || !allowed.includes(action)}
          onClick={() => void submit(payload(action))} className={button}>{actionName(action, t)}</button>)}</div>
      {retry && <button type="button" disabled={sending || !canDecide} className={button} onClick={() => void submit(retry)}>{t('Resend the same decision', '同じ判断を再送')}</button>}
    </>}
    {error && <p role="alert" data-testid="rdad-error" className="break-words text-sm text-red-os">{error}</p>}
    {needsLogin && <a className="text-sm text-cyan-os underline" href="/auth/login">{t('Sign in', 'サインイン')}</a>}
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
  return <div className="grid gap-2 rounded-os border border-line p-3">
    <p className="break-all text-sm font-medium">
      {t('Attempt', '試行')} #{attempt.number} · {recheck ? t('Reverification', '再検証') + ' #' + recheck : t('Initial verification', '初回検証')} · {result.status}
    </p>
    <dl className="grid min-w-0 gap-2 sm:grid-cols-2">
      <Item name={t('Attempt ID', '試行 ID')}>{attempt.id}</Item>
      <Item name={t('Candidate commit', '候補 commit')}><code>{manifest.commit}</code></Item>
      <Item name={t('Contract version', '契約版')}>{manifest.contract_version}</Item>
      <Item name="Manifest SHA-256"><code>{result.manifest_sha256 ?? '—'}</code></Item>
      <Item name={t('Actual OS / architecture', '実行 OS / アーキテクチャ')}>{manifest.actual_os} / {manifest.arch}</Item>
      <Item name={t('Target OS', '対象 OS')}>{manifest.target_os}</Item>
      <Item name={t('Verified at', '検証日時')}>{when(manifest.observed_at)}</Item>
    </dl>
    {result.reason && <p className="break-words text-sm">{result.reason}</p>}
    {!!manifest.outputs?.length && <dl data-testid="rdad-verified-outputs" className="grid min-w-0 gap-2 rounded-os bg-void p-2">
      <dt className="text-xs text-soft">{t('Verified build outputs', '検証済みビルド成果物')}</dt>
      {manifest.outputs.map(output => <dd key={output.path} className="grid min-w-0 gap-1 break-all text-sm">
        <span>{output.path}</span><code>{output.sha256}</code></dd>)}
    </dl>}
    {(manifest.conditions ?? []).map(c => <div key={c.id} className="grid min-w-0 gap-2 rounded-os bg-void p-2">
      <p className="break-all text-sm">{c.id} · {c.path} · {c.status}</p>
      <dl className="grid min-w-0 gap-2 sm:grid-cols-2">
        <Item name={t('Expected SHA-256', '期待 SHA-256')}><code>{c.expected_sha256}</code></Item>
        <Item name={t('Observed SHA-256', '実測 SHA-256')}><code>{c.artifact_sha256 ?? '—'}</code></Item>
      </dl>{c.reason && <p className="break-words text-xs text-soft">{c.reason}</p>}
    </div>)}
  </div>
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
              <Item name="Commit"><code>{observation.commit}</code></Item>
              <Item name={t('Distribution artifact SHA-256', '配布物 SHA-256')}><code>{observation.artifactSHA256}</code></Item>
              <Item name={t('Browser', 'ブラウザ')}>{observation.browser} {observation.browserVersion}</Item>
              <Item name={t('Actual OS / architecture', '実行 OS / アーキテクチャ')}>{observation.os} / {observation.arch}</Item>
              <Item name={t('Worker image', 'ワーカーイメージ')}><code>{observation.image}</code></Item>
              <Item name={t('Verifier SHA-256', '検証器 SHA-256')}><code>{observation.verifierSHA256}</code></Item>
              <Item name={t('Verification receipt SHA-256', '検証記録 SHA-256')}><code>{observation.receiptSHA256}</code></Item>
              {observation.executionID && <Item name={t('Execution ID', '実行 ID')}><code>{observation.executionID}</code></Item>}
              {observation.manifestSHA256 && <Item name={t('Verification manifest SHA-256', '検証マニフェスト SHA-256')}><code>{observation.manifestSHA256}</code></Item>}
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

function Attempts({ attempts, checks, t }: { attempts: Attempt[]; checks: Check[]; t: T }) {
  return <details data-testid="rdad-verification-history" className="min-w-0 rounded-os border border-line p-3">
    <summary className="cursor-pointer text-sm font-medium">{t('Verification history', '検証履歴')} ({checks.length})</summary>
    {attempts.filter(a => !a.verification && !a.rechecks?.length).map(a => <p key={a.id} className="mt-2 break-all text-sm">
      {t('Attempt', '試行')} #{a.number} · {a.id} · {a.state}</p>)}
    {checks.map(check => <div key={check.attempt.id + '/' + check.recheck} className="mt-2" data-testid="rdad-verification-record"
      data-manifest-sha256={check.result.manifest_sha256} data-kind={check.recheck ? 'recheck' : 'initial'}>
      <CheckDetails check={check} t={t} />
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

function requestElementId(id: string) {
  return 'rdad-decision-' + id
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
      <Item name={t('Signed in as', 'ログイン中の主体')}>{overview.actor} · {overview.role}</Item>
      <Item name={t('Grant owner', '委譲元')}>{overview.owner}</Item>
      <Item name={t('Plan version', '計画版')}>{overview.planVersion}</Item>
      <Item name={t('Grant expires', '委譲期限')}>{when(overview.expires)}{overview.revoked && ' · ' + t('Revoked', '取消済み')}</Item>
      <Item name={t('Operations across visible WPs', '閲覧可能な WP 全体の許可操作')}>{overview.operations?.join(', ') || '—'}</Item>
    </dl>
    <div className="my-4 grid grid-cols-2 gap-2 rounded-os bg-void p-3 text-sm sm:grid-cols-4">
      {[[t('Budget', '総予算'), budget.total], [t('Reserved', '予約済み'), budget.reserved], [t('Spent', '消費済み'), budget.spent], [t('Remaining', '残予算'), budget.remaining]].map(([name, value]) =>
        <div key={name}><div className="text-xs text-soft">{name}</div><div>{value}</div></div>)}
    </div>
    <h3 className="text-sm font-medium">{t('Scheduled human decisions', '予定された人間の判断')}</h3>
    {overview.gates?.length ? <ul className="mt-2 grid gap-2">{overview.gates.map(g =>
      <li key={g.wp} className="flex flex-wrap gap-x-3 gap-y-1 break-all text-sm"><ScheduledDecision gate={g} snapshot={snapshot} onReview={onReview} />
        <span>{triggers[g.trigger] ?? g.trigger}</span><span>{t('Judge', '判断者')} · {g.judge}</span>
        {g.expires && <span>{t('Due', '期限')} · {when(g.expires)}</span>}</li>)}</ul> :
      <p className="mt-1 text-sm text-soft">{t('No human decisions scheduled.', '予定された人間の判断はありません。')}</p>}
    {overview.notice && <p className="mt-2 break-words text-sm text-amber-os">{overview.notice}</p>}
  </section>
}

export default function RdadPage({ language }: { language: 'ja' | 'en' }) {
  const t: T = (en, ja) => language === 'ja' ? ja : en
  const [revision, setRevision] = useState(0)
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null)
  const requested = useRef<Gate | null>(null)
  const [selectionChanged, setSelectionChanged] = useState(false)
  const [failure, setFailure] = useState<{ error: unknown } | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    const init = { signal: controller.signal }
    Promise.all([read<Overview>('overview', init), read<Phase>('state', init).catch(err => {
      if (err instanceof ApiError && err.status === 404) return null
      throw err
    })]).then(([overview, phase]) => {
      if (!controller.signal.aborted) setSnapshot({ overview, phase })
    }).catch(err => { if (!controller.signal.aborted) setFailure({ error: err }) })
    return () => controller.abort()
  }, [revision])

  useEffect(() => {
    const selected = requested.current
    if (!selected || !snapshot) return
    requested.current = null
    const gate = snapshot.overview.gates.find(row => row.wp === selected.wp && row.requestId === selected.id)
    const current = gate && scheduledRequest(snapshot, gate)
    if (gate && current && current.target.candidateSHA === selected.target.candidateSHA
      && current.target.manifestSHA256 === selected.target.manifestSHA256
      && Date.now() < decisionDeadline(snapshot.overview, gate, current)) {
      const target = document.getElementById(requestElementId(current.id))
      if (target) {
        target.focus({ preventScroll: true })
        target.scrollIntoView({ block: 'start' })
        return
      }
    }
    setSelectionChanged(true)
  }, [snapshot])

  function refresh(selected?: Gate) {
    requested.current = selected ?? null
    setSelectionChanged(false)
    // Only explicit review loads a new target. Clear the previous form and reason.
    setSnapshot(null)
    setFailure(null)
    setRevision(v => v + 1)
  }

  const phase = snapshot?.phase
  return <div className="grid min-w-0 gap-4">
    <header className="flex min-w-0 flex-wrap items-center justify-between gap-3">
      <div className="min-w-0"><h1 className="break-all text-xl font-semibold">{phase?.phase ?? t('RDAD phase', 'RDAD Phase')}</h1>
        {phase && <p className="break-all text-sm text-soft">{phase.goal} · {phase.planVersion}</p>}</div>
      <button type="button" data-testid="rdad-refresh" className={button} onClick={() => refresh()}>
        <RefreshCw className="size-4" />{t('Refresh', '更新')}</button>
    </header>
    {failure && <p role="alert" data-testid="rdad-error" className="break-words text-sm text-red-os">{explain(failure.error, t)}</p>}
    {failure?.error instanceof ApiError && failure.error.status === 401 && <a className="text-sm text-cyan-os underline" href="/auth/login">{t('Sign in', 'サインイン')}</a>}
    {!snapshot && !failure && <p role="status" className="text-sm text-soft">{t('Loading phase…', 'Phase を読み込み中…')}</p>}
    {snapshot && <>
      <Grant snapshot={snapshot} onReview={refresh} t={t} />
      {selectionChanged && <p role="status" className="text-sm text-amber-os">
        {t('This decision is no longer current. Review the updated schedule.', '選んだ判断要求は更新または終了しました。最新の判断予定を確認してください。')}
      </p>}
      {!phase && <p className={panel}>{t('This phase has not started.', 'この Phase は開始前です。')}</p>}
      {phase && Object.values(phase.work).map(work => {
        const request = work.requestId ? phase.requests?.[work.requestId] : undefined
        const comparison = phase.comparisons?.[work.id]
        const attempts = work.attempts ?? []
        const checks = checksFor(attempts)
        const current = request && matchingCheck(request, checks)
        const prior = Object.values(phase.requests ?? {}).filter(r => r.wp === work.id && r.id !== request?.id)
        return <article key={work.id} data-testid="rdad-work" className={panel + ' grid gap-4'}>
          <div className="flex flex-wrap items-baseline justify-between gap-2"><h2 className="break-all text-lg font-semibold">{work.id}</h2>
            <span className="break-all text-sm text-cyan-os">{work.state}</span></div>
          {(work.state === 'verified' || work.state === 'awaiting_acceptance') && <p className="text-sm text-soft">
            {work.state === 'awaiting_acceptance'
              ? t('Contract verified. Awaiting a human decision for this candidate.', '契約検証に合格しました。この候補は人による受入判断を待っています。')
              : t('Contract verified. This package finished its required checks.', '契約検証に合格しました。この WP の必須検査は完了しています。')}</p>}
          {work.state === 'accepted' && <p className="text-sm text-green-os">{t('Human acceptance recorded for this candidate.', 'この候補に対する受入判断が記録されています。')}</p>}
          {work.state === 'blocked' && work.reason && /^(no worker for required OS|missing capability|isolated Native worker unavailable)/.test(work.reason) &&
            <p className="text-sm text-amber-os">{t('Target unverified. A compatible execution environment is required.', '対象は未検証です。実行要件を満たす環境が必要です。')}</p>}
          {work.reason && <p className="break-words text-sm text-amber-os">{work.reason}</p>}
          {work.state === 'blocked' && work.recovery && <>
            <dl className="grid gap-3 sm:grid-cols-2">
              <Item name={t('Recovery owner', '再開担当')}>{work.recovery.owner}</Item>
              <Item name={t('Target OS', '対象 OS')}>{work.recovery.targetOS}</Item>
            </dl>
            {work.blockedKind === 'preflight' && <p className="text-sm text-soft">
              {t('Dispatch resumes after the requirement above is met.', '上記の実行条件を満たすと配車を再開します。')}
            </p>}
          </>}
          {Object.entries(work.publications ?? {}).filter(([, record]) => record.status === 'conflict').map(([operation, record]) =>
            <PublicationConflict key={operation} operation={operation} record={record} t={t} />)}
          {comparison && <BrowserComparison comparison={comparison} t={t} />}
          <Attempts attempts={attempts} checks={checks} t={t} />
          {request && <DecisionForm key={request.id} request={request} overview={snapshot.overview} current={current} t={t} />}
          {!!prior.length && <details className="min-w-0 border-t border-line pt-3">
            <summary className="cursor-pointer text-sm">{t('Earlier gate requests', '過去の判断要求')} ({prior.length})</summary>
            {prior.map(r => <div key={r.id} className="mt-3 grid min-w-0 gap-2">
              <p className="break-all text-sm">{r.id} · {r.state}</p><TargetView target={r.target} t={t} />
              {r.decision && <p className="whitespace-pre-wrap break-words text-sm">{actionName(r.decision.action, t)} · {r.decision.actor} · {when(r.decision.at)} · {r.decision.reason}</p>}
            </div>)}</details>}
        </article>
      })}
      {!!phase?.events?.length && <details className={panel}>
        <summary className="cursor-pointer font-medium">{t('Phase history', 'Phase 履歴')} ({phase.events.length})</summary>
        <ol className="mt-3 grid gap-2">{phase.events.map(e => <li key={e.sequence} className="grid gap-1 border-t border-line pt-2 text-sm">
          <p className="break-all">{when(e.at)} · {e.actor} · {e.wp} · {e.action}</p>
          {e.requestId && <p className="break-all text-xs text-soft">{t('Request ID', '要求 ID')} · {e.requestId} · {e.decision && actionName(e.decision, t)} · {e.outcome}</p>}
          {e.targetSHA256 && <p className="break-all text-xs text-soft">Target SHA-256 · <code>{e.targetSHA256}</code></p>}
          {e.reason && <p className="whitespace-pre-wrap break-words text-soft">{e.reason}</p>}
        </li>)}</ol></details>}
    </>}
  </div>
}
