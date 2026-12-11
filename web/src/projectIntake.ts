import { useEffect, useState } from 'react'
import { ApiError, read } from './rdadApi'
import type { T } from './rdadApi'

type Version = { id: string; version: string }
export type IntakeSelection = {
  schemaVersion: 1
  bundle: Version
  preset: Version
  selectionDigest: string
}
export type IntakeChoice = IntakeSelection & {
  approval: 'approved'
  originals: (Version & { source: string })[]
  destination: string
  currency: string
  limitMicros: number
}
type IntakePreview = { schemaVersion: 1; repositoryId: number; generation: number; choices: IntakeChoice[] }
type IntakeResult = { key: string; revision: number } & ({ choices: IntakeChoice[] } | { status: number })

export function intakeRejected(err: unknown): err is ApiError {
  return err instanceof ApiError && err.code === 'intake_selection_rejected'
}

export function intakeError(status: number, t: T) {
  if (status === 401) return t('Sign in again before confirming the selection.', '再度サインインしてから選択内容を確認してください。')
  if (status === 403) return t('Access to this selection was revoked. Reload the available choices.', '資料またはモデルを利用する権限が失効しました。選択肢を再取得してください。')
  if (status === 409) return t('The selection or registration changed. Reload the choices and review the versions again.', '選択内容または登録状態が変わりました。選択肢を再取得し、版を確認し直してください。')
  return t('The available choices could not be loaded. Try again.', '選択肢を取得できませんでした。再取得してください。')
}

export function useProjectIntake(repositoryId: number, generation: number, refreshVersion: number) {
  const key = repositoryId ? [repositoryId, generation, refreshVersion].join('/') : ''
  const [revision, setRevision] = useState(0)
  const [result, setResult] = useState<IntakeResult | null>(null)
  const [digest, select] = useState('')
  useEffect(() => {
    if (!key) return
    const path = 'projects/remotes/intake?' + new URLSearchParams({ repositoryId: String(repositoryId), generation: String(generation) })
    const controller = new AbortController()
    read<IntakePreview>(path, { signal: controller.signal }).then(preview => {
      if (preview.schemaVersion !== 1 || preview.repositoryId !== repositoryId || preview.generation !== generation ||
          !Array.isArray(preview.choices) || preview.choices.some(item => item.schemaVersion !== 1 || item.approval !== 'approved')) {
        throw new Error('Intake response does not match its registration')
      }
      if (!controller.signal.aborted) setResult({ key, revision, choices: preview.choices })
    }).catch(err => {
      if (!controller.signal.aborted) setResult({ key, revision, status: err instanceof ApiError ? err.status : 0 })
    })
    return () => controller.abort()
  }, [key, revision, repositoryId, generation])

  const current = result?.key === key && result.revision === revision ? result : null
  const choices = current && 'choices' in current ? current.choices : []
  return {
    loading: !!key && !current,
    status: current && 'status' in current ? current.status : null,
    choices,
    selected: choices.find(choice => choice.selectionDigest === digest),
    select,
    refresh: () => { select(''); setRevision(value => value + 1) },
    reject: (status: number) => { select(''); setResult({ key, revision, status }) },
  }
}
