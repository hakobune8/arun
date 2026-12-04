# WP-01 証拠の保存・読戻し・証拠単位の復元

基点 6acd5cba5c4e9c2f9e814ec3dc7f5104b06609b9、RFC v0.4、PD v0.2（C1・C7）、IP v0.2（AC-01・02・07）。[着手判断](https://github.com/hakobune8/arun/issues/474#issuecomment-7397105754)。3役は YOSHIKEI0811。実装、候補に固定した検証、V-F の運用実証を分ける。

## 単一 writer の契約

Controller は既存の phase.json を人の判断と監査の正本として使う。PostgreSQL は保存意図と登録済み証拠参照の正本。オブジェクトの有無から人の承認を生成しない。全面的な状態移行は WP-06 の範囲。

保存単位は既存の Ed25519 署名付き独立検証 receipt 一件。これには検証 manifest、各条件と出力、および原本バイトが含まれる。案件・登録世代・Phase／WP・実行・試行で保存意図を特定し、候補・契約・署名者・内容を固定する。新規アーカイブ登録では実行 ID の導出にも案件 ID と登録世代を含めるため、計画・候補が同一の2案件でも検証器の署名対象が異なる。既存 2.0 登録は従来の ID 導出を使う。証拠単位の内部で条件 ID と出力パスを使い、同種・同じ内容の成果物も論理的に区別する。

1. 署名と契約を検証し、PostgreSQL に保存意図と保持期限を一意に確定する。
2. 意図から導いたキーに条件付きで作成し、版を指定して保存先から原本を読み戻す。長さ・SHA-256・Compliance 保持・署名を照合する。
3. PostgreSQL で正式参照を確定する。それ以前に停止したら、同じ操作の再開時に意図と版を照合する。入力不一致、版の競合、欠損・破損は当該案件を保留する。
4. 証拠登録後に既存の Controller が結果を記録する。人の判断時には同じ manifest、現行の権限、証拠を再照合して phase.json を原子的に更新する。登録済みで判断が未確定なら人の判断を待つ。
5. 復元は試行の履歴と判断対象に照合し、別の保護領域へ同じ原証拠を条件付きで書く。原本・復元版の実効COMPLIANCE満了時刻が台帳上の期限と一致し、復元版を読み戻せた場合に限って参照を切り替える。期限の不一致や確認不能時は切り替えない。元の版と履歴を保持する。

## V-00

製品ツリーは v2.0.0（ac4e56d）と main（4c17ba9）で同一。6acd5cb は計画文書4件のみ追加。検証環境は darwin/arm64、Go 1.25.6、Node 24.2.0、Helm 4.2.4、Playwright の Chromium 149.0.7827.55。入力は基点の Go テスト、worker と chart Fixture、Web smoke と RDAD ナビゲーションの合成データ。実サービス資格を使用しない。

Go build・vet は成功。サーバー試験1件は環境から継承した GIT_CONFIG_KEY_0 により初回失敗。COUNT だけを除いた再実行も同じ結果。テスト子プロセスの GIT_CONFIG_* を除き、go test -count=1 ./internal/rdad/... ./internal/server が成功した。worker Fixture 4件、chart のオフライン検査、Web lint・build、localhost での smoke と RDAD 操作試験が成功した。ブラウザー初回は sandbox の待受制限で起動できず、localhost を許可して再実行。既存 chart の検査対象は 2.0.0-rc.11。正式版は軽量 Git タグで、chart/image 配布署名と digest の実物照合は未実施。運用資産に依存する照合は許可された窓へ引き継ぐ。基点ログは作業ツリー横の arun-wp01-evidence/v00-*.log に保存。

正式版の受入記録から固定した配布物は Helm SHA-256 `8a4ffbd60cfd5f7dcfc5c939ddc942b827c67c9176554193a71fab6743f4519f`、OCI index `sha256:810e2221c78fb68ae5ece61c1b6f1ae0d68ff16a6b78d248957972589eaaac46`。[2.0.0 の受入](https://github.com/hakobune8/arun/issues/463#issuecomment-7367877465)・[公開時の照合](https://github.com/hakobune8/arun/issues/458#issuecomment-7368221315)。

## 設定と入出力

新しい登録の保護されたプロジェクト設定に `evidenceArchive` を指定する。資格は含めない。必須項目は TLS の `endpoint`（ホスト名と任意のポート）、`region`、別々の `bucket`・`restoreBucket`、復元・削除を担当するログイン名 `operator`、登録世代 `generation`、`retentionDays`。リモート案件は `repositoryId` も指定する。静的登録は第1世代。登録時に構成を固定し、署名者を固定した Linux 独立検証と組み合わせる。従来のアーカイブ設定を持たない登録は既存経路を使う。既存登録の移行は WP-06 で扱う。

Controller のみにマウントする保護ファイルを `ARUN_EVIDENCE_CREDENTIALS_FILE` から参照する。JSON の項目は `DatabaseURL`（PostgreSQL の証明書検証付き TLS、sslmode=verify-full）、`AccessKey`、`SecretKey`、任意の `SessionToken`。候補、worker、検証器、ブラウザーにはファイルをマウントしない。DB 所有者が [schema.sql](../internal/rdad/evidence/schema.sql) を用意し、Controller に intent の INSERT、行の SELECT、source/current 版・removal の列 UPDATE を与える。S3 の2バケットに Versioning と Object Lock Compliance を設定する。論理名前空間 evidence/v1 の版一覧、条件付き PUT、版指定 GET、保持と Legal Hold の読取に限定し、削除は旧領域の対象版に限定する。実構成への適用は対象別許可後。

Web の検証履歴は条件 ID・出力パスでアーカイブ済み本文を読み戻し、署名付き原証拠をダウンロードできる。操作は登録済みプロジェクトの既存 API の下にある。

| 操作 | 入力と結果 |
| --- | --- |
| GET evidence | wp と manifest（公開用の検証 digest）を案件・試行・現行権限に照合する。登録したオブジェクト版、署名者、保持期限、検証結果・判断履歴を返す。kind と member で個別本文、download=1 で署名済みの原証拠を取得する。 |
| POST evidence/restore | 同じ wp と manifest。設定済みの運用者が元版を別バケットへ復元し、署名・ハッシュ・判断履歴を照合してから参照を切り替える。元・先の版を返す。同じ操作の再送で登録を増やさない。 |
| POST evidence/delete | 同じ wp と manifest、明示的な旧版 version。運用者の現行権限、参照切替済み、保持期限、旧版の保全指定と復元先の原本を照合する。旧版の削除意図を記録してから旧版のみを削除し、対応表を残す。現用版や保全中の版は削除を拒否する。 |

## V-01 のローカル検査と引継ぎ

- `TestRDADArchiveNativeGateAndRestore` は2案件で初回失敗・再実行合格、Web の判断前と履歴からの本文取得、権限失効、欠損時の承認拒否、キャッシュを退避した状態での判断と復元・原署名の照合を行う。darwin では実 Native と別プロセスの合成署名 Fixture、Linux では独立検証 worker の ServeJob を使う。Linux サービスの運用受入は別窓。
- `TestRDADArchiveRestartIsolationAndRestore` は応答喪失後に新しい Archive インスタンスで PUT・DB 確定の各段階を再開し、同一要求、競合、同内容の別条件、登録世代、版差替え、ハッシュ、保持、署名者・契約の変更を検査する。台帳と保管は Fixture。
- `TestS3ConditionalWriteVersionRetentionAndLegalHold` は製品と同じ S3 SDK の HTTP 要求・応答をプロセス内で検査する。DB の DDL と実装の SQL はローカルの PostgreSQL 17.5 WASM でも検査した。実 S3／PostgreSQL 17 との接続、TLS・配備資格、Linux での一貫した実経路の合否は V-01 の対象別許可後に確定する。運用実証・初見評価は V-F。

対象別許可後に Linux で使う実接続入口は `go test -tags arun_evidence_integration -run '^TestWP01ApprovedServices$' -count=1 -v ./internal/server`。ARUN_WP01_SERVICE_FIXTURE が指す保護設定で試験専用 Phase 名、2つの試験バケット・保持期限を含む Archive、候補から独立した検証器の公開鍵・transport を含む Verifier を指定する。試験用の静的2案件（第1世代、運用主体 owner）を使う。DB スキーマと署名者、アクセス範囲、保持・削除期限を運用者が先に確定する。通常のテストではこの経路をビルドしない。
