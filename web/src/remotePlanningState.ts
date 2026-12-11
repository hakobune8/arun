import type { T } from './rdadApi'

export type GateKind = 'contract' | 'plan'
export type Decision = 'approve' | 'return' | 'decline'
export type GateRecord = { kind: GateKind; requestId: string; version: string; expires: string; decision?: {action: Decision; actor: string; at: string; reason?: string} }
export type Gate = GateRecord & {
  canDecide: boolean
  draft?: {contractVersion?: string; title: string; summary: string; selfReview: string; recommendation: string; impact: string; evidence: Record<string, string>; blockers?: string[]; work?: {id: string; dependsOn?: string[]}[]}
}
export type Planning = {
  state: string
  contract?: Gate; plan?: Gate; history?: GateRecord[]
  defaultModelPreset?: { id: string; version: string }
  start?: {canStart: boolean; environment?: string; maxBudget?: number; expires?: string; actor?: string; approvedAt?: string; startedAt?: string}
}
export type PlanningAction = Pick<GateRecord, 'requestId' | 'version'> & {action?: Decision; reason?: string}
export type Save = (operation: GateKind | 'start', action: PlanningAction) => Promise<void>

export function planningLabel(state: string, t: T) {
  switch (state) {
    case 'preparing_contract': return t('Design in preparation', '設計案を準備中')
    case 'awaiting_contract': return t('Design decision pending', '設計の判断待ち')
    case 'held_contract': return t('Design on hold', '設計を保留中')
    case 'expired_contract': return t('Design request expired', '設計の判断期限切れ')
    case 'preparing_plan': return t('Implementation plan in preparation', '実装計画を準備中')
    case 'awaiting_plan': return t('Implementation plan decision pending', '実装計画の判断待ち')
    case 'held_plan': return t('Implementation plan on hold', '実装計画を保留中')
    case 'expired_plan': return t('Implementation plan request expired', '実装計画の判断期限切れ')
    case 'awaiting_start': return t('Waiting to start implementation', '実装開始待ち')
    case 'start_authorized': return t('Starting implementation', '実装を開始中')
    case 'start_expired': return t('Authorization to start expired', '実装の着手許可が期限切れ')
    case 'start_held': return t('Implementation start on hold', '実装開始を保留中')
    case 'started': return t('Implementation started', '実装を開始済み')
    default: return ''
  }
}

export function planningGateLabel(kind: GateKind, t: T) {
  return kind === 'contract' ? t('Design (Contract Gate)', '設計案（Contract Gate）') : t('Implementation plan (Plan Gate)', '実装計画（Plan Gate）')
}

export function planningPending(planning?: Planning) {
  return !!(planning?.contract?.canDecide || planning?.plan?.canDecide)
}
