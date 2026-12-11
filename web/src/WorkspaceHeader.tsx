import { BookOpen, Boxes, ChevronDown, LogOut, Menu } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import type { FocusEvent, KeyboardEvent } from 'react'
import type { Language, T } from './rdadApi'

type MenuName = 'navigation' | 'account'

const trigger = 'inline-flex min-h-11 min-w-11 items-center justify-center gap-1 rounded-os px-2 text-sm hover:text-cyan-os focus-visible:outline-cyan-os'
const popup = 'absolute right-0 z-10 mt-1 max-w-[calc(100vw-2rem)] rounded-os border border-line bg-panel p-2 text-sm shadow-xl'
const link = 'flex min-h-11 items-center gap-1.5 rounded-os px-2 hover:text-cyan-os focus-visible:outline-cyan-os'

function NavigationLinks({ onSelect, t }: { onSelect?: () => void; t: T }) {
  return <>
    <a className={link} href="#projects" onClick={onSelect}>{t('Projects', 'プロジェクト')}</a>
    <a className={link} href="/rdad-v0.4.html" target="_blank" rel="noopener" onClick={onSelect}>
      <BookOpen aria-hidden="true" className="size-4 shrink-0 text-cyan-os" />
      {t('RDAD specification', 'RDAD 仕様')}<span className="sr-only"> {t('(opens in a new tab)', '（新しいタブで開く）')}</span>
    </a>
  </>
}

export default function WorkspaceHeader({ login, language, setLanguage, t }: {
  login?: string; language: Language; setLanguage: (language: Language) => void; t: T
}) {
  const [menu, setMenu] = useState<MenuName | null>(null)
  const navigation = useRef<HTMLDivElement>(null)
  const account = useRef<HTMLDivElement>(null)
  const navigationTrigger = useRef<HTMLButtonElement>(null)
  const accountTrigger = useRef<HTMLButtonElement>(null)
  const desktopNavigation = useRef<HTMLElement>(null)
  const navigationId = useId()
  const accountId = useId()

  useEffect(() => {
    if (!menu) return
    function closeOnOutside(event: MouseEvent) {
      if (!(event.target instanceof Node) || navigation.current?.contains(event.target) || account.current?.contains(event.target)) return
      const focused = document.activeElement
      const active = menu === 'navigation' ? navigation : account
      // Keep focus on an outside control the user intentionally activated.
      if (focused === document.body || active.current?.contains(focused)) {
        const button = menu === 'navigation' ? navigationTrigger : accountTrigger
        button.current?.focus()
      }
      setMenu(null)
    }
    document.addEventListener('click', closeOnOutside)
    return () => document.removeEventListener('click', closeOnOutside)
  }, [menu])

  useEffect(() => {
    const wide = window.matchMedia('(min-width: 40rem)')
    function handleWidth(event: MediaQueryListEvent) {
      const focused = document.activeElement
      if (event.matches) {
        if (navigation.current?.contains(focused)) desktopNavigation.current?.querySelector('a')?.focus()
        setMenu(current => current === 'navigation' ? null : current)
      } else if (desktopNavigation.current?.contains(focused)) {
        navigationTrigger.current?.focus()
      }
    }
    wide.addEventListener('change', handleWidth)
    return () => wide.removeEventListener('change', handleWidth)
  }, [])

  function toggle(name: MenuName) {
    if (menu === name) closeAndReturn(name)
    else setMenu(name)
  }
  function closeAndReturn(name: MenuName) {
    setMenu(null)
    const button = name === 'navigation' ? navigationTrigger : accountTrigger
    button.current?.focus()
  }
  function onEscape(event: KeyboardEvent, name: MenuName) {
    if (event.key !== 'Escape' || menu !== name) return
    event.preventDefault()
    event.stopPropagation()
    closeAndReturn(name)
  }
  function onLeave(event: FocusEvent, name: MenuName) {
    if (event.relatedTarget instanceof Node && !event.currentTarget.contains(event.relatedTarget)) {
      setMenu(current => current === name ? null : current)
    }
  }

  const navigationLabel = t('Main navigation', 'メインナビゲーション')
  const languagePicker = <select aria-label={t('UI language', '表示言語')}
    className="min-h-11 min-w-0 rounded-os border border-line bg-void px-2 text-sm focus-visible:outline-cyan-os"
    value={language} onChange={event => {
      setLanguage(event.target.value === 'ja' ? 'ja' : 'en')
      if (login) closeAndReturn('account')
    }}>
    <option value="en" lang="en">English</option><option value="ja" lang="ja">日本語</option>
  </select>

  return <header className="border-b border-line bg-void/90">
    <div className="mx-auto flex max-w-6xl items-center gap-2 px-4 py-2 sm:gap-5 sm:px-6">
      <a href="#projects" aria-label={t('ARUN home', 'ARUN ホーム')} className="inline-flex min-h-11 shrink-0 items-center gap-1.5 font-semibold text-ink">
        <Boxes aria-hidden="true" className="size-6 text-cyan-os" /> ARUN
      </a>
      <nav ref={desktopNavigation} aria-label={navigationLabel} className="hidden items-center text-sm sm:flex">
        <NavigationLinks t={t} />
      </nav>
      <div className="ml-auto flex min-w-0 items-center gap-1">
        {login ? <div ref={account} className="relative min-w-0"
          onKeyDown={event => onEscape(event, 'account')} onBlur={event => onLeave(event, 'account')}>
          <button ref={accountTrigger} data-testid="account-menu" type="button" aria-expanded={menu === 'account'} aria-controls={accountId}
            title={'@' + login} onClick={() => toggle('account')} className={trigger + ' max-w-full'}>
            <span className="sr-only">{t('Account menu', 'アカウントメニュー')} </span>
            <span className="max-w-24 truncate sm:max-w-48">@{login}</span>
            <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-soft" />
          </button>
          <div id={accountId} hidden={menu !== 'account'} className={popup + ' w-44'}>
            <div className="grid gap-1">
              {languagePicker}
              <a className={link + ' border-t border-line'} href="/auth/logout" onClick={() => closeAndReturn('account')}>
                <LogOut aria-hidden="true" className="size-4" />{t('Sign out', 'サインアウト')}
              </a>
            </div>
          </div>
        </div> : languagePicker}
        <div ref={navigation} className="relative shrink-0 sm:hidden"
          onKeyDown={event => onEscape(event, 'navigation')} onBlur={event => onLeave(event, 'navigation')}>
          <button ref={navigationTrigger} type="button" aria-label={t('Navigation menu', 'ナビゲーションメニュー')}
            aria-expanded={menu === 'navigation'} aria-controls={navigationId} onClick={() => toggle('navigation')} className={trigger}>
            <Menu aria-hidden="true" className="size-5" />
          </button>
          <nav id={navigationId} aria-label={navigationLabel} hidden={menu !== 'navigation'} className={popup + ' w-48'}>
            <NavigationLinks t={t} onSelect={() => closeAndReturn('navigation')} />
          </nav>
        </div>
      </div>
    </div>
  </header>
}
