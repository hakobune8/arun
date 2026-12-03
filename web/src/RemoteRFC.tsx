import { useState } from 'react'
import { explain } from './rdadApi'
import type { T } from './rdadApi'
import ExecutionStop from './ExecutionStop'

import { rfcLabel, rfcNext } from './remoteRFCState'
import type { RFC, RFCDecisionAction } from './remoteRFCState'

export function RemoteRFC({ rfc, source, save, stop, restart, t, compact }: {
  rfc: RFC; compact?: boolean; source?: {number: number; title: string; url: string}; save: (action: RFCDecisionAction, reason: string) => Promise<void>; stop: (reason: string) => Promise<void>; restart: () => Promise<void>; t: T
}) {
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const actions: {id: RFCDecisionAction; label: string}[] = [
    {id: 'adopt', label: t('Adopt', '採択')},
    {id: 'return', label: t('Return', '差戻し')},
    {id: 'decline', label: t('Decline', '見送り')},
  ]
  async function decide(action: RFCDecisionAction) {
    if (busy) return
    setBusy(true)
    setError('')
    try { await save(action, reason.trim()) }
    catch (err) { setError(explain(err, t)) }
    finally { setBusy(false) }
  }
  async function requestRestart() {
    if (busy) return
    setBusy(true)
    setError('')
    try { await restart() }
    catch (err) { setError(explain(err, t)) }
    finally { setBusy(false) }
  }
  if (compact && rfc.state === 'adopted') return <details className="rounded-os border border-line bg-panel p-4 text-sm">
    <summary className="cursor-pointer">{rfcLabel(rfc.state, t)}{rfc.version && <> <code>{rfc.version.slice(0, 8)}</code></>}</summary>
    {rfc.draft && <p className="mt-2 whitespace-pre-wrap [overflow-wrap:anywhere]">{rfc.draft.goal}</p>}
  </details>
  const text = rfc.state === 'canceled' && rfc.canRestart ? '' : rfcNext(rfc, t)
  return <section className="grid min-w-0 gap-3 rounded-os border border-line bg-panel p-4" data-testid="project-rfc">
    <h2 className="font-semibold">{rfcLabel(rfc.state, t)}</h2>
    {text && <p className="text-sm">{text}</p>}
    {source && <a className="text-sm text-cyan-os underline [overflow-wrap:anywhere]" href={source.url} target="_blank" rel="noreferrer">
      {t('Source issue', '起点 Issue')} #{source.number} {source.title}</a>}
    {rfc.draft && <div className="grid min-w-0 gap-3 [overflow-wrap:anywhere]">
      <p className="text-xs text-soft">{t('RFC draft', 'RFC 案')} <code>{rfc.version?.slice(0, 8)}</code></p>
      <dl className="rdad-facts">
        <div><dt>Goal</dt><dd className="whitespace-pre-wrap">{rfc.draft.goal}</dd></div>
        {[
          {label: t('Scope', '対象範囲'), values: rfc.draft.scope},
          {label: t('Acceptance conditions', '受入条件'), values: rfc.draft.acceptance},
          {label: t('Open issues', '未確定事項'), values: rfc.draft.openIssues},
        ].map(({label, values}) => !!values?.length &&
          <div key={label}><dt>{label}</dt><dd><ul className="list-disc space-y-1 pl-5">
            {values.map((value, i) => <li key={i} className="whitespace-pre-wrap">{value}</li>)}
          </ul></dd></div>)}
      </dl>
    </div>}
    {rfc.canStop && source && <ExecutionStop target={t('RFC draft for source issue', 'RFC 準備の起点 Issue') + ' #' + source.number} save={stop} t={t} />}
    {rfc.canRestart && <button type="button" disabled={busy} onClick={() => void requestRestart()}
      className="min-h-10 justify-self-start rounded-os border border-cyan-os/60 px-3 text-sm text-cyan-os disabled:opacity-50">
      {t('Request restart', '再開を依頼')}
    </button>}
    {rfc.cancellation && <p className="rdad-meta text-sm text-soft"><span>{rfc.cancellation.actor}</span>
      <time dateTime={rfc.cancellation.at}>{new Date(rfc.cancellation.at).toLocaleString()}</time>
      <span className="whitespace-pre-wrap">{rfc.cancellation.reason}</span>
    </p>}
    {rfc.decision && <p className="rdad-meta text-sm text-soft"><span>{rfc.decision.actor}</span>
      <time dateTime={rfc.decision.at}>{new Date(rfc.decision.at).toLocaleString()}</time>
      {rfc.decision.reason && <span className="whitespace-pre-wrap">{rfc.decision.reason}</span>}
    </p>}
    {rfc.canDecide && rfc.state === 'ready' && <>
      <label className="grid gap-1 text-sm">{t('Reason (required for return or decline)', '理由（差戻し・見送り時は必須）')}
        <textarea className="min-w-0 rounded-os border border-line bg-void p-2" rows={2} value={reason} onChange={event => setReason(event.target.value)} disabled={busy} />
      </label>
      <div className="flex flex-wrap gap-2">{actions.map(action =>
        <button key={action.id} type="button" className="min-h-10 rounded-os border border-line px-3 text-sm hover:border-cyan-os disabled:opacity-50"
          disabled={busy || action.id !== 'adopt' && !reason.trim()} onClick={() => void decide(action.id)}>{action.label}</button>)}</div>
    </>}
    {error && <p role="alert" className="text-sm text-red-os">{error}</p>}
  </section>
}
