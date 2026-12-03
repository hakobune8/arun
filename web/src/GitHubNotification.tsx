import type { T } from './rdadApi'

export type NotificationStatus = {
  status: 'pending' | 'checking' | 'sent' | 'blocked'
  reason?: 'review' | 'origin' | 'access' | 'target' | 'preflight' | 'rejected'
}

export function GitHubNotification({ notification, t }: { notification?: NotificationStatus; t: T }) {
  if (!notification) return null
  const label = {
    pending: t('GitHub notification pending', 'GitHub 通知を準備中'),
    checking: notification.reason === 'review' ? t('GitHub notification needs review', 'GitHub 通知を要確認')
      : t('Checking GitHub delivery', 'GitHub 通知の結果を確認中'),
    sent: t('Posted on GitHub', 'GitHub に投稿済み'),
    blocked: t('Could not notify on GitHub', 'GitHub に通知できません'),
  }[notification.status]
  const reasons = {
    review: t('Ask your operator to check the original Issue.', '運用担当者に元の Issue の確認を依頼してください。'),
    origin: t('Check the Web URL configuration.', 'Web URL の設定を確認してください。'),
    access: t('Check the recipient and GitHub App permissions.', '宛先と GitHub App の権限を確認してください。'),
    target: t('Check the configured Issue.', '投稿先 Issue を確認してください。'),
    preflight: t('Check the connection to GitHub.', 'GitHub への接続を確認してください。'),
    rejected: t('GitHub rejected the comment.', 'GitHub がコメントを拒否しました。'),
  }
  return <p role="status" className="text-sm text-soft" data-testid="github-decision-notification">
    {label}{notification.reason && <span className="ml-2">{reasons[notification.reason]}</span>}
  </p>
}
