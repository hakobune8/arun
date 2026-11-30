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
      heading = t('Preparing the draft request', '改訂案の作成依頼を準備中')
      next = t('ARUN is checking this approval and arranging the drafting task for ' + agent + '. You can wait here.',
        'ARUN がこの承認を確認し、' + agent + ' への下書き依頼を準備します。画面は自動で更新されます。')
      break
    case 'accepted':
      heading = t('Draft request queued · awaiting receipt', '改訂案の作成依頼を受付済み・受領待ち')
      next = preparation?.detail
        ? mine ? t('Check that ' + agent + ' can read the draft request. ARUN will check for a signed receipt.',
          agent + ' が依頼を読み込める状態か確認してください。ARUN が署名付き受領記録を再確認します。')
          : t(owner + ' checks whether the registered agent can receive the request.', owner + ' が登録済みのエージェントの稼働を確認します。')
        : t('ARUN is waiting for a signed receipt from ' + agent + '. You can wait here.',
          'ARUN が ' + agent + ' の署名付き受領記録を待っています。今は対応不要です。')
      break
    case 'received':
      heading = t('Drafting agent received the request', 'エージェントが改訂案の作成依頼を受領済み')
      next = preparation?.detail
        ? mine ? t('Check the agent and its response for this drafting task. ARUN is verifying the result.',
          '登録したエージェントと、この下書き依頼への応答を確認してください。ARUN が結果を照合します。')
          : t(owner + ' checks the agent’s response. Wait for ARUN to confirm the result.', owner + ' がエージェントの応答を確認します。照合結果をお待ちください。')
        : t(agent + ' received the task and is responsible for the draft. Wait for its result.',
          agent + ' が依頼を受領しました。改訂案の下書きが届くのをお待ちください。')
      break
    case 'undelivered':
      heading = t('Draft request not delivered', '改訂案の作成依頼は未送達')
      next = mine ? t('Check that the authorized agent is running and can access its inbox. ARUN will retry delivery.',
        '許可済みの復旧エージェントが稼働し、依頼を読み込めるか確認してください。ARUN が送達を再試行します。')
        : t(owner + ' checks the authorized agent’s availability. You can wait for delivery.', owner + ' が登録先の稼働を確認します。送達をお待ちください。')
      break
    case 'blocked':
      heading = t('Plan drafting is blocked', '改訂案の作成が停止')
      next = mine ? t('Review the reason reported by the agent and check the conditions needed to prepare this draft.', 'エージェントが報告した停止理由と、下書きを用意するための条件を確認してください。')
        : t(owner + ' will review the conditions needed to prepare this draft.', owner + ' が改訂案を用意するための条件を確認します。')
      break
    case 'stale':
      heading = t('Previous draft request closed', '以前の改訂案の作成依頼は終了')
      next = t('The target or its authorization changed. Check the current work and its permissions.',
        '対象または権限が変わりました。プロジェクトの現在の作業と権限を確認してください。')
      break
    case 'draft':
      heading = ready ? t('Revised plan draft ready', '改訂計画の下書きが届きました') : t('Draft content unavailable', '改訂案の本文を確認できません')
      next = !ready ? t('Refresh the project to check the complete draft.', 'プロジェクトを再読み込みし、改訂案の全文を確認してください。')
        : hasExecutionPlan ? t('This signed draft is the basis for the execution plan.', 'この署名済みの下書きは実行計画の根拠として保存されています。')
        : !current ? t('This is the draft for an earlier stop.', '以前の停止時点の改訂案です。')
        : mine ? t('Review the changes and their scope. Execution requires a separately approved plan.', 'あなたが変更内容と対象範囲を確認してください。実行には改訂計画の別途承認が必要です。')
        : t(owner + ' reviews the changes and their scope. Execution requires separate plan authorization.', owner + ' が変更内容と対象範囲を確認します。実行には改訂計画の別途承認が必要です。')
      break
  }

  if (!current && (!preparation || ['accepted', 'received', 'undelivered'].includes(status))) {
    next = t('This is a record of an earlier stop. Check the current work for its next step.', '以前の停止時点の記録です。次の対応はプロジェクトの現在の作業で確認してください。')
    if (!preparation) heading = t('No draft request recorded at this stop', 'この停止に対する改訂案の依頼記録はありません')
  }
  const detail = preparation?.result?.detail || (preparation?.detail && recoveryReason(preparation.detail, t))
  return <section className="grid min-w-0 gap-2 rounded-os border border-line bg-void p-3 text-sm" aria-label={t('Revised plan draft', '改訂計画の下書き')}>
    <strong role="status" data-testid="plan-draft-status" data-status={status}>{heading}</strong>
    <p>{next}</p>
    {preparation?.receivedAt && <p className="break-words text-xs text-soft">{t('Signed receipt', '署名付き受領記録')} · {agent} · <time dateTime={preparation.receivedAt}>{new Date(preparation.receivedAt).toLocaleString()}</time></p>}
    {detail && (!ready || !compact) && <p className="whitespace-pre-wrap [overflow-wrap:anywhere] text-soft">{detail}</p>}
    {compact && !ready && <a data-testid="project-plan-preparation" href={proposalLink(request.projectId, request.wp, request, true)} className="justify-self-start text-cyan-os underline">
      {t('View draft request', '改訂案の依頼記録を表示')} · {request.wp}</a>}
    {!compact && ready && draft && <div className="grid min-w-0 gap-3 border-t border-line pt-3">
        <p className="break-words text-xs text-soft">{t('Draft scope', '下書きの対象')} · {request.projectId} · {request.wp} · {agent}</p>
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
