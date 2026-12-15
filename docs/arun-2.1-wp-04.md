# ARUN 2.1 WP-04　Gitea 初回導入から Web 判断まで

[Phase Tracking #474](https://github.com/hakobune8/arun/issues/474) ｜ [RFC v0.4](arun-2.1-rfc.md) R4・R8 ｜ [PD v0.2](arun-2.1-pd.md) C6・C8 ｜ [IP v0.2](arun-2.1-ip-v0.2.md) V-04

2026-12-15 JST、[WP-03 統合](https://github.com/hakobune8/arun/issues/474#issuecomment-7613312657) の `2bb027d98527207eb479842854e257858af96396` を基点に、合成入力と模擬接続による実装・検証と Draft PR までを承認。上位の契約・受入条件は維持する。実 Gitea での V-04、独立検証と正式受入は未実施。

## 接続設定

[プロジェクト台帳](../internal/server/rdad_projects.go)の設定ファイル（`ARUN_RDAD_PROJECTS`）に追加するフィールドの例。値は合成データ。既存の directory、registrars、projects および必要な RFC 準備・計画の設定と組み合わせる。例は接続境界の抜粋で、このまま起動するための設定一式ではない。

```json
{
  "gitHost": {"version": 1, "provider": "gitea", "baseUrl": "https://git.example.test/team"},
  "giteaUsers": {"owner": 44, "reader": 45},
  "remoteRepositories": [
    {"repositoryId": 10, "actors": ["owner"], "allowCreate": true,
     "gitea": {"fullName": "org/r10", "botId": 88}},
    {"repositoryId": 20, "actors": ["owner"], "allowCreate": false,
     "gitea": {"fullName": "org/r20"}}
  ]
}
```

- **起動**　[ホストの固定](../internal/server/git_host.go)は単一 writer 取得後、復旧・受付前。新規 Gitea は空の台帳を使う。正規化した HTTPS 接続先と明示サブパスを provider とともに `.git-host-v1` に保存する。不一致・破損時は停止する。元の設定と台帳を照合し、同じ接続先で再起動する。既存 GitHub 台帳では gitHost 省略時も元の GitHub を採用し、ID・履歴・App・通知を維持する。同時接続、既存ホスト移行、Gitea 通知・PR・CI は対象外。
- **本人確認**　運用者が機密クライアントの `GITEA_OAUTH_CLIENT_ID`、`GITEA_OAUTH_CLIENT_SECRET`、固定 HTTPS の `GITEA_OAUTH_CALLBACK_URL`（末尾 `/auth/callback`）、`ARUN_SESSION_SECRET` を Controller にだけ供給する。外部 Host を維持する。サブパスは Gitea 側の設定。Authorization Code、PKCE S256、署名済み Cookie とサーバー側の一回限りの state、introspection を使用。`read:user read:repository read:issue` の3権限を照合し、未知・不足・過大・失効は拒否する。資格の値を設定例・画面・通常ログに置かない。
- **識別と権限**　giteaUsers は小文字ログインと安定 ID の対応。所管・委任・資料運用に使う本人を登録する。プロジェクト ID は `gitea-<接続先 SHA-256 の先頭32桁>-<repo ID>`。登録世代・登録者 ID と照合し、既存の GitHub 用 JSON フィールド githubId には当該接続先の利用者 ID を格納する。Gitea の実行対象は PlanningOnly のフェーズ。ARUN の役割と対象の現行権限を両方確認する。本人の OAuth セッションはプロセス内で利用者ごとに1件。再ログインで以前のセッションは無効になり、再起動後は再認証が必要。資料運用者の再認可が必要な処理では運用者のセッションも必要。独立プロセスからのモデル提案はセッションを参照できなければ拒否する。共有状態は WP-06 の対象。
- **起票**　運用者は書込みを許可した repo ごとに非管理の専用主体と `GITEA_ISSUE_TOKEN_<repo ID>` を用意する。botId はその主体の ID。資格は指定先だけで有効であること。直接限定できない場合、C6 の既存プロキシを設定先の前段に置き、上流資格をプロキシ内に限定する。ARUN の許可リストと資格自体の限定は別に検証する。公開 repo を含む指定外利用を拒否できることを実証するまで実起票しない。

## 操作・復旧

1. [サインイン](../internal/server/gitea_auth.go)後、Controller が利用者、repo ID・名称、Issue 利用可否を確認する。権限を失った内容は閉じ、再認証後の判断は人の確認から再開する。
2. [既存指定](../internal/server/gitea_issues.go)は番号または同じ接続先・repo の URL を使う。PR・別 repo は拒否。取得時の内容・出典・更新時刻・ハッシュ、選択済みの資料・モデル版を既存の受付に渡す。
3. [新規起票](../internal/server/rdad_issue_inputs.go)は送信前に台帳へ操作 ID、入力ダイジェスト、本人・起票者 ID、本文ハッシュと照合印を記録する。応答不明なら再起動後も同じ操作で照合する。全状態の一覧をページごとに読み、照合印・主体・repo・内容が一致する一意の結果だけ採用する。0件・複数・編集・失効・走査未完（30秒または1000ページ上限を含む）は保留。運用者が元の操作と外部結果を照合する。未起票の確証なしに別 ID で再送しない。
4. 両経路の RFC 判断、Contract／Plan Gate、実行許可と成果物判断には共通の対象版・権限・証拠検査を適用する。登録や起票は後続 Gate の通過を許可しない。

## ローカル検査と残件

[合成 TLS 試験](../internal/server/gitea_test.go)は通常の Controller とループバックの模擬 OAuth／Issue API を結合する。RFC 生成・ストレージ・証拠台帳は Fixture。署名は試験鍵と別プロセスを使い、macOS では Linux 検証メタデータを合成する。ブラウザー試験の API 応答も合成。いずれも実サービスの成立・正式な独立検証を証明しない。

| 条件 | 観測点 |
| --- | --- |
| AC-12 | 旧 GitHub 台帳の維持、ホスト変更拒否、同番号の2 repo、既存／起票両方の RFC 判断、Contract・Plan・開始と署名付き成果物の Web 判断。失効時の拒否。応答喪失・再起動・曖昧な照合後も POST 1件。 |
| AC-13 | state 再利用・過大権限・失効・本人不一致・取消・失敗、直リンク復帰、読込み・権限喪失と再認証、狭幅のナビ・操作。GitHub／Gitea の表示を合成画面で確認。 |
| 回帰 | V-02・03 の受入記録を参照。両受付・登録・通知・現行権限・既存判断を Go テストで、画面を Web smoke と RDAD 操作試験で確認。 |

```sh
go test -count=1 -race ./internal/server -run '^Test(GitHost|Gitea|FinalIssue|InitialPlanning|RemoteRFCRegistration|WP02OrdinaryController)'
go build ./... && go vet ./... && go test -count=1 ./...
(cd web && npm ci && npm run lint && npm run build && npm run smoke && node scripts/rdad-pilot-e2e.mjs)
```

**V-04 への引継ぎ**　IP §5 に沿って保守対象の Gitea 28 系パッチ・digest、隔離環境、対象2 repo・同番号 Issue、主体、callback、回数・期限、限定資格、保管・失効・撤去を確定する。実効 scope、指定外の公開 repo での資格拒否、両受付と本人判断、応答喪失・再送・再起動、失効を別ケースで検証する。候補 SHA、初回・失敗・再実行、実画面と操作記録、独立検証の根拠を #474 に結ぶ。最小権限が成立しない場合は C6 を保留し Contract Gate に戻す。
