import { useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { ApiError, read } from './rdadApi'
import type { T } from './rdadApi'
import { evidenceRecoveryStep, executionLink, recoveryReason, signedEvidenceUnavailable } from './recoveryState'
import type { PlanRevision, RecoveryRequest } from './recoveryState'
import useDeadlineClock from './useDeadlineClock'

function Status({ plan, owner, login, t }: { plan: PlanRevision; owner: string; login: string; t: T }) {
  const mine = !!owner && owner.toLowerCase() === login.toLowerCase()
  const deadline = Date.parse(plan.expires || '')
  const [now] = useDeadlineClock(deadline)
  const expired = Number.isFinite(deadline) && now >= deadline
  let blockedStep = mine ? t('Check the reason and the conditions for this plan.', '停止理由と、この計画の再開条件を確認してください。')
    : t(owner + ' checks the conditions for this plan.', owner + ' がこの実行計画の再開条件を確認します。')
  if (plan.reason === signedEvidenceUnavailable) {
    blockedStep = evidenceRecoveryStep(owner, login, t)
  } else if (plan.reason === 'No authorized registered Native environment matches this draft') {
    blockedStep = t('The operator must register the Native environment authorized for this project, work package and draft. Then recheck the conditions.',
      '運用担当者が、このプロジェクト・WP・下書きに許可する Native 環境を登録する必要があります。登録後に条件を再確認してください。')
  } else if (plan.reason === 'The authorized Native worker is unavailable') {
    blockedStep = t('The operator checks the registered Native worker and its executable. Recheck the conditions when it is available.',
      '運用担当者が登録済み Native ワーカーの稼働と実行ファイルを確認します。復旧後に条件を再確認してください。')
  } else if (plan.reason === 'The execution grant is unavailable or expired') {
    blockedStep = t('Ask the project owner to check the execution grant and its deadline.', 'プロジェクトオーナーが実行権限と期限を確認する段階です。')
  } else if (plan.reason === 'The revised candidate verification evidence is unavailable') {
    blockedStep = t('The verification operator checks that the evidence matches this execution and its candidate. Recheck the conditions once the evidence is available.',
      '検証担当者が、この実行と候補に対応する検証記録を確認します。証拠がそろったら「条件を再確認」で表示を更新してください。')
  } else if (plan.reason === 'The reservation exceeds the remaining project budget') {
    blockedStep = t(owner + ' checks the required reservation against the project’s remaining budget.', owner + ' が必要な予約額とプロジェクトの残予算を照合します。')
  }
  const labels = {
    blocked: plan.reason === signedEvidenceUnavailable ? t('Acceptance on hold', '受入判断は停止中') : t('Revised plan stopped', '改訂計画は停止中'),
    ready: expired ? t('Execution approval expired', '実行承認期限切れ') : t('Execution approval needed', '改訂計画の実行承認待ち'),
    approved: t('Execution approved', '実行を承認済み'),
    dispatched: t('Work sent to the execution worker', '実行担当に依頼済み'),
    resumed: t('Work resumed · verification received', '作業を再開し、検証結果が届きました'),
  }
  const next = {
    blocked: blockedStep,
    ready: expired ? t('The project owner must check the execution grant and its deadline.', 'プロジェクトオーナーが現在の実行権限と期限を確認する段階です。') : mine && plan.canApprove ? t('You can approve resuming this work under the revised plan.', 'あなたがこの計画で作業を再開するか判断してください。')
      : t(owner + ' reviews the plan and authorizes execution.', owner + ' が計画を確認して実行を承認します。'),
    approved: t('ARUN will ask the execution worker to resume the work under this plan.', 'ARUN がこの計画での作業再開を実行担当に依頼します。'),
    dispatched: t((plan.worker || 'ARUN') + ' has been assigned the work. Wait for its candidate and verification.',
      '実行担当（' + (plan.worker || 'ARUN') + '）が結果を返すのを待っています。'),
    resumed: t('Check the returned candidate and its verification for this work.', '元の作業が返した候補と、その検証結果を確認できます。'),
  }
  return <div className="grid min-w-0 gap-1 text-sm">
    <strong role="status" data-testid="execution-plan-status" data-status={plan.status}>{labels[plan.status]}</strong>
    <p>{next[plan.status]}</p>
    {plan.reason && <p className="whitespace-pre-wrap [overflow-wrap:anywhere] text-amber-os">{recoveryReason(plan.reason, t)}</p>}
  </div>
}

export function ExecutionSummary({ plan, owner, login, t }: { plan: PlanRevision; owner: string; login: string; t: T }) {
  return <Status plan={plan} owner={owner} login={login} t={t} />
}

function Field({ label, children, testId }: { label: string; children: ReactNode; testId?: string }) {
  return <div className="min-w-0"><dt className="text-xs text-soft">{label}</dt>
    <dd data-testid={testId} className="mt-1 whitespace-pre-wrap [overflow-wrap:anywhere] text-sm">{children}</dd></div>
}

export default function ExecutionPlan({ projectId, name, plan, owner, login, revision, authorized, grantExpiry, source, onRefresh, children, t }: {
  projectId: string; name: string; plan: PlanRevision; owner: string; login: string; revision?: string; authorized: boolean
  grantExpiry: string; source?: RecoveryRequest; onRefresh: (message: string) => void; children?: ReactNode; t: T
}) {
  const [busy, setBusy] = useState(false)
  const [uncertain, setUncertain] = useState(false)
  const panel = useRef<HTMLElement>(null)
  const post = useRef<AbortController | null>(null)
  useEffect(() => {
    panel.current?.focus({ preventScroll: true })
    window.scrollTo(0, 0)
  }, [])
  useEffect(() => () => post.current?.abort(), [])
  const expires = Math.min(Date.parse(grantExpiry), Date.parse(plan.expires || ''))
  const [now] = useDeadlineClock(expires)
  const exact = !!revision && plan.revisionDigest === revision
  const draft = source?.preparation?.result?.draft
  const unknown = t('Pending confirmation', '未確定')
  const canSubmit = authorized && plan.projectId === projectId && plan.canApprove && plan.status === 'ready' &&
    !!plan.stopId && !!plan.requestId && !!plan.proposalDigest && exact && now < expires && !uncertain
  const button = 'min-h-11 rounded-os border border-amber-os/60 bg-amber-os/10 px-4 py-2 text-sm font-semibold text-amber-os disabled:opacity-50'

  async function approve() {
    if (!canSubmit || post.current || Date.now() >= expires) return
    const controller = new AbortController()
    post.current = controller
    setBusy(true)
    const body = { wp: plan.wp, stopId: plan.stopId, requestId: plan.requestId, proposalDigest: plan.proposalDigest, revisionDigest: revision }
    try {
      const saved = await read<PlanRevision>('projects/' + encodeURIComponent(projectId) + '/recovery/plan/approve', {
        method: 'POST', signal: controller.signal, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      })
      if (controller.signal.aborted) return
      if (saved.projectId !== projectId || saved.wp !== plan.wp || saved.stopId !== plan.stopId || saved.requestId !== plan.requestId ||
        saved.proposalDigest !== plan.proposalDigest || saved.revisionDigest !== revision || saved.approvedBy?.toLowerCase() !== login.toLowerCase()) {
        setUncertain(true)
      } else onRefresh(t('Execution approval recorded for this plan.', 'この版への実行承認を記録しました。'))
    } catch (error) {
      if (controller.signal.aborted) return
      if (error instanceof ApiError && [401, 403, 404, 409, 410].includes(error.status)) {
        onRefresh(t('The plan or its authorization changed. Check the latest state.', '計画または権限が変わりました。最新の記録を確認してください。'))
      } else setUncertain(true)
    } finally {
      post.current = null
      if (!controller.signal.aborted) setBusy(false)
    }
  }

  if (revision && !exact) return <section role="status" className="grid justify-items-start gap-2 text-sm">
    <p>{t('The selected execution plan has changed. Check the updated version and scope.', '選んだ実行計画は更新されました。新しい版と適用範囲を確認してください。')}</p>
    {plan.status === 'blocked' && <Status plan={plan} owner={owner} login={login} t={t} />}
    <a className="text-cyan-os underline" href={executionLink(projectId, plan.wp, plan.revisionDigest)}>{t('Open current plan', '現在の実行計画を開く')}</a>
  </section>

  return <section ref={panel} tabIndex={-1} data-testid="execution-plan" className="grid min-w-0 gap-4 rounded-os border border-amber-os/50 bg-panel p-4">
    <header className="grid gap-1">
      <p className="break-words text-sm text-soft">{name} · {plan.wp}</p>
      <h1 className="text-xl font-semibold">{plan.status === 'resumed' ? t('Execution result and acceptance', '実行結果と受入判断') : t('Revised plan for resuming work', '作業を再開するための改訂計画')}</h1>
    </header>
    {plan.status === 'resumed' ? children : <Status plan={plan} owner={owner} login={login} t={t} />}
    <div className="grid min-w-0 gap-3 border-l-2 border-cyan-os/60 pl-3">
      <p className="line-clamp-2 [overflow-wrap:anywhere] font-semibold">{plan.fromEngine} → {plan.toEngine || unknown}
        {!!plan.files?.length && <span className="ml-2 break-all text-sm font-normal text-soft">{plan.files[0]}{plan.files.length > 1 && t(' and ' + (plan.files.length - 1) + ' more', ' ほか' + (plan.files.length - 1) + '件')}</span>}
      </p>
      {draft && <dl data-testid="plan-draft-status" data-status="draft" className="grid min-w-0 gap-2 text-sm sm:grid-cols-2 sm:gap-5">
        <div className="min-w-0"><dt className="text-xs text-soft">{t('Proposed change', '変更内容')}</dt>
          <dd data-testid="plan-draft-after" className="mt-1 line-clamp-3 whitespace-pre-wrap [overflow-wrap:anywhere]">{draft.after}</dd></div>
        <div className="min-w-0"><dt className="text-xs text-soft">{t('Reason for the change', '変更理由')}</dt>
          <dd data-testid="plan-draft-rationale" className="mt-1 line-clamp-3 whitespace-pre-wrap [overflow-wrap:anywhere]">{draft.rationale}</dd></div>
      </dl>}
      <p className="break-words text-xs text-soft">{t('Required reservation', '必要な予約')} · {plan.reserve} / {t('Remaining', '残予算')} {plan.remaining}
        {plan.expires && <> · {t('Due', '期限')} <time dateTime={plan.expires}>{new Date(plan.expires).toLocaleString()}</time></>}</p>
    </div>
    {canSubmit && <div className="grid justify-items-start gap-2"><p className="text-sm">{t('If you approve, ARUN will ask the execution worker to resume this work using the plan shown here.',
      '承認すると、ARUN がこの計画での作業再開を実行担当に依頼します。')}</p>
      <button type="button" data-testid="execution-plan-approve" className={button} onClick={() => void approve()} disabled={busy}>
        {t('Approve resuming with this plan', 'この計画で再開を承認')}</button></div>}
    <details className="grid min-w-0 gap-3 rounded-os border border-line p-3">
      <summary data-testid="execution-plan-details" className="cursor-pointer text-sm font-semibold">{t('Execution conditions and plan versions', '実行条件・予算・計画の版を確認')}</summary>
    <dl className="grid min-w-0 gap-3 rounded-os bg-void p-3 sm:grid-cols-2">
      <Field label={t('Repository scope', '対象リポジトリ')}>{t('Repository registered for project ', 'このプロジェクトに登録されたリポジトリ · ')}{projectId}</Field>
      <Field label={t('Project owner', 'プロジェクトオーナー')}>{owner}</Field>
      <Field label={t('Previous engine', '変更前の実行環境')}>{plan.fromEngine}</Field>
      <Field label={t('Revised engine', '変更後の実行環境')}>{plan.toEngine || unknown}</Field>
      <Field label={t('Registered environment', 'プロジェクトに登録された環境')}>{plan.environmentId || unknown}</Field>
      <Field label={t('Assigned worker', '実行担当ワーカー')}>{plan.worker || unknown}</Field>
      <Field label={t('Approved files', '変更対象ファイル')}>{plan.files?.join('\n')}</Field>
      <Field label={t('Contract / target OS', '検証契約 / 対象 OS')}>{plan.contract?.version} · {plan.contract?.target_os}</Field>
      <Field label={t('Required reservation / remaining at review / total', '必要な予約額 / 計画確認時の残予算 / 総予算')}>{plan.reserve} / {plan.remaining} / {plan.budget}</Field>
      <Field label={t('Deadline', '実行期限')}>{plan.expires && <time dateTime={plan.expires}>{new Date(plan.expires).toLocaleString()}</time>}</Field>
      <div className="sm:col-span-2"><dt className="text-xs text-soft">{t('Verification conditions', '検証条件')}</dt>
        <dd className="mt-1 grid gap-2 text-sm">{plan.contract?.conditions?.map(c => <div key={c.id} className="[overflow-wrap:anywhere]">
          {c.id} · {c.path}<div className="text-xs text-soft">SHA-256 · <code>{c.sha256}</code></div></div>)}</dd></div>
      <Field label={t('Previous plan SHA-256', '変更前の計画 SHA-256')}>{plan.oldPlanSHA256}</Field>
      <Field label={t('Revised plan SHA-256', '変更後の計画 SHA-256')}>{plan.newPlanSHA256 || unknown}</Field>
    </dl>
      {plan.revisionDigest && <dl className="grid min-w-0 gap-2 sm:grid-cols-2">
        <Field label={t('Displayed revision digest', '表示した改訂版の digest')}>{plan.revisionDigest}</Field>
        <Field label={t('Draft digest', '下書きの digest')}>{plan.draftDigest}</Field>
        <Field label={t('Worker binary SHA-256', 'ワーカーのバイナリ SHA-256')}>{plan.binarySHA256}</Field>
        <Field label={t('Stop ID', '対象の停止 ID')}>{plan.stopId}</Field>
      </dl>}
    </details>
    {plan.approvedBy && <p className="text-sm">{t('Execution approved by', '実行承認者')} · {plan.approvedBy}
      {plan.approvedAt && <> · <time dateTime={plan.approvedAt}>{new Date(plan.approvedAt).toLocaleString()}</time></>}</p>}
    {plan.executionId && <dl className="grid min-w-0 gap-2 text-sm">
      <Field label={t('Execution ID', '実行 ID')} testId="execution-plan-id">{plan.executionId}</Field>
      {plan.candidateSHA && <Field label={t('Returned candidate', '元の WP が返した候補 SHA')} testId="execution-plan-candidate">{plan.candidateSHA}</Field>}
      {plan.manifestSHA256 && <Field label={t('Verification manifest SHA-256', '検証 manifest SHA-256')} testId="execution-plan-manifest">{plan.manifestSHA256}</Field>}
    </dl>}
    {(plan.status === 'blocked' || (plan.status === 'ready' && now >= expires)) && <button type="button"
      className="justify-self-start rounded-os border border-line px-3 py-2 text-sm" onClick={() => onRefresh('')}>
      {t('Recheck plan conditions', '条件を再確認')}</button>}
    {uncertain && <div role="alert" className="text-sm">{t('Refresh the record to check whether execution was approved.', '応答を照合できませんでした。記録を更新し、実行承認の有無を確認してください。')}
      <button type="button" className="ml-2 text-cyan-os underline" onClick={() => onRefresh('')}>{t('Refresh record', '記録を更新')}</button></div>}
    {draft && source?.review && <details className="min-w-0 rounded-os border border-line p-3">
      <summary data-testid="execution-plan-history" className="cursor-pointer text-sm font-semibold">{t('Read the signed draft and decision history', '改訂案の原文と方針の承認履歴')}</summary>
      <dl className="mt-3 grid gap-3 sm:grid-cols-2">
        <Field label={t('Original stop reason', '当時の停止理由')}>{source.reason && recoveryReason(source.reason, t)}</Field>
        <Field label={t('Policy approved by', '変更方針の承認者')}>{source.review.actor} · {new Date(source.review.at).toLocaleString()}</Field>
        <Field label={t('Original proposal', '承認した変更方針')}>{source.proposalDetail || source.detail}</Field>
        <Field label={t('Draft author', '改訂案を作成した担当')}>{source.preparation?.agent || source.agent}</Field>
        <Field label={t('Original plan', '変更前の計画')} testId="plan-draft-before">{draft.before}</Field>
        <Field label={t('Proposed change', '変更内容')}>{draft.after}</Field>
        <Field label={t('Rationale', '変更理由')}>{draft.rationale}</Field>
        <Field label={t('Suggested next step at the time', '作成時に提案された手順')} testId="plan-draft-next-action">{draft.nextAction}</Field>
        {source.review.reason && <Field label={t('Decision reason', '方針の承認理由')}>{source.review.reason}</Field>}
      </dl>
    </details>}
  </section>
}
