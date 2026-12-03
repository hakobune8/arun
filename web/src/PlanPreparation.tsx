import { proposalLink, recoveryReason } from './recoveryState'
import type { RecoveryRequest } from './recoveryState'
import type { T } from './rdadApi'

export default function PlanPreparation({ request, owner, login, current, compact, hasExecutionPlan, t }: {
  request: RecoveryRequest; owner: string; login: string; current: boolean; compact?: boolean; hasExecutionPlan?: boolean; t: T
}) {
  const preparation = request.preparation
  const status = preparation?.status ?? (current ? 'pending' : 'stale')
  const agent = preparation?.agent || request.agent || t('the authorized recovery agent', '許可済みの復旧エージェント')
  const mine = !!owner && owner.toLowerCase() === login.toLowerCase()
  const draft = preparation?.result?.draft
  const ready = status === 'draft' && !!draft?.before && !!draft.after && !!draft.rationale && !!draft.nextAction
  let heading: string
  let next: string
  switch (status) {
    case 'pending':
      heading = t('Preparing draft request', '改訂案の依頼を準備中')
      next = t('ARUN will confirm approval and ask ' + agent + ' to draft the plan.',
        'ARUN が承認を確認し、' + agent + ' に作成を依頼します。')
      break
    case 'accepted':
      heading = t('Draft request queued', '改訂案の依頼を受付済み')
      next = preparation?.detail
        ? mine ? t('Check that ' + agent + ' can read the request. ARUN will recheck the signed receipt.',
          agent + ' が依頼を読めるか確認してください。ARUN が署名付きの受領記録を再確認します。')
          : t(owner + ' checks whether the agent can receive the request.', owner + ' がエージェントの受領状況を確認します。')
        : t('Awaiting a signed receipt from ' + agent + '.', agent + ' の署名付き受領記録を待っています。')
      break
    case 'received':
      heading = t('Draft request received', '改訂案の依頼を受領済み')
      next = preparation?.detail
        ? mine ? t('Check the agent’s status and response. ARUN will verify the result.',
          'エージェントの稼働と応答を確認してください。ARUN が結果を照合します。')
          : t(owner + ' checks the agent’s response.', owner + ' がエージェントの応答を確認します。')
        : t('Awaiting the draft from ' + agent + '.', agent + ' からの改訂案を待っています。')
      break
    case 'undelivered':
      heading = t('Draft request undelivered', '改訂案の依頼は未送達')
      next = mine ? t('Check that ' + agent + ' is running and can read requests. ARUN will retry.',
        agent + ' の稼働と読取権限を確認してください。ARUN が再送します。')
        : t(owner + ' checks the agent before ARUN retries.', owner + ' が稼働を確認し、ARUN が再送します。')
      break
    case 'blocked':
      heading = t('Plan drafting is blocked', '改訂案の作成が停止')
      next = mine ? t('Check the reported reason and drafting requirements.', '停止理由と作成条件を確認してください。')
        : t(owner + ' checks the drafting requirements.', owner + ' が作成条件を確認します。')
      break
    case 'stale':
      heading = t('Previous draft request closed', '以前の改訂依頼は終了')
      next = t('The scope or permissions changed. Check the current work and grant.', '対象か権限が変わりました。現在の作業と権限を確認してください。')
      break
    case 'draft':
      heading = ready ? t('Revised draft received', '改訂案が届きました') : t('Draft unavailable', '改訂案の本文を取得できません')
      next = !ready ? t('Reload to view the full draft.', '再読み込みして全文を確認してください。')
        : hasExecutionPlan ? t('The execution plan is based on this signed draft.', 'この署名済み改訂案が実行計画の根拠です。')
        : !current ? t('This draft belongs to an earlier stop.', '以前の停止時点の改訂案です。')
        : mine ? t('Review the changes and scope. Execution needs separate approval.', '変更内容と範囲を確認してください。実行には別途承認が必要です。')
        : t(owner + ' reviews the changes and scope. Execution needs separate approval.', owner + ' が変更内容と範囲を確認します。実行には別途承認が必要です。')
      break
  }

  if (!current && (!preparation || ['accepted', 'received', 'undelivered'].includes(status))) {
    next = t('Past stop. Check the current work for your next step.', '以前の停止記録です。次の対応は現在の作業で確認してください。')
    if (!preparation) heading = t('No draft request recorded', '改訂依頼の記録なし')
  }
  const detail = preparation?.result?.detail || (preparation?.detail && recoveryReason(preparation.detail, t))
  return <section className="grid min-w-0 gap-2 rounded-os border border-line bg-void p-3 text-sm" aria-label={t('Revised plan draft', '改訂計画の下書き')}>
    <strong role="status" data-testid="plan-draft-status" data-status={status}>{heading}</strong>
    <p>{next}</p>
    {preparation?.receivedAt && <dl className="rdad-facts text-xs"><div><dt>{t('Signed receipt', '署名付き受領記録')}</dt><dd className="rdad-meta"><span>{agent}</span><time dateTime={preparation.receivedAt}>{new Date(preparation.receivedAt).toLocaleString()}</time></dd></div></dl>}
    {detail && (!ready || !compact) && <p className="whitespace-pre-wrap [overflow-wrap:anywhere] text-soft">{detail}</p>}
    {compact && !ready && <a data-testid="project-plan-preparation" href={proposalLink(request.projectId, request.wp, request, true)} className="justify-self-start text-cyan-os underline">
      {t('View draft request', '改訂依頼の記録')} ({request.wp})</a>}
    {!compact && ready && draft && <div className="grid min-w-0 gap-3 border-t border-line pt-3">
        <dl className="rdad-facts text-xs"><div><dt>{t('Draft scope', '下書きの対象')}</dt><dd className="rdad-meta"><span>{request.projectId}</span><span>{request.wp}</span><span>{agent}</span></dd></div></dl>
        <dl className="grid min-w-0 gap-3">{[
          ['before', t('Current plan', '変更前の計画'), draft.before],
          ['after', t('Proposed revision', '変更後の案'), draft.after],
          ['rationale', t('Rationale', '変更の根拠'), draft.rationale],
          ['next-action', t('Suggested next step', 'エージェントが提案する次の手順'), draft.nextAction],
        ].map(([id, label, value]) => <div key={id} className="min-w-0">
          <dt className="font-semibold">{label}</dt><dd data-testid={'plan-draft-' + id} className="mt-1 whitespace-pre-wrap [overflow-wrap:anywhere]">{value}</dd>
        </div>)}</dl>
      </div>}
  </section>
}
