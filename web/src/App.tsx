import { projectSignInURL } from './authNavigation'
import { useEffect, useId, useRef, useState } from 'react'
import { BookOpen, Boxes, ChevronDown, LogOut } from 'lucide-react'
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
  const account = useRef<HTMLDetailsElement>(null)
  const accountTrigger = useRef<HTMLElement>(null)
  const languageId = useId()
  const scopedKey = session?.user?.login ? languageKey + '.' + session.user.login : languageKey
  const [language, setLanguage] = useState<Language>(() => {
    const saved = localStorage.getItem(scopedKey) || localStorage.getItem(languageKey)
    if (saved === 'ja' || saved === 'en') return saved
    return /^ja(?:-|$)/i.test(navigator.languages[0] || navigator.language) ? 'ja' : 'en'
  })
  const t = (en: string, ja: string) => language === 'ja' ? ja : en
  useEffect(() => { document.documentElement.lang = language }, [language])

  useEffect(() => {
    function closeOnOutside(event: PointerEvent) {
      const menu = account.current
      if (menu?.open && event.target instanceof Node && !menu.contains(event.target)) menu.open = false
    }
    window.addEventListener('pointerdown', closeOnOutside)
    return () => window.removeEventListener('pointerdown', closeOnOutside)
  }, [])

  const languagePicker = <select id={languageId} aria-label={t('UI language', '表示言語')}
    className="min-h-9 rounded-os border border-line bg-void px-2 text-sm" value={language}
    onChange={event => {
      const next = event.target.value === 'ja' ? 'ja' : 'en'
      localStorage.setItem(scopedKey, next)
      localStorage.setItem(languageKey, next)
      setLanguage(next)
      if (account.current?.open) {
        account.current.open = false
        accountTrigger.current?.focus()
      }
    }}>
    <option value="en" lang="en">English</option><option value="ja" lang="ja">日本語</option>
  </select>

  const needsLogin = session && (session.authRequired || session.rdadEnabled || session.rdadProjectsEnabled) && !session.authenticated
  const pilot = !!session?.rdadEnabled && !session.rdadProjectsEnabled
  return <div className="min-h-dvh">
    <header className="border-b border-line bg-void/90">
      <div className="mx-auto flex max-w-6xl flex-wrap items-center gap-x-2 gap-y-1 px-4 py-2 sm:gap-x-5 sm:px-6">
        <a href="#projects" aria-label={t('ARUN home', 'ARUN ホーム')} className="inline-flex min-h-10 items-center gap-1.5 font-semibold text-ink">
          <Boxes aria-hidden="true" className="size-6 text-cyan-os" /> ARUN
        </a>
        <nav aria-label={t('Main navigation', 'メインナビゲーション')} className="flex min-w-0 flex-wrap items-center gap-x-2.5 text-sm sm:gap-x-4">
          <a className="inline-flex min-h-10 items-center whitespace-nowrap hover:text-cyan-os" href="#projects">{t('Projects', 'プロジェクト')}</a>
          <a className="inline-flex min-h-10 items-center gap-1.5 whitespace-nowrap hover:text-cyan-os" href="/rdad-v0.4-draft.html"
            target="_blank" rel="noopener">
            <BookOpen aria-hidden="true" className="size-4 text-cyan-os" />
            {t('RDAD specification', 'RDAD 仕様')}<span className="sr-only"> {t('(opens in a new tab)', '（新しいタブで開く）')}</span>
          </a>
        </nav>
        {session?.user ? <details ref={account} className="relative ml-auto text-sm"
          onKeyDown={event => {
            if (event.key === 'Escape' && account.current?.open) {
              event.preventDefault()
              account.current.open = false
              accountTrigger.current?.focus()
            }
          }}>
          <summary ref={accountTrigger} data-testid="account-menu" title={'@' + session.user.login}
            className="flex min-h-10 cursor-pointer list-none items-center gap-1 rounded-os px-1 hover:text-cyan-os [&::-webkit-details-marker]:hidden">
            <span className="sr-only">{t('Account menu', 'アカウントメニュー')} </span>
            <span className="max-w-25 truncate sm:max-w-48">@{session.user.login}</span>
            <ChevronDown aria-hidden="true" className="size-4 text-soft" />
          </summary>
          <div className="absolute right-0 z-10 mt-1 grid w-44 gap-2 rounded-os border border-line bg-panel p-3 shadow-xl">
            <label className="text-xs text-soft" htmlFor={languageId}>{t('UI language', '表示言語')}</label>
            {languagePicker}
            <a className="inline-flex min-h-9 items-center gap-1.5 border-t border-line pt-1 hover:text-cyan-os" href="/auth/logout">
              <LogOut aria-hidden="true" className="size-4" />{t('Sign out', 'サインアウト')}
            </a>
          </div>
        </details> : <div className="ml-auto">{languagePicker}</div>}
      </div>
    </header>
    <main className="mx-auto grid max-w-6xl min-w-0 gap-4 px-4 py-6 sm:px-6">
      {error ? <div role="alert">{t('Session unavailable.', 'ログイン状態を確認できません。')}
        <button className="ml-2 text-cyan-os underline" onClick={retry}>{t('Retry', '再試行')}</button></div>
        : !session ? <p role="status">{t('Loading…', '読み込み中…')}</p>
        : needsLogin ? <section><h1 className="text-xl font-semibold">{t('Projects', 'プロジェクト')}</h1>
          <a className="mt-4 inline-block text-cyan-os underline" href={projectSignInURL()}>{t('Sign in with GitHub', 'GitHub でサインイン')}</a></section>
        : session.rdadProjectsEnabled ? <ProjectsPage language={language} login={session.user?.login ?? ''} />
        : pilot ? <><div><button className="text-sm text-cyan-os" type="button" onClick={() => setPilotRevision(value => value + 1)}>RDAD</button></div>
          <RdadPage key={pilotRevision} language={language} /></>
        : <section><h1 className="text-xl font-semibold">{t('Project setup required', 'プロジェクト未設定')}</h1>
          <p className="mt-2 text-soft">{t('Ask your operator to enable repositories and plans for registration.',
            '登録するリポジトリと計画の設定を運用担当者に依頼してください。')}</p></section>}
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
