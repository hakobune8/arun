import { useEffect, useState } from 'react'
import { explain, read } from './rdadApi'
import type { T } from './rdadApi'

type Preview = { digest: string; format: 'text' | 'large' | 'binary'; text?: string }

export default function ArtifactPreview({ api, request, manifest, artifact, t }: {
  api: string; request: string; manifest: string; artifact: { path: string; sha256: string }; t: T
}) {
  const [open, setOpen] = useState(false)
  const [preview, setPreview] = useState<Preview | null>(null)
  const [error, setError] = useState<unknown>(null)
  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    const query = new URLSearchParams({ request, manifest, digest: artifact.sha256 })
    read<Preview>(api + 'artifact?' + query, { signal: controller.signal }).then(data => {
      if (data.digest !== artifact.sha256) throw new Error('artifact identity changed')
      if (!controller.signal.aborted) setPreview(data)
    }).catch(err => { if (!controller.signal.aborted) setError(err) })
    return () => controller.abort()
  }, [open, api, request, manifest, artifact.sha256])

  return <details className="min-w-0" onToggle={event => {
    setOpen(event.currentTarget.open)
    if (!event.currentTarget.open) { setPreview(null); setError(null) }
  }}>
    <summary data-testid="rdad-artifact-preview" className="cursor-pointer break-all text-sm text-cyan-os">
      {t('Read artifact', '成果物の内容を読む')} · {artifact.path}
    </summary>
    {open && (error ? <p role="alert">{explain(error, t)}</p> : !preview ? <p role="status">{t('Loading…', '読み込み中…')}</p>
      : preview.format === 'text' ? <pre data-testid="rdad-artifact-text" className="mt-2 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-os border border-line bg-void p-3 text-sm">{preview.text || t('(Empty file)', '（空のファイル）')}</pre>
      : <p className="mt-2 text-soft">{preview.format === 'large'
        ? t('This artifact exceeds the 64 KiB text preview limit.', '64 KiB を超えるため、画面に本文を表示できません。')
        : t('This file has no UTF-8 text preview.', 'このファイルは UTF-8 テキストとして表示できません。')}</p>)}
  </details>
}
