import { useState } from 'react'
import type { T } from './rdadApi'

import { planningGateLabel, planningLabel } from './remotePlanningState'
import type { Decision, Gate, GateRecord, Planning, Save } from './remotePlanningState'

const panel = 'grid min-w-0 gap-3 rounded-os border border-line bg-panel p-4 [overflow-wrap:anywhere]'
const button = 'min-h-10 rounded-os border border-line px-3 text-sm disabled:opacity-50'
const primary = button + ' justify-self-start border-cyan-os/60 text-cyan-os'

function actionLabel(action: Decision, t: T) {
  switch (action) {
    case 'approve': return t('Approve', '承認')
    case 'return': return t('Return', '差戻し')
    case 'decline': return t('Decline', '見送り')
  }
}

function time(date: string) {
  return <time dateTime={date}>{new Date(date).toLocaleString()}</time>
}

function GateDecision({ gate, t }: { gate: GateRecord; t: T }) {
  if (!gate.decision) return null
  const decision = gate.decision
  return <div className="text-sm text-soft">
    <p className="flex flex-wrap gap-x-2"><strong className="text-ink">{actionLabel(decision.action, t)}</strong><span>{decision.actor}</span>{time(decision.at)}</p>
    {decision.reason && <p className="whitespace-pre-wrap">{decision.reason}</p>}
  </div>
}

function GatePanel({ gate, save, t }: { gate: Gate; save: Save; t: T }) {
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const {draft} = gate
  const contract = gate.kind === 'contract'
  const evidence: [string, string][] = contract ? [
    ['responsibilities', t('Responsibilities', '責務')], ['inputsOutputs', t('Inputs and outputs', '入出力')],
    ['failureRecovery', t('Failure and recovery', '失敗時の扱いと復旧')], ['acceptance', t('Acceptance', '受入条件')],
    ['trustBoundary', t('Trust boundary', '権限境界')],
  ] : [
    ['day0', t('First execution', '初回の実行')], ['stagedVerification', t('Verification by work package', 'WP ごとの検証')],
    ['finalVerification', t('Final verification', '最終検証')], ['requiredAuthority', t('Required permissions', '必要な許可')],
  ]
  async function decide(action: Decision) {
    setBusy(true)
    setError(false)
    try { await save(gate.kind, {requestId: gate.requestId, version: gate.version, action, reason: reason.trim()}) }
    catch { setError(true) }
    finally { setBusy(false) }
  }
  return <section className={panel} data-testid={'initial-' + gate.kind} aria-label={planningGateLabel(gate.kind, t)}>
    <header className="grid gap-1"><h2 className="font-semibold">{planningGateLabel(gate.kind, t)}</h2>
      {draft && <h3>{draft.title}</h3>}
      <p className="text-xs text-soft">{t('Version', '版')} <code>{gate.version.slice(0, 8)}</code>
        {draft?.contractVersion && <>　{t('Approved design', '承認済み設計')} <code>{draft.contractVersion.slice(0, 8)}</code></>}
        {!gate.decision && <>　{t('Due', '判断期限')} {time(gate.expires)}</>}</p>
    </header>
    {draft && <>
      <p className="whitespace-pre-wrap text-sm">{draft.summary}</p>
      <dl className="rdad-facts text-sm">
        {[
          [t('Recommendation', '推奨判断'), draft.recommendation], [t('Impact', '判断の影響'), draft.impact],
          [t('Self-review', 'セルフレビュー'), draft.selfReview],
          ...evidence.map(([key, label]) => [label, draft.evidence[key]]),
        ].map(([label, value]) => <div key={label}><dt>{label}</dt><dd className="whitespace-pre-wrap">{value}</dd></div>)}
      </dl>
      {!!draft.work?.length && <div className="text-sm"><h3 className="font-medium">{t('Work packages', '作業パッケージ')}</h3>
        <ul className="mt-1 grid gap-1">{draft.work.map(wp => <li key={wp.id}>{wp.id}
          {!!wp.dependsOn?.length && <span className="ml-2 text-soft">{t('After', '前提')} {wp.dependsOn.join(', ')}</span>}</li>)}</ul></div>}
      {!!draft.blockers?.length && <div className="text-sm text-amber-os"><h3>{t('Approval blockers', '承認できない理由')}</h3>
        <ul className="list-disc pl-5">{draft.blockers.map((item, i) => <li key={i}>{item}</li>)}</ul></div>}
    </>}
    <GateDecision gate={gate} t={t} />
    {gate.canDecide && <>
      <label className="grid gap-1 text-sm">{t('Reason (required for return or decline)', '理由（差戻し・見送り時は必須）')}
        <textarea className="min-w-0 rounded-os border border-line bg-void p-2" rows={2} maxLength={500} value={reason} disabled={busy} onChange={e => setReason(e.target.value)} />
      </label>
      <div className="flex flex-wrap gap-2">{(['approve', 'return', 'decline'] as const).map(action =>
        <button type="button" key={action} className={action === 'approve' ? primary : button} onClick={() => void decide(action)}
          disabled={busy || (action === 'approve' ? !!draft?.blockers?.length : !reason.trim())}>{actionLabel(action, t)}</button>)}</div>
    </>}
    {error && <p className="text-sm text-red-os" role="alert">{t('Refresh the project and check the current request.', '更新して現在の判断依頼を確認してください。')}</p>}
  </section>
}

export function RemotePlanning({planning, only, save, t}: {planning: Planning; only?: string | null; save: Save; t: T}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const {start, plan, contract, defaultModelPreset} = planning
  async function launch() {
    if (!plan) return
    setBusy(true)
    setError(false)
    try { await save('start', {requestId: plan.requestId, version: plan.version}) }
    catch { setError(true) }
    finally { setBusy(false) }
  }
  const gates = [contract, plan].filter((gate): gate is Gate => !!gate && (!only || only === gate.requestId))
  return <>
    {!only && <section className={panel} data-testid="initial-planning-state">
      <h2 className="font-semibold" aria-live="polite">{planningLabel(planning.state, t)}</h2>
      {defaultModelPreset && <dl className="rdad-facts text-sm"><div>
        <dt>{t('Default model preset for work packages', '後続 WP の既定モデルプリセット')}</dt>
        <dd><code>{defaultModelPreset.id}</code> <span>{t('Version', '版')} <code>{defaultModelPreset.version}</code></span></dd>
      </div></dl>}
      {start?.canStart && plan && <>
        <dl className="rdad-facts text-sm">
          <div><dt>{t('Environment', '実行環境')}</dt><dd>{start.environment}</dd></div>
          <div><dt>{t('Budget limit', '予算上限')}</dt><dd>{start.maxBudget} {t('units', '単位')}</dd></div>
          {start.expires && <div><dt>{t('Start deadline', '着手期限')}</dt><dd>{time(start.expires)}</dd></div>}
        </dl>
        <button type="button" className={primary} disabled={busy} onClick={() => void launch()}>{t('Start implementation', '実装を開始')}</button>
      </>}
      {['awaiting_start', 'start_expired', 'start_held'].includes(planning.state) && !start?.canStart &&
        <p className="text-sm text-soft">{t('The owner can start once execution permission is available.', '実行許可が揃うとオーナーが着手できます。')}</p>}
      {start?.approvedAt && <p className="flex flex-wrap gap-x-2 text-sm text-soft"><span>{start.actor}</span>{time(start.approvedAt)}</p>}
      {error && <p className="text-sm text-red-os" role="alert">{t('Refresh and check execution permissions.', '更新して実行許可を確認してください。')}</p>}
    </section>}
    {gates.map(gate => <GatePanel key={gate.requestId} gate={gate} save={save} t={t} />)}
    {!only && !!planning.history?.length && <details className={panel}><summary className="cursor-pointer text-sm">{t('Gate history', '判断履歴')}</summary>
      <ul className="grid gap-2">{planning.history.map(gate => <li key={gate.requestId} className="text-sm">
        <p>{planningGateLabel(gate.kind, t)} <code>{gate.version.slice(0, 8)}</code></p><GateDecision gate={gate} t={t} />
      </li>)}</ul></details>}
  </>
}
