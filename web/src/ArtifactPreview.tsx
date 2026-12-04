import { useEffect, useState } from 'react'
import { ApiError, explain, read } from './rdadApi'
import type { T } from './rdadApi'

type Preview = { digest: string; format: 'text' | 'large' | 'binary' | 'image'; text?: string }

export default function ArtifactPreview({ api, request, manifest, artifact, member, t }: {
  api: string; request?: string; member?: { wp: string; kind: 'condition' | 'output'; name: string }; manifest: string; artifact: { path: string; sha256: string }; t: T
}) {
  const [open, setOpen] = useState(false)
  const [preview, setPreview] = useState<Preview | null>(null)
  const [error, setError] = useState<unknown>(null)
  const endpoint = member
    ? api + 'evidence?' + new URLSearchParams({ wp: member.wp, manifest, kind: member.kind, member: member.name }).toString()
    : api + 'artifact?' + new URLSearchParams({ request: request ?? '', manifest, digest: artifact.sha256 }).toString()
  const imageURL = '/api/rdad/' + endpoint + '&view=image'
  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    read<Preview>(endpoint, { signal: controller.signal }).then(data => {
      if (data.digest !== artifact.sha256) throw new Error('artifact identity changed')
      if (!controller.signal.aborted) setPreview(data)
    }).catch(err => { if (!controller.signal.aborted) setError(err) })
    return () => controller.abort()
  }, [open, endpoint, artifact.sha256])

  return <details className="min-w-0" onToggle={event => {
    setOpen(event.currentTarget.open)
    if (!event.currentTarget.open) { setPreview(null); setError(null) }
  }}>
    <summary data-testid="rdad-artifact-preview" className="cursor-pointer break-all text-sm text-cyan-os">
      {artifact.path}
    </summary>
    {open && (error ? <p role="alert">{member && error instanceof ApiError && error.status === 410
        ? t('Retention has expired. Contact the evidence operator.', '保持期限が切れました。証拠の運用担当に確認してください。')
        : member && error instanceof ApiError && error.status === 409
          ? t('Evidence is on hold. The operator must reconcile its stored version.', '証拠の読戻しを保留しました。運用担当が保存された版を照合してください。')
          : explain(error, t)}</p> : !preview ? <p role="status">{t('Loading…', '読み込み中…')}</p>
      : preview.format === 'text' ? <pre data-testid="rdad-artifact-text" className="mt-2 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-os border border-line bg-void p-3 text-sm">{preview.text || t('(Empty file)', '（空のファイル）')}</pre>
      : preview.format === 'image' ? <div className="mt-2 grid min-w-0 gap-2">
        <div className="max-h-[65vh] overflow-auto rounded-os border border-line bg-void">
          <img data-testid="rdad-artifact-image" src={imageURL} alt={artifact.path} className="mx-auto h-auto max-w-full"
            onError={() => setError(new Error('verified image unavailable'))} />
        </div>
        <a href={imageURL} target="_blank" rel="noopener noreferrer" className="justify-self-start text-sm text-cyan-os underline">
          {t('Open full-size image', '画像を原寸で開く')}
        </a>
      </div>
      : <p className="mt-2 text-soft">{preview.format === 'large'
        ? t('This artifact exceeds the 64 KiB text preview limit.', '64 KiB を超えるため、画面に本文を表示できません。')
        : t('This file has no UTF-8 text preview.', 'このファイルは UTF-8 テキストとして表示できません。')}</p>)}
  </details>
}
