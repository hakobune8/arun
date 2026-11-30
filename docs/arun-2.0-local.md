# ローカルの RDAD Phase と Web 承認

この開発版では、オーナーが設置した実行計画を単一の ARUN サーバーが読み込みます。計画を認可した後は、依存条件・操作権限・予算が揃った WP を順に進めます。

## Beta の案件一覧を使う

運用担当者は各案件のローカル repo、専用の保存ディレクトリ（0700）、認可した Phase の構成ファイルを用意します。次のカタログ例では、GitHub ログイン名 `owner` の利用者が2件を登録できます。パスは設置先の絶対パスに置き換えてください。カタログと構成ファイルは運用担当者が管理し、登録情報を置く `directory` は他の用途と共有しない既存ディレクトリ（0700）にします。各案件で repo・状態・ワーカーや検証入力の保存先を分けます。

```json
{
  "directory": "/srv/arun/registry",
  "registrars": ["owner"],
  "projects": [
    {"id": "arun", "name": "ARUN", "config": "/srv/arun/grants/arun.json"},
    {"id": "sample", "name": "検証用プロジェクト", "config": "/srv/arun/grants/sample.json"}
  ]
}
```

既存の Web ログイン、`ARUN_AUTH_REQUIRED=true`、セッション署名用の `ARUN_SESSION_SECRET` を設定し、案件カタログを指定して起動します。`ARUN_RDAD_CONFIG` は単一案件用のため、カタログを使う環境では未設定にします。

```sh
ARUN_RDAD_PROJECTS=/srv/arun/catalog.json arun serve --port 8080
```

サインイン後、登録担当者が一覧で候補を選んで登録します。各案件のオーナーが詳細から Phase を開始できます。登録済みの対応は再起動後も保持されます。カタログの候補や登録担当者を変更した場合はサーバーを再起動します。案件内の閲覧・判断の委譲と失効は、現在の構成で照合されます。

一覧の進捗は本人が閲覧できる WP から数えます。「自分の判断待ち」から依頼を開き、案件名・WP・候補と検証結果を確認して回答します。複数案件の Beta 画面では、承認理由は任意です。差戻し・却下には理由を記入してください。「成果物の内容を読む」で、検証した候補に含まれる UTF-8 テキスト（64 KiB まで）の全文を確認できます。操作を自動化する場合、認証セッションを使い、候補 ID を `POST /api/rdad/projects` に `{"id":"arun"}` として送ります。登録後は `/api/rdad/projects/arun` の下で、開始には `POST start`、状態の取得には `GET state`、判断には `POST decide` を使います。開始の再送には最初と同じ `key` を使います。

### 停止した案件をオーナーが再開する

停止した案件のカードか WP の詳細を開き、「AIエージェントに再開を依頼」を選びます。ARUN が依頼を保存すると受付済みになり、登録した復旧エージェントの署名付き受領が届くと受領済みになります。「依頼の記録」で依頼した人・エージェント・受付時刻・受領時刻を確認できます。登録済みのエージェントから2分間受領が届かない場合は、稼働を確認する案内が表示されます。環境復旧後、元の実行または新たに許可された実行から候補が返り、ARUN が対象を照合すると再開済みになります。変更案が返った場合は、同じオーナーが内容と理由を確認し、採用する場合に改訂計画を別途承認します。未送達の場合は画面の理由に従ってエージェントの登録または稼働を確認します。同じ停止への再送は同じ依頼 ID を使います。

運用担当者は案件の構成の最上位に `"recoveryAgent":{"id":"recovery-worker","publicKey":"<Ed25519 公開鍵の小文字16進64桁>"}` を指定します。エージェントは自分の秘密鍵を保管し、案件の状態ディレクトリ直下の `recovery-exchange` で受け渡します。ARUN が作る子ディレクトリは 0700 です。別プロセスに渡す範囲は `requests` の読取りと `receipts`・`results` への応答の発行です。受渡し領域だけをプロセスにマウントし、計画・Phase 状態・元の実行ワーカーはオーナー管理下に置きます。

| ファイル | エージェントの処理 |
|---|---|
| `requests/<依頼ID>.json` | 案件・計画・WP・停止・依頼者・宛先を確認し、公開されたファイルのバイト列から SHA-256 を計算します。 |
| `receipts/<依頼ID>.json` | 受領時に `kind` = `received` の署名付き記録を発行します。 |
| `results/<依頼ID>.json` | 調査後に `kind` = `result`、`outcome` = `recheck` または `proposal`、`detail` = 根拠を含む説明（1〜4096 バイト）を発行します。再照合と実行可否の判定は ARUN が行います。 |

応答 JSON は `{"message":{…},"signature":"<署名の16進表現>"}` です。署名の対象は Go の `encoding/json.Marshal` で `kind`、`requestDigest`、`agent`、`at`、結果の場合は続いて `outcome`、`detail` の順に直列化した message です。`requestDigest` は依頼の SHA-256 の小文字16進、`at` は UTC の RFC 3339 時刻です。同じディレクトリに一時ファイル（0600）を作り、書込みを同期してから最終名に一度だけ発行します。サーバー再起動後も同じファイルと依頼 ID から照合します。[受渡しの形式と検証](../internal/server/rdad_recovery_agent.go)・[停止と結果の照合](../internal/rdad/recovery_request.go)

## 単一案件の起動と作業の確認

既存の Web ログインを設定し、`ARUN_AUTH_REQUIRED=true` とセッション署名用の `ARUN_SESSION_SECRET` を指定します。次の例で `ARUN_RDAD_CONFIG` に渡すのはオーナー管理の JSON の絶対パスです。サーバーはこの構成でループバックに待ち受けます。

```sh
ARUN_RDAD_CONFIG=/absolute/private/phase.json arun serve --port 8080
```

設定の `repository` は作業元のローカル repo、`directory` は専用の既存ディレクトリ（0700）です。設定ファイル、repo と保存領域は分けます。`plan` には Goal・Phase・版・オーナーのログイン名・期限・許可操作・予算・WP 一覧を指定します。WP の契約は対象 OS と、検証すべき各成果物のパス・SHA-256 を持ちます。型と JSON フィールド名は [計画](../internal/rdad/model.go) と [検証契約](../internal/rdad/verify/verify.go) を参照してください。

オーナーの認証済み API セッションから、一意の `key` を指定して `POST /api/rdad/start` を送ると、承認済み Phase が開始します。同じ開始要求には同じキーを使います。オーナーが事前に開始を許可した Phase は、構成の最上位に任意の `startKey` を指定すると初回のサーバー起動で開始します。再起動時は既存 Phase を照合します。候補の受入には別途、認証済みの判断者が必要です。隔離できない worker、期限切れ、予算不足では Web の状態に停止理由が表示されます。

Pilot の登録ワーカーを使う環境では、オーナーが Native・Codex の作業場所、独立検証担当、ワーカーの状態を調べるツールをサーバー構成に指定します。Phase の状態と証拠は専用ディレクトリに保存します。レビュー用に構築する環境と、対象 OS での実機検証に必要な構成は別々に記載しています。[サーバー構成](../internal/server/rdad_config.go)・[2.0 の検証手順](arun-2.0-validation.md)

## 人が判断するタイミング

案件の詳細を開くと、予定されている判断と残りの権限を確認できます。`humanGate: true` の WP は検証合格後に人の判断を待ちます。`false` の WP は検証済みの証拠を確認して後続に進みます。省略時の既定は終端 WP です。計画の `decide` 権限と、有効なオーナー権限または WP を指定した委譲が判断に必要です。

判断欄に表示された契約版、候補 commit、成果物 digest、manifest、条件別結果を確かめ、承認・差戻し・却下を選びます。単一案件の Pilot 構成ではいずれの判断にも理由が必要です。別のタブで候補が入れ替わったときは、古い画面からの回答は競合として記録されます。「更新」で新しい対象を開いてください。以前に受け入れた候補への判断は履歴から確認できます。

`revise` を許可した計画では次の承認済み編集を新候補として提出できます。`reverify` は同じ commit を再検証します。独立ビルドの成果物も判断対象とする場合は、オーナーが `outputsDirectory` に保護された発行元を指定します。検証器は commit と契約 digest に紐付いた発行記録および各 blob のバイト列を照合し、受入対象の一部として保管します。

## 実行の停止と再開

`cancel` と `reassign` は WP、対象の execution ID と世代、操作キー、理由を指定します。停止や再起動で使用量が不明になったときは予約を保持し、Native の永続 handle と候補 commit を照合して精算します。承認済みの試行で `meter: "files"` を指定した場合は、候補と親 commit の実ファイル差分数を使います。反復上限に達した WP の `resume` には理由と有効な権限が必要です。公開先を許可した WP では、専用のローカル bare remote の対象 ref を読み直し、結果と世代を確認できます。

## 開始後に候補を提出する

承認済み revision に `proposalPaths` を指定すると、その WP は `proposalDirectory` への提出を待ちます。Builder は `<WP>-r<版番号>.json` に Goal・Phase・計画版・WP・版番号・基点 commit と編集内容をまとめ、同じディレクトリ内で一時ファイルから rename して提出します。Controller はパスと内容を検査して専用領域に固定し、その digest を attempt に記録します。独立検証で不合格になった場合と人が差し戻した場合は、次の revision と操作が許可済みなら次の提出を待ちます。入力待ちでは新たな予算を予約せず、反復上限に達した場合は次の提出が届いても再開しません。[提出形式](../internal/rdad/proposal.go)

動作試験を条件にするときは、契約に試験プログラムの `verifierSHA256` を固定します。独立した発行元が同じ候補で試験を実行し、条件 ID、候補 commit、契約・試験の digest、対象 OS、終了コード、実行時刻を含む報告を `outputsDirectory` から渡します。報告の到着後、Controller が再照合します。Builder、発行元、Controller の保存先には各役割のアクセス制限を設定してください。[検証形式](../internal/rdad/verify/verify.go)
