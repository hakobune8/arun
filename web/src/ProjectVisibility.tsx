import type { T } from './rdadApi'
import type { ProjectVisibility } from './useProjectVisibility'

export function ProjectVisibilityAction({ project, visibility, returnToList, t }: {
  project: string; visibility: ProjectVisibility; returnToList?: boolean; t: T
}) {
  const hidden = visibility.hidden.has(project)
  return <button type="button" className="inline-flex min-h-10 items-center justify-self-start rounded-os border border-line px-3 text-sm hover:border-cyan-os"
    onClick={() => {
      visibility.setHidden(project, !hidden)
      if (returnToList) window.location.hash = '#projects'
    }}>
    {hidden ? t('Show in project list', '一覧に戻す') : t('Hide from project list', '一覧から非表示')}
  </button>
}
