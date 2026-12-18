# ARUN 2.1 共有モードと最終検証の手順案

[承認契約](arun-2.1-pd.md#3-変更する契約) ／ [検査窓](arun-2.1-ip-v0.2.md) ／ [WP-06](arun-2.1-wp-06.md) ／ [2.1 検証用 chart](../charts/arun-2.1/values.yaml)

WP-07 のローカル候補。以下の図はこの版の設計を示す。実環境の設定値、署名、実測と本人操作は V-F で同一候補に結び付ける。2.0 の起動と chart は維持する。

## 構成と信頼境界

```mermaid
flowchart LR
  Browser[本人の Web] -->|HTTPS| Web[Web Service]
  Web --> A[担当 Pod]
  Web --> B[待機 Pod]
  B -->|固定先・相互 TLS 9443| A
  A -->|世代・判断・予約・送信権| PG[(PostgreSQL 17)]
  B -->|対象照合・期限後の取得| PG
  A --> Git[GitHub または Gitea]
  A --> Index[Qdrant]
  A --> Model[LiteLLM]
  A --> S3[(S3 原本と証拠)]
  A -->|実行許可| Native[Linux Native]
  Native -->|候補と実行結果| Verify[独立検証器]
  Verify -->|署名付き結果| A
  Operator[運用者] -->|保護コピー・独立記録| Restore[隔離復元先]
```

a と b の役割は交代する。両方の公開入口は HTTPS 8443。待機側は固定の相手に要求 ID と Cookie を保持して転送し、担当側が本人と対象を再認可する。内部 Service は公開しない。制御 DB・検証鍵・承認・原証拠を候補や worker へ渡さない。Native の許可は [C4 の Linux 境界](arun-2.1-wp-05.md) で判定し、未確認の旧実行は再割当しない。

## データフロー

```mermaid
sequenceDiagram
  participant U as 本人
  participant C as 現担当
  participant D as 共有台帳
  participant H as Git ホスト・モデル
  participant V as 独立検証・証拠保管
  U->>C: 操作 ID、起点、資料とプリセット
  C->>D: 登録世代と権限を確認し受付
  C->>C: 検索、埋め込み、原本取得、送信を個別認可
  C->>D: 入力と予算を固定し送信権を消費
  C->>H: 許可された送信
  alt 結果確定
    H-->>C: 起票結果または生成結果
    C->>D: 結果と精算を記録
    C->>V: 許可済み実行の候補と検査契約
    V-->>C: 版指定証拠と署名
    U->>C: 証拠を読み判断
    C->>D: 現世代で判断と監査を確定
  else 応答不明
    C->>D: 未精算と予約を維持
    C-->>U: 照合待ち、同じ ID で確認
  end
```

## 運用者が用意するもの

合成値の例。値ファイルに資格を置かない。

```yaml
image: registry.invalid/arun@sha256:1111111111111111111111111111111111111111111111111111111111111111
migrationDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
gitHost: github
publicOrigin: https://web.invalid
authSecret: web-auth
claimA: local-a
claimB: local-b
```

1. 対象 SHA と署名済みイメージ・chart の digest、隔離先、担当、操作範囲、費用、期限を確定する。2 Pod は同じ版・同じ承認設定で起動し、旧版との混在を避ける。各 PVC は別の Bound RWO / RWOP。元の 2.0 PVC は使わない。UID 100、GID 101 で専用の data、読取専用の config/catalog.json と control/ を事前配置。data は作業用。両 Pod のカタログ、許可、計画と worker の隔離設定を揃える。
2. control/ に web.crt、web.key、ca.crt、各 Pod の peer.crt、peer.key、database.url、DB 用 CA、証拠用 evidence.json、GitHub では app.pem を置く。鍵と URL は本人のみ読取可能な通常ファイル。秘密値はログ・画像に出さない。DB URL は postgresql スキーム、専用ユーザー・ホスト・DB と sslmode=verify-full、sslrootcert の絶対パス、connect_timeout=5 を指定。スキーマ探索先は運用者側で固定。各 peer 証明書は自身の「リリース名-a または -b.名前空間.svc」に一致する SAN、サーバー・クライアント両用途を持たせる。9443 は相手 Pod だけに制限。
3. authSecret は共通の ARUN_SESSION_SECRET、選択した GITHUB または GITEA の OAuth クライアント ID・secret、GitHub では GITHUB_APP_ID を参照する。callback は公開 origin の /auth/callback。Gitea は [WP-04](arun-2.1-wp-04.md) の正規化済み接続先・主体 ID を照合。G704 2件の前提である台帳権限、DNS・TLS、通信先制限、前段・上流資格の隔離を実証するまで giteaIssueSecrets は空のままにする。承認後も repo ID ごとの Secret の token キーだけを参照する。
4. 運用者が [専用の空台帳](../internal/rdad/shared.sql) を作成。Controller は対象行の参照・更新だけを使う。以下の初期化と復元は運用側の [Writer API](../internal/rdad/shared_migration.go) で行う。Web からの自動初期化・有効化は行わない。運用側の実データ抽出、署名、独立照合元の接続は最終窓の準備事項。
5. 2.0 更新は writer と外部送信を止めて合成2案件の保護コピーを1回取得。Stage で署名、世代、起点、計画、判断・監査、証拠版、未精算を照合。同一 ID の入力変更は拒否。新規 Gitea は別の空領域で StageGitea を使い、例 `{"Kind":"arun-gitea-new-v1","ID":"fresh","Origin":"https://git.invalid/team","Slots":1}` の順序・空白なしの JSON バイトを Ed25519 で署名。Origin はカタログと一致させる。登録だけでモデル予算・実行権を付与しない。
6. 運用者が外部で照合した SHA-256 で Activate し、同じ値を migrationDigest に固定。明示的な `serve --shared-control --port 8443` で起動。起動前照合と選出後照合で有効化・接続先・digest を確認する。DB 時刻で15秒リース、5秒ごとに更新または取得を試行。異常時は受付を止め、DB を修復して照合する。Gitea の交代後は本人が再認証する。

## 障害時の確認と再開

| 担当と確認先 | 停止・再開条件 |
| --- | --- |
| Git 管理者・OAuth と起票先 | 失効時は取得と送信を止め、同一 repo・主体・操作 ID・照合印を確認。不明なら二重起票せず保留。 |
| 保管担当・S3 の版と証拠台帳 | 取得失敗、版・署名・ハッシュ不一致で Gate を閉じる。別領域で原本と履歴を復元して再検証。 |
| 資料担当・Qdrant | 古い索引から原本や送信を許可しない。版固定の原本から再構築し、失効した主体の取得0件を確認。 |
| モデル担当・LiteLLM | 設定版、上限、予約、利用記録を照合。不明実費は unknown とし予約保持。旧送信停止と副作用なしを確認し、再認可するまで再送しない。 |
| DB 運用者・共有台帳 | 旧世代と DB 断で確定停止。2.1 の DB とオブジェクト参照を同じ窓で別領域へ復元し、復元点後の独立記録で RestoreCheck。欠けた案件を保留し、登録自体の欠損や記録なしは全体を止める。復元物から照合元を作らない。外部書込み後は 2.0 コピーで直接再開しない。 |

## 再現と最終判定

```sh
go test -race -count=1 -run '^(TestWP07|TestShared|TestRDADShared|TestRDADWebTLS)' ./internal/server ./internal/rdad
ruby scripts/test-control-chart.rb
ruby scripts/test-final-chart.rb
go test -count=1 ./...
go vet ./...
go build ./...
(cd web && npm ci && npm run lint && npm run build && npm run smoke && node scripts/rdad-pilot-e2e.mjs)
```

接続設定なしの TestSharedPostgres17 は skip。模擬 SQL の選出、合成署名、ループバック相互 TLS、Helm レンダリング、Web Fixture は実配備の証明に使わない。Web ビルドは生成先を置換するため専用展開で行う。

| 最終判定の入口 | 対応と残る検査 |
| --- | --- |
| GitHub 更新・復元 | AC-01〜04・06〜10。署名済み 2.0.0、既存指定と起票、資料・モデル、Linux Native、初回失敗と再実行の証拠復元、本人判断。候補からの基準・署名・承認履歴の無断変更0件。 |
| Gitea 新規 | AC-12・13。両起点と本人判断、取消・失効・再認証、応答喪失後の起票1件。 |
| 引継ぎ | AC-06・11。健全な DB と待機 Pod で担当停止から影響のない受付・割当再開まで60秒以内を代表条件1回。旧担当復帰・同時更新・DB 断も別試行。確定記録欠損、旧世代更新、割当・予約・起票・課金重複は各0。 |
| モバイル・運用 | AC-05・07・13・14。初見2名で案件と順序を入れ替え、1440・約390・320 CSS px と実機を検査。2.0 比較可能状態と新規状態を分け、条件、版、幅、端末、原画像、読み上げ・操作記録を紐付ける。運用者が図から実際の失効・復旧を再現。 |
| V-08 | E-01 単一 Linux の1/2/4/8案件と枠数、待ち・p95・資源・単一行負荷、E-02 モデル・価格と実費、E-03 読取専用の分析と重複排除、E-04 認可・検索の同一入力比較。欠測と影響を記録。 |

最終候補 SHA・署名・digest、環境、入力版を固定し、初回、修正と再実行、未実施、証拠の再利用可否と根拠、残件と担当を条件ごとに記録。候補作成から分離した経路で判定し、最終受入をオーナーへ求める。公開と運用適用は個別に判断する。

## 共有台帳の運用入口と再現手順

[専用コマンド](../cmd/arun-control/main.go) を `go build ./cmd/arun-control` で別途作成。Web と旧 writer を停止し外部通信を隔離した運用環境のみで、上記 DB URL ファイルを ARUN_CONTROL_DSN_FILE に指定し、`arun-control 操作名 /absolute/operator.json` を1操作ずつ使う。DB 作成、原本抽出、署名、配備は行わない。リース失効を待ち、タイムアウトや非ゼロ終了時は停止状態で確定状況を照合する。

[指示ファイル](../internal/server/rdad_operator.go) は復元物や候補から独立して運用者が配備。親ディレクトリを含め書込者を限定し、指示と Payload は本人限定の通常ファイル、絶対パスとする。JSON の Action は操作名、Host は github.com または Gitea の HTTPS Origin、Expires は RFC3339、Digest は移行または新規入力の SHA-256 小文字 hex。署名対象がある場合、Payload は原バイトのファイル名、PublicKey と Signature は信頼済み Ed25519 公開鍵と分離署名の base64。入力に同梱された鍵を信用しない。

1. stage は Migration JSON と案件 ID 別の Plans（Plan と EvidenceGeneration）、証拠があれば Archive・Proofs を照合。新規の new-gitea は手順5の JSON。出力 digest、原本件数・版・判断・予約を外部記録と照合する。
2. activate は Payload なしで別指示。checkpoint も Payload なしで案件別ハッシュを出す。復元点以後の操作は独立記録を継続する。
3. restore-check は隔離した復元先で、独立記録から作る署名済み `{"Kind":"arun-restore-v1","Digest":"…","Projects":{"案件ID":"照合ハッシュ"}}` を使用。最新の独立記録の SHA-256 を指示の JournalSHA256 に別途固定。照合でセッションを無効化し、不一致案件を保留する。署名・入力不備では照合前に停止するため、成功と外部履歴の確認まで通信・受付を解放しない。

登録時点の実行権は空。本人の許可時に共有キーと PhaseID・計画ハッシュ・証拠世代を開始記録と同時に保存。解除再登録で旧許可を継承しない。PhaseID は省略可能。旧 writer との混在は禁止。

`bash scripts/test-control-signing.sh` は Git HEAD の 2.1 chart を `package-final-chart.rb --control` で一時署名し、検証・イメージ差替え拒否・改変拒否後に鍵と成果物を撤去。正式署名・OCI・SBOM・配備値の固定は別途必要。[V-08 の入力、結果、欠測](arun-2.1-v08.md) を参照。

## 共有モードでの登録型 Native

[登録型の合成試験](../internal/server/rdad_shared_receiver_test.go) は共有台帳の許可から Unix ソケットの受渡し、応答、精算までを確認する。直接実行する Native と区別する。

- 共有モードで登録型を使う場合は、初回の計画承認・登録前に、保護された案件の grant に nativeDirectory と次の sharedNativeQueue を指定する。worker と binarySHA256 は worker.json、承認計画、実行ファイルの照合値を一致させる。値は合成例。socket はプロジェクト資源の外にある専用の絶対パス。親ディレクトリ・接続者・待受側を運用者が限定し、両 Pod で同じパスと検証済みイメージを使う。

```json
{
  "sharedNativeQueue": {
    "socket": "/run/arun-native/alpha/worker.sock",
    "worker": "alpha-linux",
    "binarySHA256": "1111111111111111111111111111111111111111111111111111111111111111"
  }
}
```

- 選出された制御プロセスが案件の回復処理と同じ寿命で受信処理を起動する。DB 接続・許可・受領記録は制御側に限定し、隔離 worker には承認済みジョブだけを送る。送信はジョブの期限と2分の短い方まで。既存の単独キューを併用しない。非共有モードの従来設定は維持する。
- sharedNativeQueue は登録時にハッシュで固定する。欠落時は共有モードで登録型の新規割当を行わない。登録済みファイルの直接編集や旧登録への後付けを避ける。移行先で必要な場合は新規の隔離領域で承認済み構成から登録する。
- 旧担当が開始済みのジョブは新担当から再送しない。応答不明・担当変更時は予約を維持し、実行先・受領記録・署名と照合する。実 Linux のプロセス隔離、別 PVC での引継ぎ、独立署名と未確定結果の回復は実環境の検査に残す。

### 両 Pod への接続準備

上の例では [Chart の値](../charts/arun-2.1/values.yaml) に `nativeTransportProjects: [alpha]` を指定する。既定の空配列では追加マウントなし。名前は案件ごとに一意の 1〜64 文字（先頭は英数字、以降は英数字・点・下線・ハイフン）。登録 ID との対応を運用記録に残す。

1. 運用者が各専用 PVC に `transport/alpha/` を作る。両方とも実ディレクトリで、親の group・other 書込みは禁止。制御 UID 100 / GID 101 に探索とソケット接続だけを許可する。秘密鍵・指示・他案件のファイルを置かない。
2. 各 PVC と同じノードで運用側の監督プロセスが `worker.sock` を作成し、承認済み Job だけを隔離 worker の標準入出力に中継する。検証器は別権限・別ソケットで管理する。Unix ソケットを別ノードへ転送する共有ストレージは想定しない。Pod 再配置時は接続先と再作成を再照合する。ネットワーク・資格・書込みを制限する Linux 実行境界は [WP-05](arun-2.1-wp-05.md) に従う。
3. Chart は両 PVC の当該ディレクトリだけを `/run/arun-native/alpha` に読取専用で取り付ける。ソケットの作成や worker の起動は運用側で行う。両系でパス・所有権・worker hash・疎通・許可を確認するまで割当を開放しない。旧版の単独キューは停止を維持する。

### 合成移行・復元照合

`go test -count=1 -run 'TestSharedStoppedCopyAndRestore|TestWP07Operator|TestWP07SharedReceiver' ./internal/rdad ./internal/server`。停止状態の合成2案件から phase.json を読み、登録・計画・未精算と外部の証拠版を合わせて署名する。別案件の証拠版と読戻し未接続時の判断を拒否。予約維持、判断前後のハッシュ、復元先の未照合案件の送信保留と別案件の継続を確認する。合成台帳・模擬証拠を使用。正式版の保護コピーからの全項目の抽出、実 DB の復元、独立記録と外部操作の照合は V-F に残る。
