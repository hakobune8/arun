import { useEffect, useState } from 'react'
import { Boxes, LogOut } from 'lucide-react'
import ProjectsPage from './ProjectsPage'
import RdadPage from './RdadPage'
import type { Language } from './rdadApi'

type Session = {
  rdadEnabled?: boolean
  rdadProjectsEnabled?: boolean
  authRequired?: boolean
  authenticated?: boolean
  user?: { login: string; avatarUrl?: string; expiresAt?: string }
}

const languageKey = 'arun.uiLanguage'

function Workspace({ session, error, retry }: { session: Session | null; error: boolean; retry: () => void }) {
  const [pilotRevision, setPilotRevision] = useState(0)
  const scopedKey = session?.user?.login ? languageKey + '.' + session.user.login : languageKey
  const [language, setLanguage] = useState<Language>(() => {
    const saved = localStorage.getItem(scopedKey) || localStorage.getItem(languageKey)
    if (saved === 'ja' || saved === 'en') return saved
    return /^ja(?:-|$)/i.test(navigator.languages[0] || navigator.language) ? 'ja' : 'en'
  })
  const t = (en: string, ja: string) => language === 'ja' ? ja : en
  useEffect(() => { document.documentElement.lang = language }, [language])

  const needsLogin = session && (session.authRequired || session.rdadEnabled || session.rdadProjectsEnabled) && !session.authenticated
  const pilot = !!session?.rdadEnabled && !session.rdadProjectsEnabled
  return <div className="min-h-dvh">
    <header className="border-b border-line bg-void/90">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-3 px-4 py-3 sm:px-6">
        <a href="#projects" aria-label={t('ARUN home', 'ARUN ホーム')} className="mr-auto inline-flex items-center gap-2 font-semibold text-ink">
          <Boxes aria-hidden="true" className="size-6 text-cyan-os" /> ARUN
        </a>
        <select aria-label={t('UI language', '表示言語')} className="min-h-9 rounded-os border border-line bg-panel px-2 text-sm" value={language}
          onChange={event => {
            const next = event.target.value === 'ja' ? 'ja' : 'en'
            localStorage.setItem(scopedKey, next)
            localStorage.setItem(languageKey, next)
            setLanguage(next)
          }}>
          <option value="en" lang="en">English</option><option value="ja" lang="ja">日本語</option>
        </select>
        {session?.user && <>
          <span className="max-w-full break-all text-sm text-soft">{t('Signed in as', 'ログイン中')} · {session.user.login}</span>
          <a className="inline-flex min-h-9 items-center gap-1 text-sm hover:text-cyan-os" href="/auth/logout">
            <LogOut aria-hidden="true" className="size-4" />{t('Sign out', 'サインアウト')}
          </a>
        </>}
      </div>
    </header>
    <main className="mx-auto grid max-w-6xl min-w-0 gap-4 px-4 py-6 sm:px-6">
      {error ? <div role="alert">{t('Could not load your session.', 'ログイン状態を確認できませんでした。')}
        <button className="ml-2 text-cyan-os underline" onClick={retry}>{t('Try again', '再取得')}</button></div>
        : !session ? <p role="status">{t('Loading…', '読み込み中…')}</p>
        : needsLogin ? <section><h1 className="text-xl font-semibold">{t('Sign in to see your work', 'サインインして作業を確認')}</h1>
          <a className="mt-4 inline-block text-cyan-os underline" href="/auth/login">{t('Sign in with GitHub', 'GitHub でサインイン')}</a></section>
        : session.rdadProjectsEnabled ? <ProjectsPage language={language} login={session.user?.login ?? ''} />
        : pilot ? <><div><button className="text-sm text-cyan-os" type="button" onClick={() => setPilotRevision(value => value + 1)}>RDAD</button></div>
          <RdadPage key={pilotRevision} language={language} /></>
        : <section><h1 className="text-xl font-semibold">{t('Project setup required', 'プロジェクトの初期設定が必要です')}</h1>
          <p className="mt-2 text-soft">{t('Ask your operator to configure the repositories and plans that the project owner may register.',
            '運用担当者に、オーナーが登録できるリポジトリと計画の設定を依頼してください。')}</p></section>}
    </main>
  </div>
}

export default function App() {
  const [session, setSession] = useState<Session | null>(null)
  const [revision, setRevision] = useState(0)
  const [error, setError] = useState(false)
  function retry() {
    setError(false)
    setSession(null)
    setRevision(value => value + 1)
  }
  useEffect(() => {
    const controller = new AbortController()
    fetch('/api/auth/session', { cache: 'no-store', signal: controller.signal }).then(response => {
      if (!response.ok) throw new Error(String(response.status))
      return response.json() as Promise<Session>
    }).then(value => { if (!controller.signal.aborted) setSession(value) })
      .catch(() => { if (!controller.signal.aborted) setError(true) })
    return () => controller.abort()
  }, [revision])
  useEffect(() => {
    if (!session?.user?.expiresAt) return
    const ms = Date.parse(session.user.expiresAt) - Date.now()
    if (!Number.isFinite(ms)) return
    const timer = window.setTimeout(retry, Math.max(0, Math.min(ms + 1, 2147483647)))
    return () => window.clearTimeout(timer)
  }, [session])
  return <Workspace key={session?.user?.login ?? ''} session={session} error={error} retry={retry} />
}
