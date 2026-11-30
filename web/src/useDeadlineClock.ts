import { useEffect, useState } from 'react'

export default function useDeadlineClock(expires: number) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const check = () => setNow(Date.now())
    const timer = Number.isFinite(expires) && expires > now
      ? window.setTimeout(check, Math.min(Math.max(0, expires - Date.now() + 1), 2147483647))
      : undefined
    window.addEventListener('focus', check)
    return () => { window.clearTimeout(timer); window.removeEventListener('focus', check) }
  }, [expires, now])

  return [now, setNow] as const
}
