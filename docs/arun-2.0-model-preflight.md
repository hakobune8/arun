# ARUN 2.0 Final WP-01 モデル疎通

## Final の環境別承認

検証と運用がそれぞれの上限を守って疎通・代表 WP を実行するには、署名済み 2.0 chart の `modelGateway` を設定します。環境の値は `rancher-desktop` または `operations` です。chart はソース commit を固定し、運用者が選んだ台帳と専用 Secret を Controller に割り当てます。代表 WP の Phase 設定も同じ `executionEnvironment` を指定します。[Helm の設定](../charts/arun-2.0/README.md#final-の環境別モデル接続)

運用者は、台帳と同じ専用ディレクトリに下記を権限 0600 で配置します。旧台帳がある場合は、既存の承認、証跡、claim と同じパスを維持します。新規環境では `{"policySHA256":"","calls":[]}` を初期台帳にします。

| ファイル | 内容 |
| --- | --- |
| `model-preflight-final-ledger.json` | 追加承認の時点での `model-preflight-ledger.json` の完全なコピー。 |
| `model-preflight-final.json` | `version: 1`、対象の40桁 commit `candidate`、記名済み判断の参照 `approvalRef`、コピーの `previousLedgerSHA256`、旧承認履歴がある場合は末尾の `previousPolicySHA256` を指定する。 |
| `model-preflight-final-1-controls.evidence` など | `grants` の順番に対応する上流の上限、単価・対象経路の照合記録。第1枠からの番号を使う。 |

承認ファイルの `additional` は `calls`、`tokens`、`seconds`、`costMicros`、`gpuMillis` の追加分です。`grants` に最大4件を実行順に並べ、各項目に対象の実行 ID を1つ指定します。先頭は疎通、残りに代表 WP を含めます。RFC を使う場合は、その1件の ID・プロジェクト・登録世代も同じ配列と上限に含めます。各 grant の `maxCalls`、`maxTokens`、`maxSeconds`、`pricing.maxCostMicros` と GPU 上限は旧分を含む共通の上限です。候補・環境・台帳・資格の参照は配備設定に揃え、`keyFile` は `/var/run/arun/model/token` にします。

旧台帳の予算承認者の記録は `owner` に引き継ぎます。RFC を実行するプロジェクト所管者の GitHub ログイン名がそれと異なる場合は、RFC 用 grant の `rfc.projectOwner` に指定します。Controller が登録時に確認した所管者および登録世代と照合します。省略時は `owner` を照合に使います。

`retainUnbilled` が承認されている場合は、終了済みで費用が不明な先行実行の予約を全額保持し、残枠を確認して次の ID に進みます。終了が不明な間は新しい送信を止めます。`--inspect` で候補・上限・次の実行を送信前に確認できます。すでに予約した ID は新たに送らず保存済み結果を照会します。旧承認・配備のない環境での従来の試験経路は以降の手順を参照してください。

### 未実行の代表 WP を登録済み Linux ワーカーに切り替える

オーナーと運用者が承認した改訂を、元の台帳と同じ保護ディレクトリに設置します。対象は先行実行の終端を確認でき、予約も実行印もない次の代表 WP です。計画版と対象 WP のワーカー指定を改訂できます。既存の実行 ID、起点 Issue、所管者、基点、対象ファイル、独立検証の鍵と条件、承認済み予算・経路・期限を引き継ぎます。

| ファイル | 内容 |
| --- | --- |
| `model-preflight-final-plan-before.json` | 当初の Phase 設定の `plan` オブジェクト。元の Builder 承認に登録された計画 digest と照合します。 |
| `model-preflight-final-plan-amendment.json` | `version: 1` と対象の `executionId`、元の承認の `roundSHA256`、有効化直前の台帳ファイルの `ledgerSHA256`、旧・新の `previousPlanSHA256` と `planSHA256`、改訂済み Phase 設定ファイルの `phaseGrantSHA256`、次の署名済み候補の commit `candidate`、両者の判断を示す `ownerApprovalRef` と `operatorApprovalRef` を記録します。 |

改訂後の計画で対象 WP が変更案を待っていることを確認してから、対象候補で改訂の有効化と送信前検査を実行します。

```sh
arun model-proposal --directory "$goal_dir" --execution "$execution_id" --activate-plan-amendment
arun model-proposal --directory "$goal_dir" --execution "$execution_id" --inspect
```

`ready` になった後、承認の有効期間内に通常の `model-proposal` を実行します。元の `model-preflight-final-N.claim` に改訂の確定印と直前の台帳を保存し、モデル送信には `model-preflight-final-N-amended.claim` を使います。確定印と台帳の記録の間で停止した場合は送信を閉じ、同じ改訂ファイルと台帳で有効化を再実行します。復元に備えて台帳、承認、確定印、実行印を一緒に保管してください。先行実行の精算には各実行の元の policy digest を使います。改訂した実行の policy digest は改訂の識別子も含みます。

## 検証用の既存承認形式

`arun model-preflight` の通常モードは従来どおりローカルの無課金 fixture を使う。`--approved-gateway` は Rancher Desktop の信頼された接続部から、運用者が指定した `stapis-k3s` の HTTPS エンドポイントへ固定のユーザーメッセージ `Reply with OK.` を1回送る。モデル出力と請求明細をそれぞれ記録し、所管者と運用者が承認した環境別 Goal の予算を使う。[予算契約](arun-2.0-final-pd.md)・[WP-01 の完了条件](arun-2.0-final-ip.md)

## 承認と初期設置

運用者はモデル別名、実際に応答するモデル、専用資格、対象の Goal・契約・実行 ID、両者の承認と失効時刻を照合する。課金の発生する全バックエンドについて、プロンプトを含む入力・生成上限、再試行とフォールバックを含む最大試行数1、上流での実行時間上限、該当する場合の割当 GPU 時間上限を確認する。入力・出力の単価、固定費などの適用条件、独立した請求明細の取得元も確認する。未確認の上限・単価や、この単価式で支出を制限できない経路では送信を保留する。クライアントのタイムアウトだけでは上流の作業時間を制限できない。

この環境・Goal の全実行に同じ永続ディレクトリを1つ割り当てる。信頼された運用者・接続部だけにアクセスを認め、Builder の実行領域から切り離す。Linux ではディレクトリを 0700、内部のファイルを 0600 にする。親ディレクトリ、ロックファイル、永続ボリュームの配置も保護する。

| ファイル | 運用者が設置する内容 |
| --- | --- |
| `model-preflight-grant.json` | 下表に従う承認済みの JSON オブジェクト。資格そのものは記入しない。 |
| `model-preflight-controls.evidence` | 運用者が確認した、この期限・資格・モデル経路で有効な上流の設定と明細照合方法の記録。根拠となる設定版・取得時刻・担当者を含める。機密情報を除いた64 KiB以内の記録を固定する。 |
| `model-preflight-ledger.json` | 初回だけ `{"policySHA256":"","calls":[]}` を設置する。初回の送信前に接続部が実際の grant digest と予約を書き込む。以後は同じ台帳・ロックを引き継ぐ。消失時は保護コピーと上流の実績を照合して復元する。空の台帳でやり直すと既払いの利用を見落とす。 |

grant のキーは次のとおり。SHA-256 は小文字の16進64桁を使う。

| キー | 値 |
| --- | --- |
| `environment`, `workPackage`, `provider` | この経路では `rancher-desktop`、`WP-01`、`stapis-k3s`。 |
| `directory`, `goal`, `executions` | この永続ディレクトリの絶対パス、Goal ID、承認された固有の実行 ID の配列。再実行も承認された別 ID と同じ残額を使う。 |
| `owner`, `operator`, `contractSHA256`, `expires` | 記名した所管者、環境運用者、承認済み契約の digest、RFC3339 の失効時刻。 |
| `endpoint`, `model`, `resolvedModel`, `keyFile` | 上流資格とモデルが許可する HTTPS の完全な `/v1/chat/completions` または `/v1/responses` URL、送信する別名、応答で確認する実モデル名（別名と同じなら省略可）、専用キーをマウントした絶対パス。 |
| `maxCalls`, `maxTokens`, `maxSeconds` | 試行数、入出力トークン合計、時間（秒）の Goal 上限。PD の最大4回・64,000トークン・3,600秒の範囲で実際に認めた量。 |
| `inputTokenCap`, `outputTokenCap`, `timeoutSeconds` | 1回分の最大入力・出力トークン・所要秒数。 |
| `pricing` | `currency`（3文字）、`version`、`source`、Goal 金額上限 `maxCostMicros`、100万トークン当たりの上限単価 `inputMicrosPerMillion`・`outputMicrosPerMillion`。入力・出力の各欄はキャッシュ読取・書込などを含む全課金区分を覆う値とし、料金が加算される場合はその合算を覆う。項目別単価と適用条件は根拠に残す。金額は通貨の百万分の一単位で非負整数。無償と確認できた項目は明示的に0とする。 |
| `pricing.gpuMode` | 入出力単価に計算資源を含む場合は `not_applicable` として GPU 欄を省略する。別計測は `separate` とし、1時間当たりの `gpuMicrosPerHour`、1回とGoal全体の割当ミリ秒上限 `gpuCallMillisCap`・`gpuGoalMillisCap` を加える。共有 GPU は実際の割当比で按分し、トークン単価に含まれる費用を重ねない。 |
| `controls` | 運用者が確認した設定の `source`、上記根拠ファイルの `evidenceSHA256`、上流が実効的に制限する `inputTokenCap`、`outputTokenCap`、`timeoutSeconds`、`maxAttempts`（1）。GPU 別計測時は同じ単位で `gpuCallMillisCap` も指定する。 |
| `billingSource`, `billingCorrelation` | 独立明細または期間集計の出典名と照合方法。`period_only` は共有上流の期間比較だけが可能な場合に使い、個別の金額予約を維持する。`execution_policy` は上流監査に残った `X-ARUN-Execution-ID` と `X-ARUN-Policy-SHA256` を明細に結べる場合に使う。`exclusive_credential` は実行専用の資格を使い、計測開始・終了と他の利用0件を確認できる場合に使う。 |

送信前に運用者が上流の設定・単価・明細取得方法を検証してから、上記の根拠を設置する。接続部は根拠の digest と grant の上限を照合し、予算残高をロックして予約する。実行中に上流の構成や単価が変わったら新規受付を止める。WP-03 で同じ Goal の資金を引き継ぐ際は、WP-01 の実績と未確定分を含めて承認済みの契約版に移す。

## 送信と明細の照合

1. 信頼された接続部で `arun model-preflight --approved-gateway --directory "$goal_dir" --execution "$execution_id"` を実行する。資格はマウントしたファイルから読む。送信前に呼出・トークン・時間・金額・対象 GPU を永続化する。再起動後も同じ実行 ID で照会できる。
2. `connectivity` が `confirmed` なら承認したモデルの有効な応答を受け取れた。`failed` は確認済み応答に有効な生成がなく、`unknown` は応答を確認できない状態。`observation` に時刻とは別の実行経過ミリ秒、HTTP ステータス、観測できたゲートウェイ呼出 ID・応答モデル・完了 ID・利用量を記録する。実行開始の基準は `reservedAt`。`estimatedCostMicros` は確認済みの使用量に上限単価を適用した見積額。
3. `accounting: actual_cost_unknown` では、疎通が成功しても全額の予約を維持する。運用者は課金側の明細・監査記録と、必要なら計測開始・終了、同期間に同じ請求単位を利用した他者の有無を調べる。取得できた証拠の種類を次表に従って選ぶ。専用の LiteLLM 仮想キーを持っていても、その上流の共用アカウントで他の利用があれば期間差額を1実行へ配賦できない。
4. 機密情報を除いた独立出典を同じディレクトリに `model-preflight-bill-<実行ID>-<出典のSHA256>.evidence` として保存する。下表の正規化記録を同じ場所に保存し、同じコマンドに `--billing-record bill.json` を加える。正規化記録は運用者が出典から作成する。特定版の LiteLLM 明細 API は前提にしていない。

| `attribution` | 認める根拠と予約 |
| --- | --- |
| `period_comparison` | 期間集計との参考比較。`windowStart` と `windowEnd` に計測範囲を RFC3339 で記録する。計算値と一致しても `comparison` に記録し、個別実額は不明、金額予約は維持する。 |
| `individual` | 上流で当該実行に対応付けられる一意な明細。完了 ID またはゲートウェイ呼出 ID で観測した応答と照合できれば、その ID を用いて実額を記録する。 |
| `attributed_window` | `exclusive_credential` を承認した場合に、実際の上流請求単位も一つの実行に限られたことが確認できる閉じた期間の明細。`windowStart`、`windowEnd`、請求側で確認した排他性の出典 `upstreamIsolationRef` が必要。他の実行に使った計測窓と重複すると精算を保留する。 |

| 正規化記録のキー | 確認する値 |
| --- | --- |
| `executionId`, `policySHA256`, `lineId`, `evidenceSHA256` | 元の実行、予約した grant の digest、出典内の独立明細または期間記録の一意な ID、出典ファイルの digest。 |
| `source`, `tariffVersion`, `currency`, `amountMicros` | grant の `billingSource`、適用単価版、通貨、該当する個別額または期間全体の額。通貨の百万分の一より細かい出典の額は証拠に原値を残し、台帳用の整数は切り上げる。 |
| `completionId`, `gatewayCallId`, `inputTokens`, `outputTokens` | 個別明細と応答を照合した完了 ID またはゲートウェイ呼出 ID を記入する。請求側の入出力トークン数は取得できた項目だけを記入し、応答の実測と照合する。期間集計から1実行分の数値を作らない。 |
| `gpuMillis`, `elapsedMillis` | GPU 別計測時に取得できた割当 GPU ミリ秒と、独立に取得できた実行時間（正のミリ秒）。承認モデルの応答を完了まで確認できた場合は接続部の経過時間を利用できる。独立に計測した上流の実行時間もある場合は両方を残し、大きい方を時間残高から引く。 |

個別の金額を精算できても、使用量や上流応答の喪失後の時間が欠測なら `accounting: usage_incomplete` となる。元の予約のうち未確認の項目を維持し、新規送信を保留する。後から既存明細の欠測値を確定できたら、確定済みの明細 ID・金額を保ち、追加の根拠を別の digest で保存して同じコマンドで照合できる。利用0は出典で確認できた時だけ明示する。

`settled` は疎通と精算を両方確認できた状態。`no_completion` と `completion_unknown` では精算できた場合も疎通成功を計上しない。`over_budget` と `route_mismatch` は根拠を保存して新規送信を停止する。欠測と実測の件数は別々に数える。

### Responses 専用の上流資格

`/v1/responses` では、応答オブジェクトの `status` が `completed` で、承認した応答モデル・応答 ID と、完了した assistant メッセージの空でない `output_text` が揃ったときに疎通を確認できる。`responseStatus` に実際の状態を記録する。途中終了や拒否、失敗、取消、実行中、待機中、異なるモデルは成功に数えない。返却された入力・出力・合計トークンを記録し、取得できたキャッシュや推論トークンの内訳は再加算しない。途中終了では、上限到達やコンテンツフィルタなど、確認できた理由も記録する。モデル本文・拒否の本文は保存しない。

経路は承認済み grant の URL に固定する。資格がその API を許可するかを運用者が事前確認する。既に使った実行 ID と予約はそのまま保持し、API の変更で新しい送信権限が発生することはない。

## 初回の403を確認して2件目を追加承認する

元の通信で HTTP 403 とゲートウェイ呼出 ID を観測し、同じ呼出が拒否されて終了したことを運用者が独立した上流監査でも確認できた場合、所管者は別のモデル経路・実行 ID を1件指定して追加承認できる。元の実行の接続結果は拒否、個別原価は引き続き不明。タイムアウト、応答喪失、実行中、呼出 ID 不一致ではこの手順を使えない。

同じ永続ディレクトリで元の grant・controls・台帳を保持する。運用者は旧台帳ファイルをバイト単位で複写し、その SHA-256 をファイル名 `model-preflight-ledger-<SHA256>.json` に含める。以下を同じ権限で設置する。

| ファイル | 内容 |
| --- | --- |
| `model-preflight-audit-<SHA256>.evidence` | 上流運用者が取得した、元のゲートウェイ呼出 ID の終端拒否記録。機密情報を除いた運用者の JSON 抜粋で `requestId`・`executionId`・`responseHTTP`（403）・`modelResponseReceived`（false）・`gatewayAttemptedRetries`（0）を照合する。その他の出典・取得時刻を含められる。 |
| `model-preflight-rejection.evidence` | 独立した拒否記録の正規化 JSON。`executionId`、`policySHA256`、`gatewayCallId`、`httpStatus`（403）、`outcome`（`terminal_rejection`）、`source`（監査の出典）、`sourceSHA256`（上の原資料）を記入する。 |
| `model-preflight-successor.json` | `previousPolicySHA256`、`previousLedgerSHA256`、`previousExecutionId`、`approvalRef`（この追加実行への記名承認記録）、`auditSHA256`（正規化 JSON の実ファイル digest）と、追加承認のすべての条件を表す `grant`。 |
| `model-preflight-successor-controls.evidence` | 追加実行のモデル・資格・上限に対応する上流の制限根拠。追加 grant の `controls.evidenceSHA256` と照合する。 |

追加 grant の `executions` は新しい実行 ID 1件、`maxCalls` は累積2回。同じ環境・Goal・WP・提供元・接続先・所管者・運用者・通貨・GPU 計測方式を使う。`maxTokens` と `maxSeconds` は旧予約を含む累積値で、追加1回分の承認を超えて増やせない。Goal の金額上限は元の上限以下。新しいモデル別名・実モデル名・適用単価・1回の上限・資格・失効時刻を明示する。

`arun model-preflight --approved-gateway --directory "$goal_dir" --execution "$new_execution" --inspect` は送信せずに `goalBalance` と追加予約の可否を返す。旧 ID でも同じ台帳の残額と、その実行が保持する予約を照会できる。例えば全体 50,000 マイクロ USD のうち旧予約が 23,962 なら、追加前の `remainingCostMicros` は 26,038。追加予約が残額・残トークン・残時間・該当 GPU 枠に収まることを確認する。承認された1回を送る際にだけ `--inspect` を外す。

追加送信前に元の台帳へ新しい承認 digest と実行予約を追記し、永続の `model-preflight-successor.claim` を一度取得する。同じ実行 ID の再指定は保存済みの観測を返す。クラッシュや復元の際はこの印・台帳・旧記録・上流監査を併せて照合する。両実行の請求が届いたら、それぞれ元の実行 ID と grant digest で精算する。

## 同じ Goal で Responses の1件を追加する

2件目以降の HTTP 401・403 についても、ゲートウェイ呼出 ID、終端拒否、モデル応答なし、上流再試行0を運用者が独立監査で確認できれば、所管者は Responses 用の新しい実行 ID を1件指定して承認できる。通信先は元と同一の HTTPS ホスト・ポート上の `/v1/responses` に固定する。各実行の上限、単価、元の証拠と請求明細はそれぞれの承認版に結び付ける。

3件目では、元の2件の grant・根拠・claim をそのまま保持し、現在の台帳の全バイトを `model-preflight-ledger-<SHA256>.json` に保存する。次のファイルを同じ保護ディレクトリへ設置する。

| ファイル | 内容 |
| --- | --- |
| `model-preflight-revision-3.json` | 2件目の実行 ID と policy digest、現台帳の digest、追加承認の出典、直前の拒否監査 digest、新しい grant を2件目と同じ項目名で指定する。追加項目 `protocol` は `responses`、`maxReservationMicros` は今回の1件に認めた金額上限。grant の `executions` は新 ID だけ、`maxCalls` は累積3。 |
| `model-preflight-revision-3-rejection.evidence` | 直前の実行についての正規化記録。HTTP ステータスは保存済み応答と一致する 401 または 403。対応する独立原資料を `model-preflight-audit-<SHA256>.evidence` に保存する。 |
| `model-preflight-revision-3-controls.evidence` | この Responses 経路、モデル、資格に有効な上流制限の根拠。 |

今回の承認は入力128・出力128トークン、60秒、1,869マイクロ USD まで。累積上限 50,000 に対し、最初の2件の予約は各 23,962。送信前の `--inspect` では残り1回、256トークン、60,000ミリ秒、2,076マイクロ USD を確認できる。今回の予約後は未確定の3件を合計49,793マイクロ USD として保持し、金額の残りは207となる。個別実額が確認できた時点で、その実行だけを元の単価と承認で精算する。

元の2件の `policySHA256`・`successorSHA256` と呼出順を維持し、追加承認の digest を同じ台帳の `revisionSHA256s` に追記する。今回の一度限りの印は `model-preflight-revision-3.claim`。番号の飛び、古い台帳への巻戻し、過去の grant・拒否監査との不一致では送信を止める。上限が余っていても新しい実行 ID には個別の承認が必要となる。

## Pilot と Beta の比較基準

Pilot では全10件の応答の利用量からモデル費を 0.10836140 USD と推計した。うち9件で推計と専用キーの日次差額が一致し、その合計は 0.08368140 USD だった。10件とも個別請求を確認できず、1,680円の予約を保持した。比較対象の6件すべてが一致した部分も同じ扱いとした。Beta WP-02 では模擬計量の2案件で実績3単位・1単位、予約残0を検証した。Final の疎通・実額・欠測もそれぞれ区別して示す。[Pilot の受入記録](arun-2.0.md)・[Beta WP-02 の検証記録](arun-2.0-beta-plan.md)

## WP-03 の Native 変更案

Rancher Desktop 用の `arun model-proposal --directory <台帳ディレクトリ> --execution <実行ID>` は、同じ予算台帳から承認済みの1実行を予約し、許可モデルの応答を Native の変更案にします。`--inspect` は台帳、入力、対象 WP と予約可能額を確認します。送信には所管者と運用者の対象別承認が必要です。

2026-12-01 の Final 検証枠は `model-preflight-budget-<SHA256>.evidence` に固定します。第4実行と必要時の第5実行は `budgetApprovalSHA256` で同じ承認を参照します。第4実行は、上流キー別の日次利用量・日次コストを照合して精算した第3試行を継承します。この追補の `builder.planOwner` に、Web で本人確認済みの所管者のログイン名を指定できます。元の予算承認者・運用者の記録も保持します。承認された試験に関する期限・上限は Final IP を参照してください。[Final IP §3](arun-2.0-final-ip.md)

| 保護する入力 | 照合する内容 |
| --- | --- |
| 次の承認ファイル | 既存の successor または連続する revision に、`workPackage: "WP-03"` と新しい実行 ID を指定します。`protocol: "responses"`、`maxReservationMicros`、同じ HTTPS ホスト・ポートを指定します。`auditSHA256` は直前の精算済みの独立した請求根拠です。過去の予約と承認は同じ台帳に引き継ぎます。 |
| grant の `builder` | 現行の Controller grant の絶対パス `phaseGrant`、`projectId`、`planSHA256`、`issueSHA256`、`contextSHA256`、変更案を受け取る `inbox`、対象 `wp`、`revision`、`baseSHA` を固定します。再検証契約を使う場合は `contractIndex` も指定します。 |
| `model-builder-<実行ID>-issue.json` と `model-builder-<実行ID>-context.txt` | 取得時点の起点 Issue と、外部送信を承認した作業用の文脈です。両方を保護ディレクトリに置き、承認済みの SHA-256 と照合します。 |

対象 WP が現行の Phase で変更案を待っている間だけ送信します。返った編集は、承認済みのパス・ファイル数・作業版・検証契約に照らしてから Controller に渡します。応答の完了 ID と変更案の digest は台帳に、許可範囲内の編集本文は保護された変更案ファイルに記録します。結果が利用できても請求が未照合なら予約を保持します。`--billing-record` で独立した請求記録を取り込みます。同じ実行 ID を指定し直すと記録を再確認でき、送信は繰り返しません。

### 署名付き不合格から残り1回を実行する

Final の第5実行は `model-preflight-revision-5.json` の `failedRetrySHA256` で対象別の承認を指定します。`model-preflight-failed-retry-<SHA256>.evidence` は第4実行のポリシー・ソース案・不合格候補・署名・期限更新済み計画を固定します。署名原本は `model-preflight-failed-receipt-<SHA256>.evidence` に置き、元の計画が指定した独立検証鍵で確認します。

所管者が予約を保持した続行を承認した場合は、不合格からの再試行承認に `retainedReservation` を指定します。`auditSHA256` は `model-preflight-retained-<SHA256>.evidence` の暫定比較を指します。第4実行の確定応答と実行 ID、利用量、元の予約額を照合し、予約を全額控除した残枠に第5実行が収まることを `--inspect` で確認します。暫定比較は請求の精算に使いません。[承認済みの試験範囲](arun-2.0-final-ip.md)

### Web を変更する代表課題

`builder.webAssets` を有効にする場合、承認済みの変更範囲に Web ソースと生成先の `internal/server/static/` を含めます。モデルに渡す変更範囲はソースです。ソース案の保存直後は `awaiting_web_assets` を返し、Native への受け渡しは生成結果がそろってから行います。請求の予約は同じ実行 ID で維持します。

macOS の運用者は、信頼済みの Node と承認時の lock に一致する依存関係を使い、台帳ディレクトリ内の保護済みソース案をビルドします。コンパイラは一時領域で動作し、外部通信を拒否します。

```sh
python3 scripts/build-model-web-assets.py \
  --repo "$candidate_source_repo" --toolchain "$trusted_web_toolchain" --node "$trusted_node" \
  --proposal "$goal_ledger/model-builder-$execution-proposal.json" \
  --receipt "$goal_ledger/model-builder-$execution-web-assets.json"
```

生成結果はソース案の SHA-256 と承認済みの base に結び付けます。同じ `arun model-proposal` の実行 ID で再確認すると、生成ファイルとソースを同じ変更案にまとめます。Native がその変更案から作成した一つの候補を、固定済みの独立検証に渡します。
