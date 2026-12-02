# RFC 準備のモデル運用

新規プロジェクトの起点 Issue が保存された後、Controller は有効なリポジトリ権限と RFC 準備予算を確認し、許可された LiteLLM の Responses API に下書きを依頼する。結果が届くと Web で RFC の判断待ちになる。RFC 案には起点 Issue の内容から得た Goal、対象範囲、受入条件、未確定事項を含む。

## 設置

運用担当者はオーナーと、対象クラスタ・プロジェクト・登録世代・送信範囲・許可モデル・期限・予算・料金表・明細取得先を確定する。準備専用の保護ディレクトリはコントロールプレーンが使用する永続領域に置く。ディレクトリは 0700、保護ファイルは 0600 にし、候補コードやワーカーには渡さない。

- [モデル事前確認の設置手順](arun-2.0-model-preflight.md#承認と初期設置) を使って、`model-preflight-grant.json`、上流の制限と照合方法を記録した `model-preflight-controls.evidence`、初回の `model-preflight-ledger.json` を準備する。
- grant の `workPackage` は `RFC`、`environment` は検証では `rancher-desktop`、運用では `operations`、`provider` は `stapis-k3s`。endpoint は運用者が承認した HTTPS の `/v1/responses`。既存の `goal` は試験の予算記録に対応させ、同じ予算用に複数の台帳を作らない。設定値の上限は計画と承認記録に従う。
- grant に `"rfc":{"projectId":"github-123","generation":1}` を追加し、`owner` に所管者の GitHub ログインを指定する。世代はカタログの登録記録に合わせる。送信する取得済みの Issue 版を限定するときは `rfc.sourceSHA256` にその digest を指定する。省略した場合は、承認されたプロジェクト世代で最初に予約した起点のスナップショットに台帳を固定する。Controller が実行 ID を作るので `executions` は省略する。
- chart で指定した既存 Secret のキー `token` を使う場合、`keyFile` は `/var/run/arun/rfc-model/token`。トークンと上流の実効的な入力・出力・時間・料金・試行数の上限は対象環境と承認内容に合わせる。RFC には入力バイト長による追加の事前拒否もある。
- [chart のカタログ手順](../charts/arun-2.0/README.md#rfc-準備の実行環境) に沿って、同じモデル予算ディレクトリを対象のリポジトリに設定する。起点 Issue の取得権限と RFC 実行権限を揃える。

## 結果と費用の確認

Controller は送信に先立って実行 ID と費用の上限を保存する。正常な応答から確認できた RFC 案は判断待ちに進み、実費は独立明細で照合できるまで予約を続ける。既存の実行を読み返しても同じモデル呼出は再送しない。結果不明や回復点以降の実行がある場合は、元の実行と上流の記録を先に照合する。

```sh
arun model-rfc-accounting --directory "$RFC_MODEL_DIRECTORY" --execution "$ARUN_EXECUTION_ID"
arun model-rfc-accounting --directory "$RFC_MODEL_DIRECTORY" --execution "$ARUN_EXECUTION_ID" \
  --billing-record bill.json
```

費用照合には、保護ディレクトリ内の承認済みの正規化記録を使う。操作の自身はモデルを呼び出さない。認可時点と契約が変わった場合は新規処理を保留する。RFC の結果を確認できない状態では、元の実行 ID、予約、同じ起点 Issue を保全する。
