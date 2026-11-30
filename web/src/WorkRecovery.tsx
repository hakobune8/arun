import { useEffect, useRef, useState } from 'react'
import PlanPreparation from './PlanPreparation'
import { ApiError, read } from './rdadApi'
import type { T } from './rdadApi'
import { proposalOutcome, recoveryReason } from './recoveryState'
import type { RecoveryFields, RecoveryRequest } from './recoveryState'

function recoveryStep(request: RecoveryRequest, owner: string, mine: boolean, canReviewProposal: boolean, t: T) {
  const agent = request.agent || t('the recovery agent', '復旧エージェント')
  if (request.review) return [proposalOutcome(request.review.action, t)]
  switch (request.status) {
    case 'accepted':
      if (request.detail) return [t('Agent receipt unconfirmed', 'AIエージェントの受領は未確認'), mine
        ? t('Check that the agent is running and can read the request.', 'エージェントの稼働と依頼の読取権限を確認してください。')
        : t(owner + ' will check the agent.', owner + ' がエージェントを確認します。')]
      return [t('Request accepted · awaiting agent receipt', '依頼受付済み · AIエージェントの受領待ち')]
    case 'undelivered':
      return [t('Request not delivered', '再開依頼は未送達'), mine
        ? t('Resend when the agent is available.', 'エージェントの復旧後に再送してください。')
        : t(owner + ' will check delivery.', owner + ' が送達状況を確認します。')]
    case 'received':
      if (request.detail) return [t('Agent received the request · response unconfirmed', 'AIエージェントが受領済み · 応答未確認'), mine
        ? t('Check the agent’s response to this request.', 'この依頼に対するエージェントの応答を確認してください。')
        : t(owner + ' will check the response.', owner + ' が応答を確認します。')]
      return [t(agent + ' received the request and is checking how to resume.', agent + ' が依頼を受領し、再開方法を確認中')]
    case 'rechecking':
      return [t('ARUN is checking whether work can resume', 'ARUN が再開条件を確認中')]
    case 'resumed':
      return [t('Work resumed', '作業を再開済み')]
    case 'proposal':
      if (mine && !canReviewProposal) return [t('Recorded plan change', '変更案の記録'),
        t('Check your project permissions to decide.', '判断するにはプロジェクトの権限を確認してください。')]
      return [t('Plan change awaiting a decision', '変更案の判断待ち'), mine
        ? t('Review the proposal and its rationale.', '変更案と根拠を確認してください。')
        : t(owner + ' will decide.', owner + ' が判断します。')]
    case 'stale':
      return [t('Previous recovery request closed', '以前の再開依頼は終了')]
    default:
      return [t('Recovery status unavailable', '再開依頼の状態を取得できません'), t('Refresh to check again.', '更新してください。')]
  }
}

export default function WorkRecovery({ projectId, wp, recovery, owner, login, canReviewProposal, compact, onRefresh, t }: {
  projectId: string; wp: string; recovery: RecoveryFields; owner: string; login: string
  canReviewProposal: boolean; compact?: boolean; onRefresh: (message: string) => void; t: T
}) {
  const { stopId, canRequestRecovery, recoveryRequest } = recovery
  const request = recoveryRequest?.wp === wp ? recoveryRequest : undefined
  const mine = !!owner && owner.toLowerCase() === login.toLowerCase()
  const sameStop = !!stopId && request?.stopId === stopId
  const retry = sameStop && request?.status === 'undelivered'
  const maySend = !!stopId && !!canRequestRecovery && (!sameStop || retry)
  const [sending, setSending] = useState(false)
  const [error, setError] = useState('')
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])

  if (!stopId && !request) return null
  const historical = !!request && !sameStop
  const step = request && !historical ? recoveryStep(request, owner, mine, canReviewProposal && !!canRequestRecovery, t) : undefined

  async function submit() {
    if (!maySend || pending.current) return
    const controller = new AbortController()
    pending.current = controller
    setSending(true)
    setError('')
    try {
      await read('projects/' + encodeURIComponent(projectId) + '/recovery', {
        method: 'POST', signal: controller.signal, headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ wp, stopId }),
      })
      if (!controller.signal.aborted) onRefresh('')
    } catch (err) {
      if (controller.signal.aborted) return
      if (err instanceof ApiError && [401, 403, 404, 409, 410].includes(err.status)) {
        onRefresh(t('Check the current stop and your recovery permission.', '現在の停止状態と再開依頼の権限を確認してください。'))
      } else {
        setError(t('Response unconfirmed. Refresh or resend this request.', '応答未確認。更新するか、同じ依頼を再送してください。'))
      }
    } finally {
      pending.current = null
      if (!controller.signal.aborted) setSending(false)
    }
  }

  return <section id={'work-recovery-' + wp} tabIndex={-1} data-testid="work-recovery" className="grid min-w-0 justify-items-start gap-2 border-t border-line pt-3 text-sm">
    {step && request && <>
      <strong role="status" data-testid="recovery-status" data-status={request.status}>{step[0]}</strong>
      {step[1] && <p>{step[1]}</p>}
      {request.review?.action === 'approve' && <PlanPreparation request={request} owner={owner} login={login} current={sameStop} hasExecutionPlan={recovery.planRevision?.requestId === request.id} compact={compact} t={t} />}
      {request.review?.reason && <p className="max-w-full whitespace-pre-wrap [overflow-wrap:anywhere]">{t('Decision reason', '判断理由')} · {request.review.reason}</p>}
      {request.detail && <p data-testid={request.status === 'proposal' ? 'recovery-proposal' : 'recovery-detail'}
        className="max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] rounded-os bg-void p-2">{request.status === 'proposal' ? request.proposalDetail || request.detail : recoveryReason(request.detail, t)}</p>}
    </>}
    {request && <details className="max-w-full text-xs text-soft">
        <summary className="cursor-pointer">{historical ? t('Previous stop’s request', '以前の停止への依頼') : t('Request details', '依頼の記録')}</summary>
        <dl className="mt-2 grid gap-1 break-all">
          <div><dt className="inline">{t('Request ID', '依頼 ID')} · </dt><dd className="inline">{request.id}</dd></div>
          <div><dt className="inline">{t('Requester', '依頼した人')} · </dt><dd className="inline">{request.actor}</dd></div>
          {request.requestedAt && <div><dt className="inline">{t('Requested', '受付時刻')} · </dt><dd className="inline">{new Date(request.requestedAt).toLocaleString()}</dd></div>}
          {request.agent && <div><dt className="inline">{t('Agent', 'エージェント')} · </dt><dd className="inline">{request.agent}</dd></div>}
          {request.receivedAt && <div><dt className="inline">{t('Received', '受領時刻')} · </dt><dd className="inline">{new Date(request.receivedAt).toLocaleString()}</dd></div>}
          {historical && <div><dt className="inline">{t('Last recorded status', '記録された状態')} · </dt>
            <dd className="inline" data-testid="recovery-history-status" data-status={request.status}>{recoveryStep(request, owner, mine, canReviewProposal && !!canRequestRecovery, t)[0]}{request.detail && <> · {recoveryReason(request.detail, t)}</>}</dd></div>}
          {historical && request.review?.reason && <div><dt className="inline">{t('Decision reason', '判断理由')} · </dt><dd className="inline">{request.review.reason}</dd></div>}
          {request.reason && <div><dt className="inline">{t('Original stop reason', '依頼時の停止理由')} · </dt><dd className="inline">{recoveryReason(request.reason, t)}</dd></div>}
        </dl>
    </details>}
    {stopId && !sameStop && !maySend && <p>{mine
      ? t('Check your recovery permission and its expiry.', '再開依頼の権限と期限を確認してください。')
      : t(owner + ' can request recovery.', owner + ' が再開を依頼します。')}</p>}
    {maySend && <button data-testid="recovery-request" type="button" disabled={sending} onClick={() => void submit()}
      className="min-h-10 rounded-os border border-cyan-os/50 px-3 text-cyan-os hover:bg-panel-2 disabled:opacity-50">
      {sending ? t('Sending request…', '依頼を送信中…') : retry ? t('Resend the same recovery request', '同じ再開依頼を再送')
        : t('Ask the AI agent to resume', 'AIエージェントに再開を依頼')}
    </button>}
    {error && <p role="alert" className="text-red-os">{error}</p>}
  </section>
}
