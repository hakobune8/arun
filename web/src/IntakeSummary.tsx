import type { IntakeChoice } from './projectIntake'
import type { T } from './rdadApi'

export function IntakeSummary({ choice, t }: { choice: IntakeChoice; t: T }) {
  return <dl className="grid gap-2 break-words rounded-os border border-line p-3 text-sm">
    <div><dt className="text-soft">{t('Context Bundle', '資料 Bundle')}</dt><dd>{choice.bundle.id} · {choice.bundle.version}</dd></div>
    <div><dt className="text-soft">{t('Originals', '原本')}</dt><dd>
      <ul>{choice.originals.map(original => <li key={original.id}>{original.source} · {original.version}</li>)}</ul>
    </dd></div>
    <div><dt className="text-soft">{t('Model preset', 'モデルプリセット')}</dt><dd>{choice.preset.id} · {choice.preset.version}</dd></div>
    <div><dt className="text-soft">{t('Destination', '送信先')}</dt><dd>{choice.destination}</dd></div>
    <div><dt className="text-soft">{t('Reservation limit', '予約上限')}</dt>
      <dd>{new Intl.NumberFormat(document.documentElement.lang, { style: 'currency', currency: choice.currency, maximumFractionDigits: 6 }).format(choice.limitMicros / 1_000_000)}</dd>
    </div>
    <div><dt className="text-soft">{t('Approval', '承認状態')}</dt><dd>{t('Approved', '承認済み')}</dd></div>
  </dl>
}
