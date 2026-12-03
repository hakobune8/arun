import { useEffect, useState } from 'react'

export type ProjectVisibility = {
  hidden: ReadonlySet<string>
  setHidden: (project: string, hidden: boolean) => void
}

export const workVisibilityKey = (id: string) => 'work:' + id

function storedProjects(key: string): Set<string> {
  try {
    const saved: unknown = JSON.parse(localStorage.getItem(key) ?? '[]')
    if (Array.isArray(saved)) return new Set(saved.filter((id): id is string => typeof id === 'string'))
  } catch { /* The preference can still be used in this tab. */ }
  return new Set()
}

export function useProjectVisibility(login: string): ProjectVisibility {
  const key = 'arun.hidden-projects.' + login.toLowerCase()
  const [hidden, setHidden] = useState(() => storedProjects(key))
  useEffect(() => {
    function sync(event: StorageEvent) {
      if (event.key === key || event.key === null) setHidden(storedProjects(key))
    }
    window.addEventListener('storage', sync)
    return () => window.removeEventListener('storage', sync)
  }, [key])

  return {hidden, setHidden: (project, hide) => {
    const next = new Set(hidden)
    if (hide) next.add(project)
    else next.delete(project)
    setHidden(next)
    try { localStorage.setItem(key, JSON.stringify([...next])) } catch { /* This tab still updates. */ }
  }}
}
