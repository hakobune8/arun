import { useId, useRef, useState } from 'react'
import { explain } from './rdadApi'
import type { T } from './rdadApi'

export default function ExecutionStop({ target, save, t }: {
  target: string; save: (reason: string, key: string) => Promise<void>; t: T
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const operation = useRef({reason: '', key: ''})
  const title = useId()
  const [reason, setReason] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [requested, setRequested] = useState(false)
  const trimmed = reason.trim()
  const valid = trimmed !== '' && new TextEncoder().encode(trimmed).length <= 2048

  async function requestStop() {
    if (!valid || busy) return
    if (operation.current.reason !== trimmed) operation.current = {reason: trimmed, key: crypto.randomUUID()}
    setBusy(true)
    setError('')
    try {
      await save(trimmed, operation.current.key)
      setRequested(true)
      dialog.current?.close()
    } catch (err) {
      setError(explain(err, t))
    } finally { setBusy(false) }
  }

  const button = 'min-h-10 justify-self-start rounded-os border px-3 text-sm disabled:opacity-50'
  const danger = button + ' border-red-os/65 text-red-os'
  if (requested) return <p role="status" className="text-sm text-amber-os">{t('Checking worker shutdown', 'ワーカーの停止を確認中')}</p>
  return <>
    <button type="button" className={danger} aria-haspopup="dialog" onClick={() => dialog.current?.showModal()}>
      {t('Force stop worker', 'ワーカーを強制停止')}
    </button>
    <dialog ref={dialog} aria-labelledby={title}
      className="fixed inset-0 m-auto max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-md overflow-y-auto rounded-os border border-line bg-panel p-5 text-ink shadow-xl backdrop:bg-void/80"
      onCancel={event => { if (busy) event.preventDefault() }}>
      <h2 id={title} className="font-semibold text-red-os">{t('Force stop this worker?', 'ワーカーを強制停止しますか？')}</h2>
      <p className="mt-2 break-words text-sm">{target}</p>
      <p className="my-2 text-sm text-soft">{t(
        'ARUN requests termination for this execution. The reservation stays until termination and usage are reconciled.',
        'この実行の停止を依頼します。終了と費用を照合するまで予算予約は保持されます。')}</p>
      <form className="grid gap-3" onSubmit={event => { event.preventDefault(); void requestStop() }}>
        <label className="grid gap-1 text-sm">{t('Reason', '停止理由')}
          <textarea className="min-w-0 rounded-os border border-line bg-void p-2" required rows={2} maxLength={2048}
            value={reason} onChange={event => setReason(event.target.value)} disabled={busy} />
        </label>
        {error && <p role="alert" className="text-sm text-red-os">{error}</p>}
        <div className="flex flex-wrap justify-end gap-2">
          <button type="button" className={button + ' border-line'} disabled={busy} onClick={() => dialog.current?.close()}>
            {t('Back', '戻る')}
          </button>
          <button type="submit" className={danger + ' bg-red-os/20'} disabled={busy || !valid}>
            {t('Confirm stop request', '停止を確定')}
          </button>
        </div>
      </form>
    </dialog>
  </>
}
