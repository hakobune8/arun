import { useEffect, useRef, useState } from 'react'
import PlanPreparation from './PlanPreparation'
import { ApiError, read } from './rdadApi'
import type { T } from './rdadApi'
import { proposalOutcome, recoveryReason } from './recoveryState'
import type { ProposalAction, ProposalReview, RecoveryRequest } from './recoveryState'

const button = 'min-h-10 rounded-os border px-4 py-2 text-sm font-semibold disabled:cursor-not-allowed disabled:opacity-45'
const block = 'max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] rounded-os border border-line bg-void p-3 text-sm'

export function ReviewRecord({ review, t }: { review: ProposalReview; t: T }) {
  return <div data-testid="proposal-review-record" data-action={review.action} className="grid gap-1 break-words text-sm">
    <strong>{proposalOutcome(review.action, t)}</strong>
    <p>{t('Recorded by', '判断者')} · {review.actor} · <time dateTime={review.at}>{new Date(review.at).toLocaleString()}</time></p>
    {review.reason && <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{t('Decision reason', '判断理由')} · {review.reason}</p>}
  </div>
}

export default function ProposalReviewPanel({ projectId, projectName, request, phase, login, owner, currentStop, hasExecutionPlan, canReview, expires, onRefresh, t }: {
  projectId: string; projectName: string; request: RecoveryRequest; phase: string; login: string
  owner: string; currentStop: boolean; hasExecutionPlan?: boolean; canReview: boolean; expires: string; onRefresh: (message: string) => void; t: T
}) {
  const [reason, setReason] = useState('')
  const [sending, setSending] = useState(false)
  const [error, setError] = useState('')
  const [locked, setLocked] = useState(false)
  const [now, setNow] = useState(Date.now)
  const pending = useRef<AbortController | null>(null)
  const panel = useRef<HTMLElement>(null)
  const deadline = Date.parse(expires)
  const text = request.proposalDetail ?? request.detail
  const signed = request.result
  const agentProposal = signed?.outcome === 'proposal' && signed.detail === text
  const review = request.review
  const eligible = canReview && !!text && !!request.proposalDigest && !review && !locked && now < deadline
  const trimmed = reason.trim()
  const tooLong = new TextEncoder().encode(trimmed).length > 2048
  useEffect(() => {
    if (!hasExecutionPlan) {
      panel.current?.focus({ preventScroll: true })
      panel.current?.scrollIntoView({ block: 'start' })
    }
  }, [hasExecutionPlan])
  useEffect(() => () => pending.current?.abort(), [])
  useEffect(() => {
    if (!Number.isFinite(deadline) || now >= deadline) return
    const timer = window.setTimeout(() => setNow(Date.now()), Math.min(deadline - Date.now() + 1, 2147483647))
    return () => window.clearTimeout(timer)
  }, [deadline, now])

  async function submit(action: ProposalAction) {
    if (pending.current || !eligible || Date.now() >= deadline || tooLong || (action === 'decline' && !trimmed)) return
    const controller = new AbortController()
    pending.current = controller
    setSending(true)
    setError('')
    const body = { wp: request.wp, stopId: request.stopId, requestId: request.id, proposalDigest: request.proposalDigest, action, reason: trimmed }
    try {
      const response = await read<RecoveryRequest>('projects/' + encodeURIComponent(projectId) + '/recovery/decision',
        { method: 'POST', signal: controller.signal, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
      if (controller.signal.aborted) return
      const saved = response.review
      if (response.projectId !== projectId || response.proposalDigest !== body.proposalDigest || response.wp !== body.wp || response.stopId !== body.stopId || response.id !== body.requestId ||
        !saved || saved.proposalDigest !== body.proposalDigest || saved.action !== action ||
        saved.actor.toLowerCase() !== login.toLowerCase() || (saved.reason ?? '') !== trimmed) {
        setLocked(true)
        setError(t('Refresh to confirm the recorded decision for this proposal.', '記録を再取得し、この変更案への判断を確認してください。'))
        return
      }
      onRefresh(t('Your proposal decision was recorded.', '変更案への判断を記録しました。'))
    } catch (err) {
      if (controller.signal.aborted) return
      if (err instanceof ApiError && [401, 403, 404, 409, 410].includes(err.status)) {
        onRefresh(t('The proposal, your access or its decision changed. Check the current record.',
          '変更案・権限・判断のいずれかが更新されています。現在の記録を確認してください。'))
      } else {
        setLocked(true)
        setError(t('The server response could not be confirmed. Refresh the decision record.', 'サーバーの応答を確認できませんでした。判断の記録を再取得してください。'))
      }
    } finally {
      pending.current = null
      if (!controller.signal.aborted) setSending(false)
    }
  }

  return <section ref={panel} id={'work-recovery-' + request.wp} tabIndex={-1} data-testid="proposal-decision" className="grid min-w-0 gap-4 rounded-os border border-amber-os/50 bg-panel p-4">
    <div><h2 className="text-xl font-semibold">{review ? t('Plan proposal record', '変更案の判断記録') : t('Review the plan change', '変更案の判断')}</h2>
      <p className="mt-1 break-words text-sm">{projectName} · {phase} · {request.wp}</p></div>
    {review && <><ReviewRecord review={review} t={t} />
      {review.action === 'approve' && <PlanPreparation request={request} owner={owner} login={login} current={currentStop} hasExecutionPlan={hasExecutionPlan} t={t} />}</>
    }
    <div className="grid gap-1">
      <h3 className="font-semibold">{t('Why the current plan stopped', '元の計画の停止理由')}</h3>
      <p className="whitespace-pre-wrap break-words text-sm">{request.reason ? recoveryReason(request.reason, t) : t('No stop reason recorded.', '停止理由の記録はありません。')}</p>
    </div>
    <div className="grid gap-1">
      <h3 className="font-semibold">{agentProposal ? t('Signed proposal from the recovery agent', '復旧エージェントの署名済み変更案')
        : t('Change proposed by ARUN', 'ARUN が提示した変更案')}</h3>
      {agentProposal && <p className="text-sm text-soft">{signed?.agent || request.agent}</p>}
      <p data-testid="recovery-proposal" className={block}>{text || t('Proposal text unavailable.', '変更案の本文を取得できません。')}</p>
    </div>
    {!agentProposal && signed?.detail && <div className="grid gap-1">
      <h3 className="font-semibold">{t('Signed agent response', '復旧エージェントの署名済み回答')} · {signed.agent || request.agent}</h3>
      <p className={block}>{signed.detail}</p>
    </div>}
    <details className="min-w-0 text-sm text-soft">
      <summary className="cursor-pointer">{t('Proposal identifiers', '判断対象の識別子')}</summary>
      <dl className="mt-2 grid gap-1 break-all">
        {[[t('Recovery request', '再開依頼 ID'), request.id], [t('Stop ID', '停止 ID'), request.stopId], ['SHA-256', request.proposalDigest]].map(([label,value]) =>
          <div key={label}><dt className="inline">{label} · </dt><dd className="inline"><code>{value}</code></dd></div>)}
      </dl>
    </details>
    {!review && (eligible ? <div className="grid gap-3 border-t border-line pt-3">
      <p className="text-sm">{t('Approval automatically requests a draft for this work from the same authorized recovery agent. The owner reviews the returned draft. Execution requires separate plan approval. Declining records your reason.',
        '承認すると、同じ復旧エージェントにこの作業の改訂案の下書き作成を自動で依頼します。届いた下書きはオーナーが確認します。実行には改訂計画の別途承認が必要です。見送る場合は理由を記録します。')}</p>
      <label className="grid gap-1 text-sm">{t('Reason (optional to approve, required to decline)', '変更案の判断理由（承認は任意、見送りは必須）')}
        <textarea data-testid="proposal-decision-reason" rows={2} maxLength={2048} value={reason} disabled={sending}
          onChange={event => setReason(event.target.value)} className="min-w-0 resize-y rounded-os border border-line bg-void px-3 py-2 focus:border-cyan-os" /></label>
      {tooLong && <p role="alert" className="text-sm text-red-os">{t('Use up to 2048 UTF-8 bytes.', '判断理由は UTF-8 で2048バイト以内にしてください。')}</p>}
      <div className="flex flex-wrap gap-2">
        <button type="button" data-testid="proposal-approve" disabled={sending || tooLong} onClick={() => void submit('approve')}
          className={button + ' border-amber-os/60 bg-amber-os/10 text-amber-os'}>{t('Approve proposal', '変更案を承認')}</button>
        <button type="button" data-testid="proposal-decline" disabled={sending || tooLong || !trimmed} onClick={() => void submit('decline')}
          className={button + ' border-line'}>{t('Decline proposal', '見送り')}</button>
      </div>
    </div> : !locked && <p className="text-sm text-soft">{t('This proposal is available to read. Check the current project and owner permissions to make a decision.', '変更案を閲覧できます。判断するには、現在の案件とオーナー権限を確認してください。')}</p>)}
    {error && <div role="alert" className="text-sm text-amber-os">{error} <button type="button" className="underline" onClick={() => onRefresh('')}>{t('Refresh record', '記録を再取得')}</button></div>}
  </section>
}
