import { useEffect, useState } from 'react'
import ReadFeedback from './ReadFeedback'
import { readAccessLost, useReadState } from './readState'
import { ApiError, read, readResponse } from './rdadApi'
import type { T } from './rdadApi'

type Preview = { digest: string; format: 'text' | 'large' | 'binary' | 'image'; text?: string; image?: string }

export default function ArtifactPreview({ api, request, manifest, artifact, member, refreshVersion = 0, onAvailability, t }: {
  api: string; request?: string; manifest: string; artifact: { path: string; sha256: string }
  member?: { wp: string; kind: 'condition' | 'output'; name: string }
  refreshVersion?: number; onAvailability?: (digest: string, available: boolean) => void; t: T
}) {
  const [open, setOpen] = useState(false)
  const endpoint = member
    ? api + 'evidence?' + new URLSearchParams({ wp: member.wp, manifest, kind: member.kind, member: member.name }).toString()
    : api + 'artifact?' + new URLSearchParams({ request: request ?? '', manifest, digest: artifact.sha256 }).toString()
  return <details className="min-w-0" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary data-testid="rdad-artifact-preview" className="cursor-pointer break-all text-sm text-cyan-os">{artifact.path}</summary>
    {open && <ArtifactContent key={endpoint + ':' + artifact.sha256} endpoint={endpoint} digest={artifact.sha256}
      name={artifact.path} archived={!!member} refreshVersion={refreshVersion} onAvailability={onAvailability} t={t} />}
  </details>
}

function ArtifactContent({ endpoint, digest, name, archived, refreshVersion, onAvailability, t }: {
  endpoint: string; digest: string; name: string; archived: boolean; refreshVersion: number
  onAvailability?: (digest: string, available: boolean) => void; t: T
}) {
  const [reading, updateRead] = useReadState<Preview>()
  const [revision, setRevision] = useState(0)
  const { value: preview, error } = reading
  const image = preview?.image
  const imageEndpoint = endpoint + '&view=image'
  useEffect(() => {
    const controller = new AbortController()
    const init = { signal: controller.signal }
    updateRead({ type: 'start' })
    async function load() {
      const data = await read<Preview>(endpoint, init)
      if (data.digest !== digest) {
        if (!controller.signal.aborted) {
          updateRead({ type: 'failure', error: new Error('artifact identity changed'), discard: true })
          onAvailability?.(digest, false)
        }
        return
      }
      if (data.format === 'image') {
        const blob = await (await readResponse(imageEndpoint, init)).blob()
        if (controller.signal.aborted) return
        data.image = URL.createObjectURL(blob)
      }
      if (!controller.signal.aborted) {
        updateRead({ type: 'success', value: data })
        onAvailability?.(digest, true)
      }
    }
    void load().catch(error => {
      if (controller.signal.aborted) return
      const unavailable = readAccessLost(error) || error instanceof ApiError && error.status === 409
      updateRead({ type: 'failure', error, discard: unavailable })
      if (unavailable) onAvailability?.(digest, false)
    })
    return () => controller.abort()
  }, [endpoint, digest, imageEndpoint, onAvailability, refreshVersion, revision, updateRead])
  useEffect(() => () => { if (image) URL.revokeObjectURL(image) }, [image])

  const message = archived && error instanceof ApiError ? (
    error.status === 410 ? t('Retention has expired. Contact the evidence operator.', '保持期限が切れました。証拠の運用担当に確認してください。')
      : error.status === 409 ? t('Evidence is on hold. The operator must reconcile its stored version.', '証拠の読戻しを保留しました。運用担当が保存された版を照合してください。')
        : undefined
  ) : undefined
  const refresh = () => { if (!reading.loading) setRevision(value => value + 1) }
  return <div className="mt-2 grid min-w-0 gap-2">
    <ReadFeedback state={reading} onRetry={message || preview ? undefined : refresh} message={message} t={t} />
    {preview && <>
      <button type="button" className="justify-self-start text-sm text-cyan-os underline" onClick={refresh} aria-disabled={reading.loading}>{t('Refresh artifact', '成果物を再取得')}</button>
      {preview.format === 'text' ? <pre data-testid="rdad-artifact-text" className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-os border border-line bg-void p-3 text-sm">{preview.text || t('(Empty file)', '（空のファイル）')}</pre>
        : preview.format === 'image' ? <div className="grid min-w-0 gap-2">
          <div className="max-h-[65vh] overflow-auto rounded-os border border-line bg-void">
            <img data-testid="rdad-artifact-image" src={image} alt={name} className="mx-auto h-auto max-w-full"
              onError={() => {
                updateRead({ type: 'failure', error: new Error('verified image unavailable'), discard: true })
                onAvailability?.(digest, false)
              }} />
          </div>
          <a href={'/api/rdad/' + imageEndpoint} target="_blank" rel="noopener noreferrer" className="justify-self-start text-sm text-cyan-os underline">
            {t('Open full-size image', '画像を原寸で開く')}
          </a>
        </div>
          : <p className="text-sm text-soft">{preview.format === 'large'
            ? t('This artifact exceeds the 64 KiB text preview limit.', '64 KiB を超えるため、画面に本文を表示できません。')
            : t('This file has no UTF-8 text preview.', 'このファイルは UTF-8 テキストとして表示できません。')}</p>}
    </>}
  </div>
}
