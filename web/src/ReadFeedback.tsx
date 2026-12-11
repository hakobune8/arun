import { projectSignInURL } from './authNavigation'
import { ApiError, explain } from './rdadApi'
import type { T } from './rdadApi'
import type { ReadState } from './readState'

export default function ReadFeedback({ state, onRetry, message, t }: {
  state: ReadState<unknown>
  onRetry?: () => void
  message?: string
  t: T
}) {
  if (state.error != null) {
    const denied = state.error instanceof ApiError && [403, 404].includes(state.error.status)
    const signIn = state.error instanceof ApiError && state.error.status === 401
    return <div className="grid justify-items-start gap-2 text-sm">
      <p role="alert" className="break-words text-red-os">{message ?? (denied
        ? t('You no longer have access to this content.', 'この内容を閲覧する権限がありません。') + ' (' + (state.error as ApiError).status + ')'
        : explain(state.error, t))}</p>
      {signIn ? <a className="text-cyan-os underline" href={projectSignInURL()}>{t('Sign in', 'サインイン')}</a>
        : !denied && onRetry && <button type="button" className="text-cyan-os underline" onClick={onRetry}>{t('Retry', '再試行')}</button>}
    </div>
  }
  return <p role="status" className={state.loading ? 'text-sm text-soft' : 'sr-only'}>{state.loading && (state.value === null
    ? t('Loading…', '読み込み中…') : t('Refreshing…', '再取得中…'))}</p>
}
