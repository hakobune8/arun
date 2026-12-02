# 初回 Gate と実装開始

起点 Issue から RFC を作成し、所管者が採択します。続いて設計案を Contract Gate で、実装計画を Plan Gate で判断します。書類を承認した後、所管者が実行環境・予算上限・期限を確認して「実装を開始」を選ぶと、Controller が承認版の最初の WP を始めます。

## 運用者が準備するもの

- カタログの対象リポジトリに `initialPlanning` を追加します。必須項目は `generation`、`owner`（`userId` と `login`）、`drafts`（保護済み準備ディレクトリの絶対パス）、`phase`（カタログ内の Phase ID）、`expires`（RFC3339）です。所管者には従来のリポジトリ操作権限も付与します。
- 対象 Phase のカタログ項目に `planningOnly: true` を設定します。専用の Phase 設定、checkout、保存先を用意し、Phase 設定の `executionEnvironment` を実行許可の環境名と一致させます。普通のプロジェクト登録と自動開始用の `startKey` は使いません。
- 判断を委譲するときは `reviewers` に `userId`、`login`、`expires` と `versions` を記録します。`versions` には `contract` または `plan` をキーに、対象版の digest を指定します。委譲者は対象版を判断できます。実装開始は所管者が記録します。
- `start` は承認済み実装計画への別の許可です。`planVersion`、`environment`、`maxBudget`（Controller の予算単位）、`operations`、`expires` を指定します。Phase の予算と操作はこの許可の範囲内に収め、Native の実行を使います。

## 準備成果物

承認された準備プロセスが `contract.json` と `plan.json` を保護領域に原子的に置きます。この候補のローカル検証では模擬成果物を使います。運用者の信頼下にあるファイルのみを読み込みます。GitHub の Issue 本文や Web からの判断では書き換えられません。

両ファイルには `schema: 1`、`kind`（`contract` または `plan`）、`subject`、`title`、`summary`、`recommendation`、`impact`、`selfReview`、`evidence` を記録します。`subject` は `repositoryId`、`generation`、`issueId`、`sourceSha256`、`rfcVersion` です。`blockers` がある案は差戻しまたは見送りを選べます。

- 設計案の `evidence` は `responsibilities`、`inputsOutputs`、`failureRecovery`、`acceptance`、`trustBoundary` です。
- 実装計画には承認済み設計の `contractVersion`、Phase 設定ファイルの `phaseGrantSha256`、依存順に並べた `work`（各 WP の `id` と任意の `dependsOn`）が必要です。`evidence` は `day0`、`stagedVerification`、`finalVerification`、`requiredAuthority` です。

版はファイルのバイト列の SHA-256 です。設計案の差し替えは旧版とその実装計画への判断依頼を失効させます。元の準備ファイルは所管者の監査用に版ごとに保全してください。判断記録はリモートプロジェクト台帳に残ります。通知を有効にした場合、設定済みの宛先に現行の判断依頼を通知します。

着手の許可に変更がある場合は、Controller が開始する前に保留します。開始記録がまだ存在せず、承認版と現行の許可が揃ったら、所管者が改めて着手を記録できます。開始済みの記録は再起動後も照合されます。

## 承認済みの条件を変更するとき

契約・判定基準、実行権限、検証器や CI、承認履歴・証拠の効力に影響する変更は、既存 Gate の判断資料に記録します。候補は隔離した領域で作り、正式な判定に使う検証器・入力・鍵・原証拠を候補から書き換えられない領域に置きます。独立検証では担当、検証器の版、検査条件、候補 SHA と結果を結び付けます。

正式適用の直前に、現行の契約・権限・検査窓と候補の差分を照合します。維持できる承認、再承認・再検証が必要な項目、依存工程の停止・再開条件を記録します。元の判断と初回・失敗・再実行の証拠は保存し、訂正や失効は元の記録に結び付けます。候補自身の基準だけで得た判定やセルフレビューは準備資料として扱い、正式適用には権限者の判断と承認済みの検証経路を使います。[RDAD v0.4 正式仕様 §11.2・§11.5](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2#file-rdad-v0-4-md)
