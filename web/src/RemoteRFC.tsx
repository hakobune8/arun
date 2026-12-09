import { useState } from 'react'
import { explain } from './rdadApi'
import type { T } from './rdadApi'
import ExecutionStop from './ExecutionStop'

import { rfcAccounting, rfcLabel, rfcNext } from './remoteRFCState'
import type { RFC, RFCDecisionAction, RFCProvenance } from './remoteRFCState'

function SourceEvidence({evidence, t}: {evidence: RFCProvenance; t: T}) {
  return <details className="mt-2 min-w-0 text-sm [overflow-wrap:anywhere]" data-testid="rfc-source-evidence">
    <summary className="cursor-pointer">{t('Sources and generation record', '資料の出典と生成記録')}</summary>
    <dl className="rdad-facts mt-2">
      <div><dt>Context Bundle</dt><dd><code>{evidence.bundle.id} / {evidence.bundle.version}</code></dd></div>
      <div><dt>{t('Model preset', 'モデルプリセット')}</dt><dd><code>{evidence.preset.id} / {evidence.preset.version}</code></dd></div>
      <div><dt>{t('LiteLLM destination', 'LiteLLM 送信先')}</dt><dd><code>{evidence.gatewayId} / {evidence.deployment} / {evidence.modelVersion}</code></dd></div>
      <div><dt>{t('Execution ID', '実行 ID')}</dt><dd><code>{evidence.executionId}</code></dd></div>
      <div><dt>{t('Source issue SHA-256', '起点 Issue の SHA-256')}</dt><dd><code>{evidence.issueSha256}</code></dd></div>
      <div><dt>{t('Admission SHA-256', '受付の SHA-256')}</dt><dd><code>{evidence.admissionSha256}</code></dd></div>
      {evidence.sha256 && <div><dt>{t('Generation record SHA-256', '生成記録の SHA-256')}</dt><dd><code>{evidence.sha256}</code></dd></div>}
      {evidence.indexSha256 && <div><dt>{t('Index and search versions', '索引版・検索版')}</dt>
        <dd><code>{evidence.indexVersion} / {evidence.searchVersion}</code></dd><dd><code>{evidence.indexSha256}</code></dd></div>}
    </dl>
    <ul className="mt-2 grid gap-2">
      {evidence.originals.map(doc => <li key={doc.id} className="grid gap-1">
        <strong>{doc.id} / {doc.version}</strong>
        <span>{doc.source}</span>
        <span>SHA-256 <code>{doc.sha256}</code></span>
        {doc.chunkId && <span>{t('Search chunk', '検索チャンク')} <code>{doc.chunkId}</code></span>}
        {doc.searchSha256 && <span>{t('Search evidence SHA-256', '検索証拠の SHA-256')} <code>{doc.searchSha256}</code></span>}
      </li>)}
    </ul>
  </details>
}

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
  const restricted = t('Check current source permissions to review this draft.', 'RFC 案を確認するには、資料の閲覧権限を確認してください。')
  const accounting = rfcAccounting(rfc.accounting, t)
  if (compact && rfc.state === 'adopted') return <details className="rounded-os border border-line bg-panel p-4 text-sm">
    <summary className="cursor-pointer">{rfcLabel(rfc.state, t)}{rfc.version && <> <code>{rfc.version.slice(0, 8)}</code></>}</summary>
    {rfc.draft && <p className="mt-2 whitespace-pre-wrap [overflow-wrap:anywhere]">{rfc.draft.goal}</p>}
    {rfc.provenance && <SourceEvidence evidence={rfc.provenance} t={t}/>}
    {accounting && <p className="mt-2" data-testid="rfc-accounting">{accounting}</p>}
    {rfc.draftRestricted && <p className="mt-2">{restricted}</p>}
  </details>
  const text = rfc.draftRestricted || rfc.state === 'canceled' && rfc.canRestart ? '' : rfcNext(rfc, t)
  return <section className="grid min-w-0 gap-3 rounded-os border border-line bg-panel p-4" data-testid="project-rfc">
    <h2 className="font-semibold">{rfcLabel(rfc.state, t)}</h2>
    {text && <p className="text-sm">{text}</p>}
    {source && <a className="text-sm text-cyan-os underline [overflow-wrap:anywhere]" href={source.url} target="_blank" rel="noreferrer">
      {t('Source issue', '起点 Issue')} #{source.number} {source.title}</a>}
    {rfc.provenance && <SourceEvidence evidence={rfc.provenance} t={t}/>}
    {accounting && <p className="text-sm" data-testid="rfc-accounting">{accounting}</p>}
    {rfc.draftRestricted && <p className="text-sm">{restricted}</p>}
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
