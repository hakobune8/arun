# ARUN 2.0 Final PD v0.4 追補案 — GitHub での判断通知

2026年12月1日（日本時間）。オーナーの指示により、GitHub のメンションによる判断・操作の通知を Final の設計に含める。対象は #463 の F5・F6。比較基点は `19d4ec8158deea102aa31d9541729cd146890965`。この文書は Contract Gate に提示する設計案。適用する RDAD v0.4 draft は `6252c2f5b624b61ac754f458523a97691df8ceb3`。[Final Phase #463](https://github.com/hakobune8/arun/issues/463)・[Final PD v0.2](arun-2.0-final-pd.md)・[Final PD v0.3 追補](arun-2.0-final-pd-v0.3-kickoff.md)・[RDAD §2.2・§11](../web/public/rdad-v0.4-draft.html)

## 1. 通知の対象と操作

通知はプロジェクトごとに有効にする。ARUN が人への依頼を確定した時に、対象者へ GitHub の Issue コメントでメンションする。RFC の採択、Contract Gate／Plan Gate、成果物の受入など、Web に現行版の判断依頼がある場面を対象にする。停止時は、人の操作が必要で担当と次の操作が特定できる場合に通知する。

1. 対象プロジェクトと同じ登録リポジトリに、通知先として明示的に許可した Phase Tracking Issue があれば、そこへ投稿する。
2. Phase Tracking Issue を設定する前は、そのプロジェクトで投稿先として明示的に許可した起点 Issue を使える。Phase Tracking Issue の取得や権限の照合に失敗した場合は通知を保留し、担当者が設定を確認する。
3. 宛先は、現在の判断・操作権限とプロジェクトの通知設定の両方で照合できる GitHub アカウント。通知設定に GitHub の不変ユーザー ID を保存し、送信時にその ID の現在のログイン名を確認する。設定済みの判断者との対応が変わった場合は送信を保留し、運用者が設定を見直す。リポジトリを閲覧できることと、組織の通知条件を確認する。Issue 本文やモデル出力は通知先・宛先の設定に使わない。読取専用の起点 Issue、失効した資格、紐付けを解除した世代では投稿を拒む。[GitHub のアカウント ID](https://docs.github.com/en/rest/users/users#get-a-user-using-their-id)

投稿例は「@approver 配送ポータルの成果物を確認してください。[ARUN で確認](https://arun.example.invalid/#projects/delivery-portal?request=example-request)」。公開範囲をプロジェクトで確認し、本文は通知に必要な表示名、操作の要点、ARUN の認証付き画面へのリンクに限る。リンクは運用者が指定した Web origin と依頼の識別子から作る。開いた時点でユーザーと権限、依頼 ID、世代、対象版、期限を照合する。解決済み・期限切れ・旧版の依頼はその状態を表示する。承認や操作の記録は Web の既存の判断経路を使う。

通知リンクをログアウト状態で開いた場合は、GitHub ログインの前に ARUN 内の遷移先を保持し、認証後に元の依頼へ戻す。遷移先には同一 origin の有効なプロジェクト・依頼ルートを使う。外部 URL、不正な形式、期限切れの遷移情報では、認証後にプロジェクト一覧を表示する。ループバックの模擬 OAuth を使った基点の確認では、1440px と390pxの両方でログイン自体は成功し、遷移先が一覧に変わった。通知リンクの修正と検証は既存のログイン経路も対象にする。[ARUN の OAuth コールバック](../internal/server/auth.go)

GitHub App の installation token は対象 repo の Issues 書込に限定する。GitHub 側の受信は本人の閲覧権限と通知設定にもよる。App が投稿したことと、対象者の受信確認をそれぞれ記録する。[Issue コメント API](https://docs.github.com/en/rest/issues/comments#create-an-issue-comment)・[メンションの条件](https://docs.github.com/en/get-started/writing-on-github/getting-started-with-writing-and-formatting-on-github/basic-writing-and-formatting-syntax#mentioning-people-and-teams)・[通知設定](https://docs.github.com/en/subscriptions-and-notifications/get-started/configuring-notifications)

## 2. 記録、送信、復旧

| 項目 | 契約 |
| --- | --- |
| 正本 | Controller の判断・操作依頼。プロジェクト ID、紐付け世代、依頼 ID、対象版、操作種別、期限、宛先を持つ。通知記録には投稿先 repo の不変 ID、Issue の不変 ID、installation、GitHub コメント ID を結ぶ。 |
| 確定と送信 | 依頼 ID と宛先の不変ユーザー ID ごとに通知予定を永続化する。再起動や並行処理で同じ通知を増やさない。送信は依頼の永続化後に別処理で行い、Web の判断は送信結果を待たずに使える。送信直前に依頼・版・世代・権限と通知設定を再照合する。機能の有効化で過去の依頼を一括送信しない。 |
| 旧依頼 | 判断済み・期限切れ・失効・解除・版の差し替えが成立した時点で、未送信の通知は取り消す。送信中だった場合は同じ通知の結果を照合する。旧依頼のリンクを開いても当時の判断内容や権限で操作を進めない。 |
| 応答喪失 | 送った可能性がある場合は「通知結果を確認中」と記録し、同じ Issue 上の識別子と App の投稿者 ID で対象コメントを照合する。未送信と確定した一時障害に限り同じ通知予定を再試行する。対応するコメントが一意に確認できた場合に ID と URL を記録する。見つからない場合や複数見つかった場合は運用者へ回し、別の投稿先への切替も保留する。 |
| 拒否・表示 | 設定不足、読取専用、失効、宛先不明で環境外への書込を拒否する。Web では依頼の状態を表示し、投稿済み・確認中・送信できない理由は必要な時に詳細から確認できる。 |

基点にはスケジュール実行の Issue コメント送信がある。RDAD の判断要求とは連動していない。RDAD では既存の判断対象と世代の照合を使い、コメント送信をプロジェクト単位の GitHub App 権限に結ぶ。影響範囲は通知設定、依頼と通知台帳、App のコメント操作、認証後のリンク、監査。既存プロジェクトの通知は個別設定で有効になる。[現行のスケジュール通知](../internal/server/notifications.go)・[RDAD の判断要求](../internal/rdad/gate.go)・[リモート登録と権限](../internal/server/rdad_remote_registry.go)・[プロジェクト詳細の遷移](../web/src/ProjectsPage.tsx)

## 3. Contract Gate の検証条件

- **正しい人と場所。** Phase Tracking Issue に1コメントを作り、設定前の明示許可済み起点 Issue でも同じ内容を確認する。読取専用、別 repo、別世代、期限切れ、宛先差し替え、旧ログイン名を別アカウントが取得した場合は書込0件。障害時に別の Issue へ送られないことも確認する。
- **重複と復元。** コメントの保存直後に応答を失い、再起動・再送しても投稿は1件。送信結果が不明の間は、新規コメントが増えず Web で照合状態が分かる。承認済みの依頼へ新たな通知が出ない。
- **本人への到達。** 対象者が Web UI を開いていない状態から、明示承認済みの試験 Issue に1コメントを投稿する。本人が GitHub の通知で確認し、PC とモバイルでリンクから当該依頼へ遷移する。未ログイン・セッション切れの状態でも、認証後に同じ依頼へ戻る。外部 URL と期限切れの遷移情報がプロジェクト一覧に戻ることを確認する。受信、投稿 ID、対象版、Web の判断結果を実施記録に残す。通知を受けた別アカウントや後から失効したアカウントが判断できないことを検証する。

オーナーの Contract Gate では、通知イベント、投稿先、権限、重複防止、本人による受信確認の契約を判断する。承認後の Plan Gate で実装対象と、試験先・宛先・投稿回数を固定する。既存の試験 Issue 起票枠と、今回のコメント投稿の許可はそれぞれ記録する。[Final IP v0.2 §4](arun-2.0-final-ip.md)
