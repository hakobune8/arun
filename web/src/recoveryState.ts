import type { T } from './rdadApi'

export type ProposalAction = 'approve' | 'decline'

export type ProposalReview = {
  actor: string; action: ProposalAction; at: string; reason?: string; proposalDigest: string
}

export type PlanPreparation = {
  id: string; agent: string; status: 'accepted' | 'undelivered' | 'received' | 'draft' | 'blocked' | 'stale'
  detail?: string; receivedAt?: string
  result?: { detail?: string; draft?: { before: string; after: string; rationale: string; nextAction: string } }
}

export type RecoveryRequest = {
  id: string
  projectId: string
  wp: string
  stopId: string
  status: 'accepted' | 'undelivered' | 'received' | 'rechecking' | 'resumed' | 'proposal' | 'stale'
  actor: string
  reason?: string
  detail?: string
  agent?: string
  requestedAt?: string
  receivedAt?: string
  proposalDigest?: string
  proposalDetail?: string
  review?: ProposalReview
  preparation?: PlanPreparation
  result?: { outcome?: string; detail?: string; agent?: string }
}

export type RevisionLink = {
  wp: string; revisionDigest: string; status: 'approved' | 'dispatched' | 'result' | 'blocked'; requestId?: string
}

export function revisionLinkLabel(status: RevisionLink['status'], t: T) {
  switch (status) {
    case 'result': return t('View the artifact and verification', '成果物と検証結果を見る')
    case 'blocked': return t('View the reason work stopped', '停止理由を確認')
    case 'approved': return t('Check whether work has been sent', '実行依頼の状況を見る')
    case 'dispatched': return t('Check whether the result has arrived', '実行結果の到着状況を見る')
  }
}

export type PlanRevision = {
  status: 'blocked' | 'ready' | 'approved' | 'dispatched' | 'resumed'; canApprove?: boolean; reason?: string
  projectId: string; phase: string; wp: string; stopId: string; requestId: string; proposalDigest: string
  preparationId?: string; draftDigest?: string; revisionDigest?: string; oldPlanSHA256?: string; newPlanSHA256?: string
  fromEngine?: string; toEngine?: string; environmentId?: string; worker?: string; binarySHA256?: string
  files?: string[]; contract?: { version: string; target_os: string; conditions?: { id: string; path: string; sha256: string }[] }
  reserve?: number; remaining?: number; budget?: number; expires?: string; approvedBy?: string; approvedAt?: string
  executionId?: string; candidateSHA?: string; manifestSHA256?: string
}

export function executionLink(project: string, wp: string, revision?: string) {
  const query = new URLSearchParams({ execution: wp })
  if (revision) query.set('revision', revision)
  return '#projects/' + encodeURIComponent(project) + '?' + query
}

export function revisionPending(revision?: PlanRevision) {
  return revision?.status === 'approved' || revision?.status === 'dispatched'
}

export type RecoveryFields = {
  planRevision?: PlanRevision
  stopId?: string
  canRequestRecovery?: boolean
  recoverySetupRequired?: boolean
  recoveryRequest?: RecoveryRequest
  recoveryHistory?: RecoveryRequest[]
}

export function proposalTarget(request?: RecoveryRequest) {
  return request?.proposalDigest ? [request.stopId, request.id, request.proposalDigest].join(':') : ''
}

export function proposalLink(project: string, wp: string, request?: RecoveryRequest, draftOnly = false) {
  const query = new URLSearchParams({ proposal: wp })
  const target = request?.wp === wp ? proposalTarget(request) : ''
  if (target) query.set('target', target)
  if (draftOnly) query.set('view', 'draft')
  return '#projects/' + encodeURIComponent(project) + '?' + query
}

export function proposalOutcome(action: ProposalAction, t: T) {
  return action === 'approve' ? t('Proposal approved', '変更案を承認済み')
    : t('Proposal declined', '変更案を見送り済み')
}

export function waitingForAgent(request?: RecoveryRequest, currentStop?: string) {
  if (request?.status === 'proposal' && request.review?.action === 'approve' && request.stopId === currentStop) {
    const preparation = request.preparation
    return !preparation || ['accepted', 'undelivered', 'received'].includes(preparation.status)
  }
  return request?.status === 'accepted' || request?.status === 'undelivered' ||
    request?.status === 'received' || request?.status === 'rechecking'
}

export const signedEvidenceUnavailable = 'signed verification evidence unavailable'

export function evidenceRecoveryStep(owner: string, login: string, t: T) {
  if (owner && owner.toLowerCase() === login.toLowerCase()) {
    return t('Restore the verification record and artifact from the protected backup, then refresh this project.',
      '保護されたバックアップから検証記録と成果物を復元し、プロジェクトを再読み込みしてください。')
  }
  return t('Waiting for the project owner' + (owner ? ' (' + owner + ')' : '') + ' to restore the verification record.',
    'プロジェクトオーナー' + (owner ? '（' + owner + '）' : '') + 'による検証記録の復元を待っています。')
}

export function pendingWorker(reason?: string) {
  return reason && /^waiting for (.+) worker result$/.exec(reason)?.[1]
}

export function recoveryReason(reason: string, t: T) {
  switch (reason) {
    case signedEvidenceUnavailable:
      return t('The artifact could not be matched to its signed verification record.', '成果物と署名付きの検証記録を照合できません。')
    case 'No authorized registered Native environment matches this draft':
      return t(reason, 'この下書きの実行に使える登録済み Native 環境を特定できません。')
    case 'registered worker registration unavailable':
      return t('The execution environment registration could not be read.', '実行環境の登録情報を読み取れません。')
    case 'The authorized Native worker is unavailable':
      return t(reason, '許可された Native ワーカーを利用できません。')
    case 'The original pre-execution stop is no longer current':
      return t(reason, '初回実行前の停止状態が変わっています。')
    case 'The execution grant is unavailable or expired':
      return t(reason, '実行権限が失効しているか、必要な操作が許可されていません。')
    case 'The reservation exceeds the remaining project budget':
      return t(reason, '必要な予約額がプロジェクトの残予算を超えています。')
    case 'The revised candidate verification evidence is unavailable':
      return t(reason, '改訂計画で元の WP が返した候補について、検証の証拠を照合できません。')
    case 'A dependency, worker, or publication still holds this work':
      return t(reason, '依存する作業、ワーカー、または公開処理が完了するのを待っています。')
    case 'The authorized plan preparation agent is unavailable':
      return t(reason, '改訂案を作成する登録済みのエージェントに接続できません。')
    case 'The plan preparation response does not match this job':
      return t(reason, 'エージェントの応答を、この改訂案の作成依頼と照合できません。')
    case 'The original stop or its authorization is no longer current':
      return t(reason, '依頼時の停止状態または権限が変わりました。')
    case 'The plan preparation agent has not confirmed receipt; check that it is running':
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
      return t(reason, 'このプロジェクトには復旧エージェントが登録されていません。')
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
      const worker = pendingWorker(reason)
      if (worker) {
        const name = worker === 'codex' ? 'Codex' : worker === 'native' ? 'Native' : worker
        return t('ARUN is waiting for the ' + name + ' result.', 'ARUN が ' + name + ' の実行結果を待っています。')
      }
      const engine = /^execution adapter unavailable: (.+)$/.exec(reason)?.[1]
      return engine ? t(reason, '計画が指定する実行環境「' + engine + '」を利用できません。') : reason
    }
  }
}
