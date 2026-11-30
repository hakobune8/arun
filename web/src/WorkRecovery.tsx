import { useEffect, useRef, useState } from 'react'
import PlanPreparation from './PlanPreparation'
import { ApiError, read } from './rdadApi'
import type { T } from './rdadApi'
import { proposalOutcome, recoveryReason } from './recoveryState'
import type { RecoveryFields, RecoveryRequest } from './recoveryState'

function recoveryStep(request: RecoveryRequest, owner: string, mine: boolean, canReviewProposal: boolean, t: T) {
  const agent = request.agent || t('the recovery agent', '復旧エージェント')
  if (request.review) return [proposalOutcome(request.review.action, t), request.review.action === 'approve' ? '' : t('The owner recorded the decision to decline this proposal.', '案件オーナーがこの変更案を見送った理由を記録しました。')]
  switch (request.status) {
    case 'accepted':
      if (request.detail) return [t('Awaiting the agent’s receipt', 'AIエージェントの受領を確認中'), mine
        ? t('Check that the registered recovery agent is running and can read its request inbox. ARUN will check for its receipt again.',
          '登録した復旧エージェントが稼働し、依頼を読み込めるか確認してください。ARUN が受領記録を再確認します。')
        : t(owner + ' will check that the registered recovery agent is running. Wait for the receipt.',
          owner + ' が登録済みエージェントの稼働を確認します。受領記録をお待ちください。')]
      return [t('Request accepted', '再開依頼を受付済み'), t('ARUN is waiting for the AI agent to receive this request.', 'AIエージェントの受領を待っています。')]
    case 'undelivered':
      return [t('Request not delivered', '再開依頼は未送達'), mine
        ? t('Check the delivery reason below. Once the agent is available, resend this request.',
          '未送達の理由を確認してください。エージェントが受領できる状態になったら同じ依頼を再送できます。')
        : t(owner + ' will check delivery to the AI agent.', owner + ' がAIエージェントへの送達条件を確認します。')]
    case 'received':
      if (request.detail) return [t('Agent received the request; result unconfirmed', 'AIエージェントは受領済み・結果の照合待ち'), mine
        ? t('Check the registered agent and its response for this request. ARUN will check again before resuming.',
          '登録済みのエージェントと、この依頼に対応する応答を確認してください。ARUN が回答を再照合してから再開の可否を判断します。')
        : t(owner + ' will check the agent and its response. You can wait for ARUN to verify the result.',
          owner + ' がエージェントと応答を確認します。ARUN が結果を照合するのをお待ちください。')]
      return [t('Agent received the request', 'AIエージェントが受領済み'), t(agent + ' is checking how to resume. You can wait for its result.', agent + ' が再開方法を確認しています。結果をお待ちください。')]
    case 'rechecking':
      return [t('Checking whether work can resume', '再開条件を再確認中'), t('ARUN is checking the previous run and the current authorization. Wait for the outcome.', 'ARUN が元の実行結果と現在の権限を照合しています。結果をお待ちください。')]
    case 'resumed':
      return [t('Work resumed', '作業を再開済み'), t('ARUN resumed this work. Follow its current progress.', 'ARUN が作業を再開しました。現在の進捗を確認できます。')]
    case 'proposal':
      if (mine && !canReviewProposal) return [t('Recorded plan change', '変更案の記録'),
        t('You can read the proposal here. Check current project permissions to make a decision.',
          '変更案を閲覧できます。この変更案について判断するには、現在の案件の権限を確認してください。')]
      return [t('Plan change awaiting an owner decision', '変更案の判断待ち'), mine
        ? t('Review the proposed change and its reason, then approve or decline the proposal.',
          '変更案と根拠を確認し、変更方針を承認するか、見送るかを判断してください。')
        : t(owner + ' will approve or decline the proposed change.',
          owner + ' が変更案を確認して、承認または見送りを判断します。')]
    case 'stale':
      return [t('Previous recovery request closed', '以前の再開依頼は終了'), t('The work or its authorization changed. Check the current status before taking action.', '対象の作業または権限が変わりました。現在の状態を確認してください。')]
    default:
      return [t('Recovery status unavailable', '再開依頼の状態を確認できません'), t('Refresh to check the latest status.', '更新して最新の状態を確認してください。')]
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
  const historical = !!stopId && !!request && !sameStop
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
        onRefresh(t('The recovery request could not be confirmed. Check the latest stop and your permissions.',
          '再開依頼を確認できませんでした。最新の停止状態と権限を確認してください。'))
      } else {
        setError(t('The server response could not be confirmed. Refresh or resend for this same stop.',
          'サーバーの応答を確認できませんでした。更新するか、同じ停止に対して再送してください。'))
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
            <dd className="inline">{recoveryStep(request, owner, mine, canReviewProposal && !!canRequestRecovery, t)[0]}{request.detail && <> · {recoveryReason(request.detail, t)}</>}</dd></div>}
          {request.reason && <div><dt className="inline">{t('Original stop reason', '依頼時の停止理由')} · </dt><dd className="inline">{recoveryReason(request.reason, t)}</dd></div>}
        </dl>
    </details>}
    {stopId && !sameStop && <p>{maySend
      ? t('Ask the AI agent to check this stop and resume work under the current plan if possible.',
        'AIエージェントに停止理由の確認と、現在の計画で可能な範囲での再開を依頼できます。')
      : mine ? t('Check the permission and expiry for requesting recovery on this project.', 'この案件の再開依頼権限と期限を確認してください。')
        : t('Wait for ' + owner + ' to request recovery from the AI agent.', owner + ' からAIエージェントへの再開依頼を待っています。')}</p>}
    {maySend && <button data-testid="recovery-request" type="button" disabled={sending} onClick={() => void submit()}
      className="min-h-10 rounded-os border border-cyan-os/50 px-3 text-cyan-os hover:bg-panel-2 disabled:opacity-50">
      {sending ? t('Sending request…', '依頼を送信中…') : retry ? t('Resend the same recovery request', '同じ再開依頼を再送')
        : t('Ask the AI agent to resume', 'AIエージェントに再開を依頼')}
    </button>}
    {error && <p role="alert" className="text-red-os">{error}</p>}
  </section>
}
