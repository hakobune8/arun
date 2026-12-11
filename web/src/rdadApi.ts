export const sessionRequiredEvent = 'arun:session-required'

export type Language = 'ja' | 'en'
export type T = (en: string, ja: string) => string

export class ApiError extends Error {
  status: number
  readonly code?: string
  constructor(status: number, detail: string, code?: string) {
    super(detail)
    this.status = status
    this.code = code
  }
}

export async function readResponse(path: string, init?: RequestInit): Promise<Response> {
  const res = await fetch('/api/rdad/' + path, { cache: 'no-store', ...init })
  if (!res.ok) {
    if (res.status === 401 && !init?.signal?.aborted) window.dispatchEvent(new Event(sessionRequiredEvent))
    const problem = await res.json().catch(() => ({}))
    throw new ApiError(res.status, typeof problem.error === 'string' ? problem.error : res.statusText,
      typeof problem.code === 'string' ? problem.code : undefined)
  }
  return res
}

export async function read<T>(path: string, init?: RequestInit): Promise<T> {
  return (await readResponse(path, init)).json()
}

export function explain(err: unknown, t: T): string {
  if (err instanceof ApiError) {
    const hints: Record<number, string> = {
      401: t('Sign in again.', '再度サインインしてください。'),
      403: t('Permission denied. Check your grant.', '操作権限を確認してください。'),
      409: t('Request changed or already decided. Refresh to check.', '判断対象が変わったか、判断済みです。更新してください。'),
      410: t('This request has expired.', 'この判断要求は期限切れです。'),
    }
    return [String(err.status), hints[err.status], err.message].filter(Boolean).join(' ')
  }
  return t('The server response could not be confirmed.', 'サーバーの応答を確認できませんでした。')
}

export function shortCommit(commit: string) {
  return commit.slice(0, 7)
}
