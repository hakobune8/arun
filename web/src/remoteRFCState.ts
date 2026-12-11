import type { T } from './rdadApi'

export type RFCDecisionAction = 'adopt' | 'return' | 'decline'

export type RFCProvenance = {
  sha256?: string
  executionId: string
  issueSha256: string
  admissionSha256: string
  bundle: { id: string; version: string }
  preset: { id: string; version: string }
  gatewayId: string
  deployment: string
  modelVersion: string
  indexVersion?: string
  searchVersion?: string
  indexSha256?: string
  originals: { id: string; version: string; source: string; sha256: string; chunkId?: string; searchSha256?: string }[]
}

export type RFC = {
  state: '' | 'queued' | 'running' | 'ready' | 'stopped' | 'stopping' | 'canceled' | 'adopted' | 'returned' | 'declined'
  sourceOperation: string
  sourceCanceled?: boolean
  reason?: string
  version?: string
  decisionDeadline?: string
  canDecide?: boolean
  canStop?: boolean
  canRestart?: boolean
  executionTarget?: string
  provenance?: RFCProvenance
  accounting?: 'actual_cost_unknown' | 'usage_incomplete' | 'reconciled' | 'unavailable'
  draftRestricted?: boolean
  cancellation?: {actor: string; reason: string; at: string}
  draft?: {goal: string; scope: string[]; acceptance: string[]; openIssues?: string[]}
  decision?: {action: RFCDecisionAction; actor: string; reason?: string; at: string}
}

export function rfcAccounting(accounting: RFC['accounting'], t: T) {
  switch (accounting) {
    case 'actual_cost_unknown': return t('Cost unconfirmed. The reservation stays held while the operator checks the bill.', '実費未確定。運用担当者が明細を確認するまで予約を保持します。')
    case 'usage_incomplete': return t('Cost matched. The operator checks the remaining usage.', '実費は照合済みです。運用担当者が欠測している利用量を確認します。')
    case 'reconciled': return t('Cost reconciled.', '実費照合済み')
    case 'unavailable': return t('Accounting status unavailable. The operator checks the ledger.', '費用の照合状態を確認できません。運用担当者が台帳を確認します。')
    default: return ''
  }
}

export function rfcLabel(state: RFC['state'], t: T) {
  switch (state) {
    case 'queued': return t('RFC preparation queued', 'RFC 準備待ち')
    case 'running': return t('Drafting RFC', 'RFC 作成中')
    case 'ready': return t('Awaiting RFC decision', 'RFC の判断待ち')
    case 'stopped': return t('RFC preparation stopped', 'RFC 準備停止')
    case 'stopping': return t('Checking worker shutdown', '停止確認中')
    case 'canceled': return t('Worker stopped', 'ワーカー停止済み')
    case 'adopted': return t('RFC adopted', 'RFC 採択済み')
    case 'returned': return t('RFC returned', 'RFC 差戻し')
    case 'declined': return t('RFC declined', 'RFC 見送り')
    default: return ''
  }
}

export function rfcNext(rfc: RFC, t: T) {
  switch (rfc.state) {
    case 'queued': return t('ARUN checks the source issue and permissions.', 'ARUN が起点 Issue と権限を確認します。')
    case 'running': return t('The agent drafts the goal and acceptance conditions.', 'エージェントが Goal と受入条件を作成中です。')
    case 'ready': return rfc.canDecide ? '' : t('The project owner reviews the RFC.', '所管者が判断します。')
    case 'adopted': return t('Next is the Contract Gate.', '次は Contract Gate です。')
    case 'stopping': return t('ARUN is reconciling the worker shutdown and usage.', 'ARUN がワーカーの終了と費用を照合しています。')
    case 'canceled': return rfc.canRestart ? t('The owner can request a restart.', '所管者が再開を依頼できます。')
      : t('The owner checks restart permissions and budget.', '所管者が再開権限と予算を確認します。')
    case 'returned': return t('The project owner checks the reason before requesting a new draft.', '所管者が差戻し理由を確認します。')
    case 'stopped':
      switch (rfc.reason) {
        case 'runner_unavailable': return t('The operator needs to configure the RFC preparation worker.', '運用担当者が RFC 準備の実行環境を確認してください。')
        case 'budget_unavailable': return t('The operator checks the RFC preparation budget.', '運用担当者が RFC 準備の予算を確認してください。')
        case 'access_denied': return t('The operator checks the repository and preparation grants.', '運用担当者がリポジトリと準備の権限を確認してください。')
        case 'outcome_unknown': return t('The operator reconciles the preparation result and reservation.', '運用担当者が準備結果と予約を照合してください。')
        case 'source_unavailable': return t('The owner checks the saved source issue.', '所管者が登録した起点 Issue を確認してください。')
        default: return t('The operator checks why the draft could not be verified.', '運用担当者が RFC 案を確認できない理由を調べてください。')
      }
    default: return ''
  }
}
