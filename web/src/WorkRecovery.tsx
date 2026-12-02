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
      if (request.detail) return [t('Agent receipt unconfirmed', '受領未確認'), mine
        ? t('Check that the agent is running and can read the request.', 'エージェントの稼働と依頼の読取権限を確認してください。')
        : t(owner + ' will check the agent.', owner + ' がエージェントを確認します。')]
      return [t('Waiting for the recovery agent', '復旧エージェントの受領待ち')]
    case 'undelivered':
      return [t('Request not delivered', '未送達'), mine
        ? t('Resend when the agent is available.', 'エージェントの復旧後に再送してください。')
        : t(owner + ' will check delivery.', owner + ' が送達状況を確認します。')]
    case 'received':
      if (request.detail) return [t('Received by the agent. Awaiting a response.', '受領済み。応答待ち'), mine
        ? t('Check the agent’s response.', 'エージェントの応答を確認してください。')
        : t(owner + ' will check the response.', owner + ' が応答を確認します。')]
      return [t(agent + ' received the request and is checking how to resume.', agent + ' が受領。再開方法を確認中')]
    case 'rechecking':
      return [t('ARUN is checking whether work can resume', 'ARUN が再開条件を確認中')]
    case 'resumed':
      return [t('Work resumed', '再開済み')]
    case 'proposal':
      if (mine && !canReviewProposal) return [t('Recorded plan change', '変更案の記録'),
        t('Check your decision permissions.', '判断権限を確認してください。')]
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
  const { stopId, canRequestRecovery, recoverySetupRequired, recoveryRequest } = recovery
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
        onRefresh(t('Check the stop and your recovery permission.', '停止状況と再開権限を確認してください。'))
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
      {step[1] && !recoverySetupRequired && <p>{step[1]}</p>}
      {request.review?.action === 'approve' && <PlanPreparation request={request} owner={owner} login={login} current={sameStop} hasExecutionPlan={recovery.planRevision?.requestId === request.id} compact={compact} t={t} />}
      {request.review?.reason && <dl className="rdad-facts"><div><dt>{t('Decision reason', '判断理由')}</dt><dd className="whitespace-pre-wrap">{request.review.reason}</dd></div></dl>}
      {request.detail && <p data-testid={request.status === 'proposal' ? 'recovery-proposal' : 'recovery-detail'}
        className="max-w-full whitespace-pre-wrap [overflow-wrap:anywhere] rounded-os bg-void p-2">{request.status === 'proposal' ? request.proposalDetail || request.detail : recoveryReason(request.detail, t)}</p>}
    </>}
    {request && <details className="max-w-full text-xs text-soft">
        <summary className="cursor-pointer">{historical ? t('Previous stop’s request', '以前の停止への依頼') : t('Request details', '依頼の記録')}</summary>
        <dl className="rdad-facts mt-2 grid gap-x-4 sm:grid-cols-2">
          <div><dt>{t('Request ID', '依頼 ID')}</dt><dd>{request.id}</dd></div>
          <div><dt>{t('Requester', '依頼した人')}</dt><dd>{request.actor}</dd></div>
          {request.requestedAt && <div><dt>{t('Requested', '受付時刻')}</dt><dd>{new Date(request.requestedAt).toLocaleString()}</dd></div>}
          {request.agent && <div><dt>{t('Agent', 'エージェント')}</dt><dd>{request.agent}</dd></div>}
          {request.receivedAt && <div><dt>{t('Received', '受領時刻')}</dt><dd>{new Date(request.receivedAt).toLocaleString()}</dd></div>}
          {historical && <div><dt>{t('Last recorded status', '記録された状態')}</dt>
            <dd data-testid="recovery-history-status" data-status={request.status}>{recoveryStep(request, owner, mine, canReviewProposal && !!canRequestRecovery, t)[0]}{request.detail && <p className="mt-1 text-soft">{recoveryReason(request.detail, t)}</p>}</dd></div>}
          {historical && request.review?.reason && <div><dt>{t('Decision reason', '判断理由')}</dt><dd>{request.review.reason}</dd></div>}
          {request.reason && <div><dt>{t('Original stop reason', '依頼時の停止理由')}</dt><dd>{recoveryReason(request.reason, t)}</dd></div>}
        </dl>
    </details>}
    {recoverySetupRequired && <p>{t('The operator checks the recovery agent registration.', '運用担当者が復旧エージェントの登録を確認します。')}</p>}
    {stopId && !sameStop && !maySend && !recoverySetupRequired && <p>{mine
      ? t('Check your recovery permission and its expiry.', '再開依頼の権限と期限を確認してください。')
      : t(owner + ' can request recovery.', owner + ' が再開を依頼します。')}</p>}
    {maySend && <button data-testid="recovery-request" type="button" disabled={sending} onClick={() => void submit()}
      className="min-h-10 rounded-os border border-cyan-os/50 px-3 text-cyan-os hover:bg-panel-2 disabled:opacity-50">
      {sending ? t('Sending…', '送信中…') : retry ? t('Resend request', '再送')
        : t('Request restart', '再開を依頼')}
    </button>}
    {error && <p role="alert" className="text-red-os">{error}</p>}
  </section>
}
