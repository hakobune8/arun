import type { T } from './rdadApi'

export type RecoveryRequest = {
  id: string
  wp: string
  stopId: string
  status: 'accepted' | 'undelivered' | 'received' | 'rechecking' | 'resumed' | 'proposal' | 'stale'
  actor: string
  reason?: string
  detail?: string
  agent?: string
  requestedAt?: string
  receivedAt?: string
}

export type RecoveryFields = {
  stopId?: string
  canRequestRecovery?: boolean
  recoveryRequest?: RecoveryRequest
}

export function waitingForAgent(request?: RecoveryRequest) {
  return request?.status === 'accepted' || request?.status === 'undelivered' ||
    request?.status === 'received' || request?.status === 'rechecking'
}

export function recoveryReason(reason: string, t: T) {
  switch (reason) {
    case 'The recovery agent has not confirmed receipt; check that it is running':
      return t(reason, 'エージェントから受領記録が届いていません。')
    case 'Waiting for independent verification evidence for the original candidate':
      return t(reason, '元の候補を再検証するため、独立検証の証拠が届くのを待っています。')
    case 'The original execution returned its candidate for verification':
      return t(reason, '停止前の実行から候補が届き、検証を再開しました。')
    case 'A required work package is incomplete':
      return t(reason, '先に完了が必要な作業があります。')
    case 'No further revision is approved':
      return t(reason, '次の修正はまだ承認されていません。')
    case 'reservation budget unavailable':
      return t(reason, 'この実行に必要な予算を予約できません。')
    case 'another worker has not confirmed termination':
      return t(reason, '別のワーカーの終了を確認できていません。')
    case 'An approved-path Builder proposal is required':
      return t(reason, '許可された変更範囲で、実装担当からの提案が必要です。')
    case 'No recovery agent is registered for this project':
      return t(reason, 'この案件には復旧エージェントが登録されていません。')
    case 'The registered recovery agent is unavailable':
      return t(reason, '登録済みの復旧エージェントに接続できません。')
    case 'Waiting for the original execution result':
      return t(reason, '停止前の実行結果を照合しています。')
    case 'Recovery authority has ended':
      return t(reason, '再開依頼の権限が失効しています。')
    case 'The original stop is no longer current':
      return t(reason, '依頼時から停止状態が変わっています。')
    case 'The recovery response does not match this request':
      return t(reason, 'エージェントの応答とこの依頼を照合できませんでした。')
    case 'Decision permission expired or was revoked':
      return t(reason, '判断権限が失効または取り消されています。')
    case 'Decisions are disabled for this phase':
      return t(reason, 'この Phase では判断操作が許可されていません。')
    case 'Decision target is no longer current':
      return t(reason, '判断対象が変更されています。')
    default: {
      const engine = /^execution adapter unavailable: (.+)$/.exec(reason)?.[1]
      return engine ? t(reason, '計画が指定する実行環境「' + engine + '」を利用できません。') : reason
    }
  }
}
