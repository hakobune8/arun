import { useEffect, useState } from 'react'

type Language = 'ja' | 'en'
type Run = { id: string; state?: { status?: string; started_at?: string; profile_name?: string } }
type Entry = { run: Run; summary?: string; unavailable?: boolean }
const pageSize = 5
const button = 'min-h-9 rounded-os border border-line px-3 text-sm text-ink hover:border-cyan-os disabled:opacity-40'

async function read<T>(path: string, signal: AbortSignal): Promise<T> {
  const response = await fetch(path, { cache: 'no-store', signal })
  if (!response.ok) throw new Error(String(response.status))
  return response.json()
}

function review(summary?: string) {
  if (!summary) return undefined
  // Runtime's summary contains the v1 reviewer's own outcome.
  const sections = [...summary.matchAll(/^## Review\r?\n\s*\*\*Approved:\*\* (true|false)\s*$/gm)]
  return sections.length === 1 ? sections[0][1] === 'true' : undefined
}

export default function LegacyRuns({ language, back }: { language: Language; back: () => void }) {
  const t = (en: string, ja: string) => language === 'ja' ? ja : en
  const [runs, setRuns] = useState<Run[] | null>(null)
  const [items, setItems] = useState<Entry[] | null>(null)
  const [error, setError] = useState('')
  const [offset, setOffset] = useState(0)
  const [reload, setReload] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    read<Run[]>('/api/runs', controller.signal).then(list => {
      if (!controller.signal.aborted) setRuns([...list].sort((a, b) =>
        (b.state?.started_at ?? '').localeCompare(a.state?.started_at ?? '') || a.id.localeCompare(b.id)))
    }).catch(err => { if (!controller.signal.aborted) setError(String(err)) })
    return () => controller.abort()
  }, [reload])
  useEffect(() => {
    if (!runs) return
    const controller = new AbortController()
    const detail = async (run: Run): Promise<Entry> => {
      try {
        const data = await read<{ id: string; artifacts?: Record<string, string> }>('/api/runs/' + encodeURIComponent(run.id), controller.signal)
        if (data.id !== run.id) return { run, unavailable: true }
        return { run, summary: data.artifacts?.['summary.md'] }
      } catch { return { run, unavailable: true } }
    }
    Promise.all(runs.slice(offset, offset + pageSize).map(detail)).then(list => {
      if (!controller.signal.aborted) setItems(list)
    })
    return () => controller.abort()
  }, [runs, offset])

  function move(next: number) { setItems(null); setOffset(next) }
  function refresh() { setItems(null); setRuns(null); setOffset(0); setError(''); setReload(v => v + 1) }
  return <section className="grid min-w-0 gap-4">
    <header className="flex flex-wrap items-center justify-between gap-3">
      <h1 className="text-xl font-semibold">{t('Run history', '実行履歴')}</h1>
      <div className="flex gap-2"><button className={button} onClick={refresh}>{t('Refresh', '更新')}</button>
        <button className={button} onClick={back}>{t('Back to workspace', 'ワークスペースに戻る')}</button></div>
    </header>
    {error ? <p role="alert">{t('Could not read run history.', '実行履歴を取得できません。')} {error}</p>
      : items === null ? <p role="status" className="text-soft">{t('Loading history…', '履歴を読み込み中…')}</p>
      : items.length === 0 ? <p className="text-soft">{t('No recorded runs.', '実行履歴はありません。')}</p>
      : items.map(({ run, summary, unavailable }) => {
        const outcome = review(summary)
        return <article key={run.id} data-legacy-run-id={run.id} className="grid min-w-0 gap-3 rounded-os border border-line bg-panel p-4">
          <header className="flex flex-wrap items-baseline justify-between gap-2"><h2 className="break-all font-semibold">{run.id}</h2>
            <span className="text-sm text-soft">{t('Legacy run · v1', '旧形式の実行 · v1')}</span></header>
          <dl className="grid gap-2 text-sm sm:grid-cols-2">
            <div><dt className="text-soft">{t('Run status', '実行状態')}</dt><dd>{run.state?.status || t('Unrecorded', '記録なし')}</dd></div>
            {run.state?.profile_name && <div><dt className="text-soft">{t('Profile', 'プロファイル')}</dt><dd className="break-all">{run.state.profile_name}</dd></div>}
            {outcome !== undefined && <div><dt className="text-soft">{t('v1 reviewer', 'v1 のレビュー結果')}</dt>
              <dd>{outcome ? t('Approved by the reviewer', 'レビュー可決') : t('Review rejected', 'レビュー否決')}</dd></div>}
          </dl>
          {run.state?.status === 'completed' && <p className="text-sm text-soft">{t('The v1 runtime finished. This record has no RDAD verification or human decision.', 'v1 の実行が終了しました。この旧記録には RDAD の契約検証・受入判断はありません。')}</p>}
          {unavailable ? <p className="text-sm text-amber-os">{t('Run details unavailable.', '詳細を取得できません。')}</p>
            : summary ? <details><summary className="cursor-pointer text-sm text-cyan-os">{t('Original summary', '元のサマリー')}</summary>
              <pre className="mt-2 max-h-80 overflow-y-auto whitespace-pre-wrap break-words text-sm text-soft">{summary}</pre></details>
            : <p className="text-sm text-soft">{t('No summary recorded.', 'サマリーの記録はありません。')}</p>}
        </article>
      })}
    {runs && runs.length > pageSize && <div className="flex items-center gap-3">
      <button className={button} disabled={offset === 0} onClick={() => move(Math.max(0, offset - pageSize))}>{t('Previous', '前へ')}</button>
      <span className="text-sm text-soft">{offset + 1}–{Math.min(offset + pageSize, runs.length)} / {runs.length}</span>
      <button className={button} disabled={offset + pageSize >= runs.length} onClick={() => move(offset + pageSize)}>{t('Next', '次へ')}</button>
    </div>}
  </section>
}
