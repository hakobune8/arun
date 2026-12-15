import { GitHost } from './gitHost'
import { projectSignInURL } from './authNavigation'
import { useEffect, useState } from 'react'
import ProjectsPage from './ProjectsPage'
import RdadPage from './RdadPage'
import WorkspaceHeader from './WorkspaceHeader'
import { sessionRequiredEvent } from './rdadApi'
import type { Language } from './rdadApi'

type Session = {
  provider?: 'github' | 'gitea'
  rdadEnabled?: boolean
  rdadProjectsEnabled?: boolean
  authRequired?: boolean
  authenticated?: boolean
  user?: { login: string; avatarUrl?: string; expiresAt?: string }
}

const languageKey = 'arun.uiLanguage'

function Workspace({ session, error, retry, reauthRequired }: { session: Session | null; error: boolean; retry: () => void; reauthRequired: boolean }) {
  const [pilotRevision, setPilotRevision] = useState(0)
  const [signingIn, setSigningIn] = useState(false)
  const [signInStatus] = useState(() => new URLSearchParams(window.location.search).get('signIn'))
  useEffect(() => {
    const resumed = () => setSigningIn(false)
    window.addEventListener('pageshow', resumed)
    return () => window.removeEventListener('pageshow', resumed)
  }, [])
  const scopedKey = session?.user?.login ? languageKey + '.' + session.user.login : languageKey
  const [language, setLanguage] = useState<Language>(() => {
    const saved = localStorage.getItem(scopedKey) || localStorage.getItem(languageKey)
    if (saved === 'ja' || saved === 'en') return saved
    return /^ja(?:-|$)/i.test(navigator.languages[0] || navigator.language) ? 'ja' : 'en'
  })
  const t = (en: string, ja: string) => language === 'ja' ? ja : en
  useEffect(() => { document.documentElement.lang = language }, [language])

  function changeLanguage(next: Language) {
    localStorage.setItem(scopedKey, next)
    localStorage.setItem(languageKey, next)
    setLanguage(next)
  }

  const host = session?.provider === 'gitea' ? 'Gitea' : 'GitHub'
  const needsLogin = session && (session.authRequired || session.rdadEnabled || session.rdadProjectsEnabled) && !session.authenticated
  const pilot = !!session?.rdadEnabled && !session.rdadProjectsEnabled
  return <div className="min-h-dvh">
    <WorkspaceHeader login={session?.user?.login} language={language} setLanguage={changeLanguage} t={t} />
    <main className="mx-auto grid max-w-6xl min-w-0 gap-4 px-4 py-6 sm:px-6">
      {error ? <div role="alert">{t('Session unavailable.', 'ログイン状態を確認できません。')}
        <button className="ml-2 text-cyan-os underline" onClick={retry}>{t('Retry', '再試行')}</button></div>
        : !session ? <p role="status">{t('Checking your session…', 'ログイン状態を確認中…')}</p>
        : needsLogin ? <section className="max-w-md rounded-os border border-line bg-panel p-5 sm:p-7">
          <h1 className="text-2xl font-semibold">{t('Sign in to ARUN', 'ARUN にサインイン')}</h1>
          {signInStatus === 'canceled' && <p role="status" className="mt-2 text-sm">{t(`${host} sign-in was canceled.`, `${host} でのサインインをキャンセルしました。`)}</p>}
          {signInStatus === 'failed' && <p role="alert" className="mt-2 text-sm">{t(`Could not sign in with ${host}. Try again.`, `${host} でサインインできませんでした。再試行してください。`)}</p>}
          {reauthRequired && <p role="alert" className="mt-2 text-sm">{t('Sign in again to return to your work.', '作業を続けるには再度サインインしてください。')}</p>}
          <a className="mt-4 inline-flex min-h-11 items-center rounded-os border border-cyan-os/65 px-4 font-medium text-cyan-os focus-visible:outline-cyan-os"
            href={projectSignInURL()} onClick={() => setSigningIn(true)}>{t(`Sign in with ${host}`, `${host} でサインイン`)}</a>
          {signingIn && <p role="status" className="mt-2 text-sm">{t(`Connecting to ${host}…`, `${host} に接続しています…`)}</p>}
        </section>
        : session.rdadProjectsEnabled ? <GitHost.Provider value={host}><ProjectsPage language={language} login={session.user?.login ?? ''} /></GitHost.Provider>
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
  const [reauthRequired, setReauthRequired] = useState(false)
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
    const sessionRequired = () => {
      setReauthRequired(true)
      setSession(current => current && { ...current, authenticated: false, user: undefined })
    }
    window.addEventListener(sessionRequiredEvent, sessionRequired)
    return () => window.removeEventListener(sessionRequiredEvent, sessionRequired)
  }, [])
  useEffect(() => {
    if (!session?.user?.expiresAt) return
    const ms = Date.parse(session.user.expiresAt) - Date.now()
    if (!Number.isFinite(ms)) return
    const timer = window.setTimeout(retry, Math.max(0, Math.min(ms + 1, 2147483647)))
    return () => window.clearTimeout(timer)
  }, [session])
  return <Workspace key={session?.user?.login ?? ''} session={session} error={error} retry={retry} reauthRequired={reauthRequired} />
}
