**Status · Accepted（RFC-458-r1、2026-11-26）**　｜　判断記録：本チャットでの依頼者の条件付き承認。§9・§15 の修正を GitHub 上で照合済み。許可範囲：PD 作成・Contract Gate 点検。規範本文 SHA-256（先頭ステータス行を除く、UTF-8・LF・末尾 LF 1個）：`67df4f0365d9d2f42a5f2db6d77e5253ed1089608b5c632eced6786a0c823345`
**Own the Control. Reuse the Engines.**

## 1. Summary / Motivation

ARUN が所有するのは「誰が、どの契約・権限・予算で仕事を進め、何をもって受け入れたか」を再現できる仕組みである。コードを書く能力は ARUN Native、Codex、OpenCode 等の交換可能なエンジンから得る。長い実行が中断しても、次の担当者が承認済みの基準点と残作業を特定できることを目指す。

本 RFC は、既存 ARUN に追加する制御の境界、最小の検証範囲、判断権限を扱う。RFC 採択が許可する次工程は予備設計（PD）と Contract Gate の準備。IP の策定、実装開始、最終受入、リリースは各 Gate の対象と判断を記録する。

**合意済みの設計前提（2026-11-26）**

- ARUN はバックエンドで動作し、Human Gate はブラウザから完結できることを必須とする。専用 Web UI または GitHub／Gitea の Issue を入口とし、MVP ではいずれか1経路を提供する。
- ARUN 2.0 は、契約・権限・受入の意味を明確にするために必要な v1.x からの破壊的変更を許容する。各変更の影響、旧履歴の扱い、移行・復旧方法を明示する。

**適用対象に ARUN 2.0 自身を含める。** 次工程の承認後は、この RFC から始まる開発を RDAD の実践事例として進める。成果物は ARUN の機能に加え、実践で観測した課題と、必要に応じた RDAD 仕様・Practice Template の改善提案とする。進め方と判断権限は §7.1–7.2 に定める。

## 2. As-Is Architecture and Evidence

2026-11-26 に GitHub の `main` とローカル HEAD の一致を確認した。以下の「確認済み」はソース、設定、一次資料から読める動作を指す。今回は本番・外部エンジン・実モデルを使った試験を行っていない。[調査基準点・v1.6.0](https://github.com/hakobune8/arun/tree/2b854af974d81ee1d57db6363e250a7e6ded3c01) · [Architecture](https://github.com/hakobune8/arun/blob/2b854af/docs/architecture.md) · [既存 Roadmap](https://github.com/hakobune8/arun/blob/2b854af/README.md#roadmap)

| 領域 | 確認済みの実装と、2.0 設計への含意 |
|---|---|
| Runtime / Factory / Registry | Registry が役割を登録し、Factory が定義と LLM から Agent を組み立てる。Runtime は同じ Agent に Plan・Execute・Review を依頼し、成果物を保存する。否決を含む経路でも run は completed になり得る。これを Native Adapter の土台にする。[Registry](https://github.com/hakobune8/arun/blob/2b854af/internal/agent/registry.go#L41-L94) · [Factory](https://github.com/hakobune8/arun/blob/2b854af/internal/factory/factory.go#L166-L212) · [Runtime](https://github.com/hakobune8/arun/blob/2b854af/internal/runtime/runtime.go#L142-L285) |
| Orchestrator / GitHub | 依存関係を持つ subtask の逐次・並列実行、Issue/PR・checkpoint の公開、push 前の remote head 照合がある。再起動時は worker を失った run に interrupted を記録する。WP ごとの書込み分離、push 後の remote 実 SHA と検証結果の対応、再開時の副作用照合を追加する。[Orchestrator](https://github.com/hakobune8/arun/blob/2b854af/internal/orchestrator/orchestrator.go#L638-L925) · [再起動](https://github.com/hakobune8/arun/blob/2b854af/internal/server/server.go#L1638-L1671) · [Git 公開](https://github.com/hakobune8/arun/blob/2b854af/internal/server/server.go#L3087-L3126) |
| Gate / Audit / Memory | Quality Gate はファイル、内容、コマンド等を検査し、空の条件でも通る。source Issue close の承認、秘匿処理した監査 JSONL、承認済みの repo/branch memory がある。これらを検証入力・運用履歴として再利用する。[Quality Gate](https://github.com/hakobune8/arun/blob/2b854af/internal/orchestrator/quality_gate.go#L236-L304) · [既存承認](https://github.com/hakobune8/arun/blob/2b854af/internal/server/server.go#L1435-L1458) · [監査](https://github.com/hakobune8/arun/blob/2b854af/internal/server/audit.go#L39-L80) · [Memory](https://github.com/hakobune8/arun/blob/2b854af/internal/server/repository_memory.go#L204-L240) |
| Model / Governance | LiteLLM preset と実 LLM smoke・preset 評価がある。応答が提供する token usage と設定予算を記録し、preset 評価には応答後の超過判定がある。repo/org の同時実行や計画 subtask 数を制限する。GPU・失敗・検証を含む Goal 単位の会計は未確認。[評価シナリオ](https://github.com/hakobune8/arun/blob/2b854af/docs/orchestration-evals.md#real-llm-orchestration-smoke) · [予算判定](https://github.com/hakobune8/arun/blob/2b854af/internal/evals/evals.go#L2187-L2231) · [Governance](https://github.com/hakobune8/arun/blob/2b854af/internal/server/governance.go#L93-L130) |
| Sandbox / Identity | LocalSandbox は作業・run ディレクトリを用意する。shell はポリシーと timeout を適用してホスト上で動く。Docker backend 選択は未実装エラーになる。人間向け GitHub OAuth/device flow、GitHub App installation token はあるが、WP 単位の短命 ID とホストから独立した隔離は別途必要。[Sandbox](https://github.com/hakobune8/arun/blob/2b854af/internal/sandbox/sandbox.go#L60-L100) · [Shell](https://github.com/hakobune8/arun/blob/2b854af/internal/tools/shell.go#L60-L76) · [GitHub App](https://github.com/hakobune8/arun/blob/2b854af/internal/github/auth.go#L123-L146) · [v1.6.0](https://github.com/hakobune8/arun/blob/2b854af/docs/release-v1.6.0.md) |
| Kubernetes / CI / Release | Helm が配備するのはサーバー Deployment。PR CI、タグからのバイナリ・イメージ・Chart 公開、opt-in の rollout/rollback 評価がある。WP ごとの Job、署名済み来歴、本番での復旧成功を現行保証に含めない。[Deployment](https://github.com/hakobune8/arun/blob/2b854af/charts/arun/templates/deployment.yaml) · [CI・配布 workflow](https://github.com/hakobune8/arun/tree/2b854af/.github/workflows) · [rollout 評価](https://github.com/hakobune8/arun/blob/2b854af/docs/orchestration-evals.md#kubernetes-rollout-e2e) |

## 3. Problems / Goals / Non-Goals

担当者が再起動後に run の終了を見ても、その表示だけでは受入条件の版、検証した Git ツリー、承認者、公開先を復元できない。Builder の作業ツリーに置かれたテストを同じ権限で編集できれば、検査成功の意味も変わる。

**Goals** は、同じ契約でエンジンを交換できること、許可範囲では自律進行できること、境界を超えた時は理由・選択肢・必要な判断者を提示して停止すること。**Non-Goals** は、汎用コーディングエンジンの再開発、無条件の完全自律、v1.x の一括置換、全ユーザーへのクラスタ/GPU 導入、本 RFC による実装開始・最終受入・リリースの一括承認である。

## 4. Architectural Principles

1. **Contract First。** 要求、合格条件、信頼境界、操作別の権限を版管理する。Brownfield では既存契約、目標契約、その差分、影響を受ける利用者とデータを先に記す。
2. **判断と実行の権限を分ける。** 実装者は合格条件を変更できない。検証者は自らリリースを認可できない。発行済みの許可には対象、期限、予算、取り消し条件を付ける。
3. **証拠から再開する。** 不明な外部副作用は再試行の前に照合する。検索で取り出した過去判断や生成文を、新しい承認と解釈しない。
4. **RDAD を持ち出せる形で扱う。** 仕様版と Practice Template の Goal・Scope・Baseline・Authority・Gates・Evidence・Repository・Completion を Markdown/JSON で入出力できるようにする。GitHub Issue 番号、DB 主キー、特定の Agent 名は RDAD の必須項目にしない。

**継承関係。** v0.1 の著者記録は既存システムの7段階改修で各段階の変更受入に到達した事例。第5段階は初回 4/7 から再検証後 7/7、第7段階は承認された変更後の範囲で受入となった。実機受入や正式リリースは別工程で、比較対照による改善率は示されていない。v0.2 は Contract First と Bounded Iteration を継承し、Brownfield Contract Discovery、変更前の Day 0 CI、契約段階の Security Boundary Check、検査入力・条件変更の記録を具体化した。v0.3 はその上に Goal/WP/Gate、操作別権限、Phase の引継ぎと Git 照合を加える。ARUN で同じ効果を得られるかは Pilot の仮説である。[v0.1](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-md) · [適用記録](https://kazyamaz200.github.io/posts/rdad-seven-stage-validation/) · [v0.2 採択記録](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-v0-2-proposal-md) · [v0.2 仕様](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-v0-2-md)

## 5. Proposed Architecture

```mermaid
flowchart TD
  U["Human"] --> WUI["ARUN Web UI or GitHub / Gitea Issue"]
  WUI --> G["Goal / RFC"]
  API["API"] --> G
  G --> C["ARUN Control Plane: RDAD, Policy, Budget, Scheduler"]
  C --> I["Select execution engine"]
  C --> P["Match worker capabilities to step requirements"]
  I --> N["ARUN Native"]
  I --> X["Codex Adapter"]
  I --> O["OpenCode Adapter"]
  N --> W["Builder workspace on selected worker"]
  X --> W
  O --> W
  P -->|"Build or reproduce on Linux, Windows or macOS"| W
  W --> A["Candidate commit / PR / artifacts"]
  A --> V["Independent verifier on required target OS"]
  P -->|"Match each required verification target"| V
  V --> K["Contract Gate / Human Gate"]
  K --> C
  WUI -->|"Human decision"| K
  C --> L["Decision Log / Evidence"]
  V --> L
  K --> L
```

矢印は論理境界を示す。MVP は同一配布物で始め、Builder と検証者には別の作業場所、実行主体、書込み権限を与える。エンジンが生成した候補を受け取る地点と、その候補を受け入れる地点を分ける。

**サーバー常駐と対象 OS での実行。** Control Plane はサーバーに常駐して契約・割当・証拠・承認待ちを管理する。Execution Plane では、使うエンジンと、各工程を実行するワーカーを独立に選ぶ。たとえば共通ロジックを Linux で開発し、Windows 固有の不具合を Windows デスクトップ上で再現・修正し、同じ候補コミットを契約が要求する Windows／macOS それぞれの独立環境で検証できる構成とする。ローカルの単一ワーカーにも同じ割当規則を適用する。

## 6. Component Responsibilities

| 責務 | 所有者と出力 |
|---|---|
| Workflow / Policy | ARUN が契約、状態遷移、依存 WP、予算、操作別承認を管理する。外部入力を受けるたびに信頼できる状態と照合し、許可または停止理由を返す。 |
| Registry / Factory / Orchestrator | 現行の役割定義と Agent 生成を Native に継承する。上位 Scheduler が WP を割り当て、下位 Orchestrator が許可された subtask を処理する。候補選定と権限付与は分ける。 |
| Execution Engine | Adapter を通じて計画案・コード・差分・診断・利用量を生成する。commit、push、PR、MCP 呼び出しには操作ごとの許可が要る。公開は範囲を制限した仲介プロセスに委譲できる。 |
| Worker / 実行環境 | ワーカーは OS・バージョン、CPU アーキテクチャ、利用可能な SDK／ツールチェーン、対話型デスクトップの可用性、隔離方式を報告する。Scheduler は WP の開発・ビルド・検証の工程ごとに要求と照合し、実行開始時に有効な環境を確認する。 |
| Verification / Human Approval | 検証サービスが独立環境で判定し、人間または明示された判断者が重要な契約変更や最終受入を決める。 |
| Persistence / Evidence | Controller が状態と決定の正本を持つ。人間向け窓口は ARUN Web UI または GitHub／Gitea の Issue、CI は検証実行先、成果物ストアは digest で参照する保存先とする。 |

## 7. RDAD Workflow / State Model

基本経路は **Goal → RFC → PD（Preliminary Design）→ IP（Implementation Plan）→ WP → Implementation → Verification → Acceptance**。Project は長期テーマ、Phase は固有 RFC・受入条件・最終判断を持つ単位。Goal は受入可能な作業範囲で、設計だけを完了できる。ひとつの Goal を複数セッションで継続し、Goal の完了範囲を Phase 全体の受入に広げない。

| 判断点 | 通過条件・記録 |
|---|---|
| RFC / PD → Contract Gate | 要求と受入条件に ID を付け、PD で責務、データ所有者、入出力・異常・回復・信頼境界・最小 E2E を定める。Draft RFC 配下の PD/IP は暫定。点検結果と対象版に対する正式承認を別に保存する。 |
| IP → Plan Gate | WP の順序・依存、検証方法、Day 0 baseline、書込み範囲、予算・必要権限、各工程の実行環境と必須の検証対象 OS を点検する。実装開始には対象版と範囲を指定した承認または有効な委譲が要る。 |
| WP 実行 → 検証 | 通常は逐次。並列は ARUN の拡張案とし、依存解決、別 worktree、書込み先分離、資源予約を満たす WP に限る。統合した SHA で影響する契約を再検証する。 |
| Acceptance / 引継ぎ | 各条件に検証結果と証拠を結び、判断者が受入範囲・保留を記録する。Phase ごとに原則1 Tracking Issue と WP 索引を使う。将来の作成には個別の許可が必要。 |

ARUN 内部状態の案は `planned → ready → running → verifying → verified → awaiting_acceptance → accepted`。Gate 判定は `Pass / Fail / Blocked / 承認待ち`。キャンセル、中断、失敗、期限切れはそれぞれ理由付きで記録する。前提、権限、必須証拠が欠けた WP とその依存先を止める。再開時は最後の決定、remote、engine handle、予算残高と契約版を再照合し、期限切れの承認を更新する。再計画では旧計画を保持し、新しい入力・影響を記した版を起こして該当 Gate に戻る。

**Closeout** は受入版、条件別結果、最終判断者、再現入口、Git 同期、残作業・責任者を残す。**Kickoff** はその Closeout を参照し、新 Goal、契約差分、継承資産、追加検証、開始 ref、Tracking Issue、新しい権限と最初の Gate を定める。未受入の依存物を使う着手には判断者の許可が要る。[RDAD v0.3 §§2, 5–6, 11](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/a8ee6d4021e58bbd8c74371ac20eac2db5964e57/RDAD-v0.3.md) · [指定 Practice Template](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/e5126b8a27037dea1e148bee8009efe7a93d993e/RDAD-v0.3-practice-template.md)

### 7.1 ARUN 2.0 自身の開発に適用する

最初の Goal は本 RFC のレビュー。採択後、Phase の Kickoff で対象 RFC・RDAD 仕様・Practice Template の版、受入条件、Day 0 CI、判断者、予算と許可操作を固定する。承認された IP の範囲で、Controller は依存を満たした WP の着手、実装、独立検証、上限内の再試行、次の WP への引継ぎを自律的に進める。必要な証拠・権限を欠いたときは、該当範囲を停止し、Web の Human Gate に判断事項・選択肢・影響を提示する。

2.0 の Controller が使えるまでは、担当者と既存のエージェント、Git、CI、Web 上の承認記録で同じ運用を始められる。利用可能になった機能は、独立検証を通った版から後続 WP に委譲する。Controller や verifier 自体を変更する WP は、候補版を隔離して試し、既に承認された検証器・契約・判断者で受け入れる。候補版に現在の Gate の判定権を渡さない。障害時は最後の証拠と外部操作を照合し、既知の安定版または従来手順から再開する。

### 7.2 実践から RDAD の改善を提案する

各 Phase の Kickoff で測定対象と数え方を決め、Closeout で初回検証、再試行・手戻り、承認待ち時間、人間の実作業時間、証拠作成の負担を振り返る。該当 WP・Gate への参照、環境・難易度・欠測を残し、ARUN の実装不具合、プロジェクト固有の運用、他の基盤でも起こり得る仕様・テンプレート上の課題を切り分ける。[RDAD v0.3 §§9–11](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/a8ee6d4021e58bbd8c74371ac20eac2db5964e57/RDAD-v0.3.md)

改善候補は既存の Closeout に短く記載する。内容は「対象版・条項／観測した場面と証拠／改訂案／期待する効果と副作用／次の試行で採否を判断する基準」。候補がなければその旨を記録する。たとえば、環境不足で停止した WP を別の担当者が引き継げない事例が出た場合、Practice Template の Blocked 記録に「再開に必要な証拠と確認者」を添える案を検討できる。これは検証前の仮説であり、次の引継ぎで確認の往復が減るか、記録負担が増えないかを測る。

ARUN は観測と提案の起案まで自律的に行える。RDAD 管理者への提出は外部共有の許可を得て行い、仕様やテンプレートへの採択は RDAD 側の判断者に委ねる。ARUN 側で採択版を使うかは後続 Phase の Kickoff で決める。試行する場合も適用版・範囲・期限・成功条件を明記して承認を得る。過去の結果と進行中 WP の承認済み契約には元の版を保持する。

## 8. Execution Engine Interface

以下は候補プロトコル。Codex / OpenCode の特定製品版がこの契約を満たすかは未検証。永続化と再接続の意味を先に定め、IPC・HTTP・キューの選択を遅らせる。

| 操作 | 契約案 |
|---|---|
| Describe | interface/engine の版、非同期・キャンセル・継続・利用量取得・隔離・許可ツールの能力を宣言。必須能力を満たさない Adapter は選定から外す。 |
| Start(spec, key) | spec に Goal/Phase/WP/attempt、工程が要求する環境と割当先 worker ID、契約・入力・環境 digest、base SHA、許可ツール、期限、予算、資格情報の参照だけを渡す。論理操作 ID と同一入力の再送は同じ handle を返す。同じ key と異なる入力は拒否。 |
| Observe(handle, cursor) / Result | 連番イベント、進捗、heartbeat、終了理由、変更 SHA/diff、Artifact digest、外部参照、使用量と測定元を正規化する。欠測は unknown。遅延・重複・順序逆転を吸収し、engine 終了と契約判定を別フィールドにする。 |
| Cancel / Reconcile / Resume | Cancel は繰り返せる要求。終了確認前は cancel_requested。Controller は lease と世代番号で古い worker の公開を拒否する。再接続できる時は同じ handle を照合。継続非対応なら確認済み checkpoint から新 attempt を開始し、未確認の push・PR・課金は再送前に照合する。 |

受理した intent と状態を永続化してから配信し、同一 WP の retry は独立 attempt にする。外部 API が冪等性を提供しない操作は対象 ref、PR、既知の digest で照合し、判定不能なら operator 待ち。fallback 先にも同じ承認・予算・隔離条件を適用し、暗黙の権限拡大を防ぐ。

## 9. Contract / Verification / Human Gates

**Builder** は候補成果物を作る。**Critic** は固定された契約を読み、別主体・新規 checkout で独立 Contract Test を実行する。**Auditor** は契約版・Git SHA・検証器版・成果物・承認者の対応と証拠欠落を確認する。同じ LLM を使っても、資格情報、書込み先、プロセスを分ける。Builder に検証器・承認済みテスト・CI 判定・受入記録の更新権を与えない。契約改訂案の提出は可能とする。

Day 0 に変更前の最小 CI を採取し、既知の失敗と環境を固定する。独立検証は、保護された別 ref の検証定義を使い、候補 commit/digest を明示して実行する。候補側の CI 定義も検査対象に含める。条件別の **初回結果・再実行・最終結果**を保持し、入力・契約・環境変更後は新しい検査窓を開始する。共通回帰の証拠は同じ窓 ID を参照する。

自動 Pass は承認済み契約・再現可能な客観条件・必要証拠・操作権限が揃う場合に限る。失敗は修正可能範囲と予算内で再試行し、同型失敗2回／関連する統合修正3回を見直しの初期目安とする。回数と理由は IP で調整可。以後は境界をまたぐ原因を整理し、再計画・条件付き継続・中止を判断者に示す。RFC 採択、実装開始、受入条件や信頼境界の重要変更、予算増額、最終受入、公開・本番操作は対象版・範囲を指定した Human Gate または明示的委譲を要する。重要変更時は旧版、理由、影響、再検証対象を保持する。

**対象 OS 別の検証。** 受入条件に対象 OS と操作を指定する。たとえば「Windows と macOS の両方でファイルを開き、編集・保存し、再度開くと変更が残る」なら、独立した検証者が同一候補 SHA から作った各 OS 用成果物を対象環境にインストールして操作する。検証対象ごとに、要求した OS・CPU・SDK・デスクトップセッションと実際に使用した環境、成果物 digest、初回／再検証結果、ログを対応付け、Web で各対象の結果を確認できるようにする。共通テストやクロスビルドの成功だけで対象 OS の検査を Pass にしない。

必要なワーカーや対話セッションを確保できなければ、その検査を `Blocked` とし、Web の Human Gate に「対象 OS は未検証」と不足条件を表示する。対象 OS で再現した不具合は `Fail` として Builder に返し、修正後の候補 SHA を再検証する。必須の結果が揃うまで現行契約の合格を保留する。[Windows の可視 UI テストで必要な実行環境の例](https://learn.microsoft.com/en-us/azure/devops/pipelines/test/ui-testing-considerations)

**Web 経由の Human Gate。** バックエンドが承認要求を永続化し、判断者はブラウザで対象の Goal/WP、契約版、検証証拠、求められている操作を確認し、承認・差し戻し・却下を選べる。専用 Web UI と GitHub／Gitea の Issue 連携は、同じ承認要求と判断記録を使う。Issue 経由では、対象版・操作を指定した明示的な意思表示を受け付ける。Issue の close だけで承認扱いにしない。

ARUN は認証した判断者の権限、要求 ID、対象版、操作、期限を照合し、判断・理由・時刻・出典を Decision Log に一度だけ記録する。承認時は許可された遷移だけを進め、差し戻し時は該当工程に戻し、却下時は対象操作を停止する。最終受入では、承認要求を固定した組（承認済み契約版・候補 commit SHA・対象成果物の digest 一覧・検証記録 manifest の digest）に結び付け、ブラウザにも表示する。契約、候補、成果物、検証記録のいずれかが変わった時点で旧要求を失効させ、新しい組に対して要求を発行する。回答確定と状態遷移を一体として扱い、有効な要求と現在の組が一致することを検査する。旧要求への回答は履歴に残し、現候補の受入や後続操作を進めない。

## 10. Security / Identity / Sandbox

- **主体。** Goal ID は責任と予算、Agent ID は役割・主体、Execution ID は WP の1回の実行を表す。再試行は別 Execution ID とし親 attempt を残す。workload 用 credential broker が execution、repo、branch、操作、audience、期限に拘束した短命資格情報を払い出し、キャンセル時に失効・回収する。人の OAuth セッションをエンジンへ渡さない。
- **境界。** LocalSandbox は信頼済みローカル入力向け。別 worktree だけではホスト FS・ネットワーク・環境変数は隔離できない。信頼できない候補コードは専用コンテナ等で実行し、入力を read-only、出力を専用 volume、非 root、capability 削減、egress 既定拒否、資源・時間上限とする。K8s Job 化する場合は execution ごとの ServiceAccount・namespace/policy を適用し、拒否動作を実測する。境界が強制できないバックエンドへの自動降格は禁止。
- **デスクトップワーカー。** GUI 操作が必要な工程には専用のテスト用セッションと作業領域を割り当てる。開発者の日常セッションや配布用の署名鍵を渡さず、Builder と独立検証者の資格情報を分ける。
- **入力。** Issue/PR 本文、repo 指示ファイル、Memory、MCP 応答は由来・取得版付きの作業データ。権限・契約を上書きできない。信頼する policy は保護された管理元から取得する。MCP は server/tool/引数・到達先を allowlist 化し、子プロセスへ渡す環境変数を限定。Secret は参照で渡し、ログ・証拠の保存前に秘匿し、元値へのアクセスと保存期限を制御する。[現行 MCP 設定](https://github.com/hakobune8/arun/blob/2b854af/docs/configuration.md) · [現行 redactor](https://github.com/hakobune8/arun/blob/2b854af/internal/safety/redactor.go#L45-L58)
- **Supply chain。** リリース候補を commit、依存 lock、ビルド環境、SBOM、Artifact digest、署名主体に結び、配備時に署名を確認する。リリース・ロールバックは対象環境・旧新 digest・承認・実行者・実測 health を別イベントで残す。Production 前に無害な環境で署名不一致の拒否と復旧を検証する。

## 11. Model Routing / Cost Control

ローカルは Native、ローカル証拠ストア、既存のモデル接続から開始する。分散環境では LiteLLM がモデル接続と endpoint routing、vLLM が任意の open-weight 推論、Kubernetes/Harvester が実行資源、GPU pool が割当・待ち行列と容量を担う。Qdrant は承認済み知識の検索、MinIO は証拠・成果物の保管、GitHub Actions は CI/CD と独立検証の実行先として選べる。ARUN は配置制約、支出上限、実行可否、結果の採否を所有する。各サービスは差し替え可能とする。[Software Factory Unit 参照構成](https://github.com/hakobune8/software-factory-initiative/blob/bf3ffd0c11c5fdd51178d7d32b7f5a6d55448419/reference/SFU-v1.0/specification/software-factory-unit-v1.0-reference-spec.md)

主要指標 **Cost per Verified Task** は、同じ期間・契約難度・品質閾値の集団で「全 attempt の推論・GPU・CI・独立検証費の合計 ÷ 独立検証に合格したユニーク WP 数」。失敗・再試行・fallback も分子に含める。外部 API は token 単価、自前推論は配賦 GPU 時間×単価を基本とし同じ推論を二重課金しない。成功ゼロは算出不能と件数、欠測は unknown と被覆率を表示。品質、初回合格率、最終成功率、再試行率、p95 所要時間を併記し、費用だけで品質閾値を下げない。

ルータはデータ持出し、能力、品質下限、期限を先に適用し、候補内で予測費用を比較する。開始前に Goal 予算から WP の token・時間・GPU 枠を予約し、終了時に実績精算する。残額不足、容量不足、費用不明時は待機・明示上限付き実行・人間判断を policy で選ぶ。どの preset が有利か、GPU アイドル費をどう配賦するかは実測待ち。

## 12. Evidence / Audit / Decision Log

判定には Goal/Phase/WP/Execution ID、条件 ID、契約・policy・検証器の版、actor・時刻・操作、入力・環境・成果物 digest、check run ID、初回/再検証、費用・由来を持つ manifest を添える。Decision Log は判断者・委譲元、対象版、選択肢、採否の理由、条件・期限を追記式で結ぶ。訂正は旧決定を参照する新イベントとする。監査用ログにはアクセス分離、証拠には照合可能な digest と保持・削除方針を設ける。削除後も残せる最小 metadata と保持期間は要合意。

Git は **開始時の repo/branch/HEAD と未追跡入力を含む差分 digest → 検証対象と同じ commit SHA → 許可された push 先 remote/ref・送信 SHA・時刻・結果 → remote を読み直した実 SHA と時刻**を区別する。remote が動いた時は一致を主張せず、再統合・影響再検証へ戻す。ローカル完結の Goal はその所在と保全条件を記録する。配布・配備が対象なら実 Artifact digest と到達先の検証を別途要する。

## 13. Migration / Compatibility

1. **併設する場合。** 移行手段の一案として、既存の unversioned API、CLI の run/orchestrate、Web UI の既存 run 表示・データ読込を利用できる期間を設け、RDAD は opt-in API/CLI/UI と版付きの別ストアで試せる。旧 run ID は参照リンクとして保存。UI では legacy completed、独立検証合格、正式受入を区別する。[API](https://github.com/hakobune8/arun/blob/2b854af/docs/api.md) · [現行エンドポイント](https://github.com/hakobune8/arun/blob/2b854af/internal/server/server.go#L137-L144)
2. **移行。** 旧データをスナップショット化し、read-only import/dry-run で件数、ID、digest、未知フィールド、履歴欠落を照合する。承認や検証証拠がないレコードは legacy として参照する。進行中 run は開始時の controller に固定し、二重配信を防ぐ。限定 repo から有効化する。
3. **ロールバック。** 新規 RDAD 受付を止め、実行中の lease・副作用を照合して drain/停止。新ストアと監査証拠を保存し、旧 API/CLI/UI とリリースへ戻す。新しい未完了 WP は保留として引き渡す。旧版が新状態を上書きしないことと、復元後の件数・digest を試験する。
4. **破壊的変更と採番。** 必要な v1 互換性の変更は 2.0 の設計上の選択肢とする。候補は終了状態を実行終了・検証合格・正式受入に分ける API 変更、既存自動化への承認の必須化、旧 CLI・永続形式の廃止。採用する変更ごとに、理由、影響する利用者と呼出元、旧データの読み方、移行期間・手順、復旧試験を記録する。個々の変更と 2.0 採番はレビューで判断する。併設可能な範囲では 1.x の opt-in preview で先行検証できる。

## 14. Alternatives / Trade-offs

| 案 | 利点・代償・採用判断 |
|---|---|
| ① 既存 ARUN に Control Plane を追加 | 既存 UI、認証、GitHub、運用経路を使って小さく試せる。既存 server に全責務が集中する危険があるため、状態遷移と Adapter を独立契約にする。**開始案として推奨。** |
| ② 既存 Runtime を Execution Plane として分離 | エンジン交換・障害隔離に適する。初手から別サービス化すると認証、配送、重複処理の負担が増える。①の内部で論理分離を先行し、Pilot でプロセス境界を検証する。 |
| ③ 新 Control Plane へ段階移行 | 可用性や多拠点運用を独立に設計できる一方、二重状態・同期・移行の費用が大きい。既存サービスで隔離や可用性目標を満たせない証拠が出た時に再検討する。 |

## 15. Milestones / Acceptance Criteria

いずれも**次の Human Gate 以降の提案**。各段階で合否、根拠、残リスク、次の許可範囲を判断者が記録する。

| 段階 | 範囲 | 受入条件 |
|---|---|---|
| MVP | 単一 repo、1 Goal/Phase・逐次 WP、Native Adapter、別主体の検証、固定契約、予算上限、ローカル証拠、Web 経由の Human Gate 1経路、再起動照合。Git 同期は許可された対象のみ。 | 再現用 WP の初回 Fail→修正後 Pass が別記録。Builder の条件書換えを拒否。再起動後も同じ操作を重複実行せず、証拠から同じ SHA を独立再検証できる。最終受入は承認待ちで停止し、判断者がブラウザだけで証拠を閲覧し、承認・差し戻し・却下できることを各ケースで確認する。同じ契約の下で候補 A の承認画面を開いたまま B に更新し、A への回答とその再配送で B が受け入れられず、新しい要求を待つことを確認する。候補 SHA が同一でも、成果物または検証記録の digest が変われば同じ結果を要する。維持対象の旧 CLI/API は smoke で、変更対象は移行・旧履歴参照・復旧の試験で確認する。 |
| Pilot | 限定 repo、Native と外部 Adapter **1種**、Windows または macOS の隔離ワーカー **1環境**、少数の並列 WP、任意の実モデルと CI。 | 版固定した同一契約を両 Adapter で検証できる。能力不足・取消・費用上限・remote 不一致・worker 消失で規定通り停止/回復する。監査と費用を WP 単位で復元でき、既存方式との品質・費用・欠測を比較できる。 |
| Production Readiness | 運用者と SLO・保持・予算を合意し、鍵管理、署名、復元、段階展開と rollback を検証する。 | 権限失効・境界・署名不一致の拒否、backup 復元後の件数/digest、制御された rollback 後の health と証拠を独立確認。運用者が runbook で再現し、互換性とリリース判断を別途承認する。 |

**ARUN 自身への適用を確認する条件**

- **MVP** では、ARUN 2.0 の開発 WP を1件選び、使用した RDAD の版、承認済み契約、初回検証、必要な再試行、Web での判断、Closeout までを第三者が辿れることを確認する。
- **Pilot** では、独立検証を通った Controller で後続の開発 WP を進め、承認境界での停止・再開と引継ぎを確認する。Closeout では §7.2 の観測結果と、RDAD 改善を提案する根拠または見送る理由をレビューする。

**デスクトップ開発の受入条件**

- **MVP** では WP 単位で必要な OS・SDK・GUI 条件を宣言できることを確認する。登録済みワーカーが条件を満たさないケースで、対象の処理が起動せず、ブラウザに対象 OS・不足条件・未検証の状態が表示されることを試験する。実機接続は Pilot で扱う。
- **Pilot** では上記の1環境で、小さなアプリの「共通テストは成功、対象 OS での起動は失敗」を独立検証で検出する。Builder が対象 OS で再現・修正し、検証者が修正後の成果物を新しい作業環境で起動する。初回失敗と再検証合格をそれぞれの SHA・digest に結び、Web で確認できることを受入条件とする。

最小製品が所有するのは契約・許可・検証・再開の意味である。全エンジン対応、Harvester/GPU 導入、多クラスタ HA、自動最適化ルーティング、高度な可視化は v2.x 以降に延期できる。実運用のリスクに応じた隔離・認証・復旧は、対象環境への展開条件とする。

## 16. Risks / Open Questions

- **権限と正本。** 保護された契約の管理者、最終受入の委譲・失効・緊急ロールバックの判断者を誰にするか。MVP の入口を ARUN Web UI、GitHub Issue、Gitea Issue のどれにするか。選定した入口で、判断者を ARUN の承認権限とどう対応付けるか。
- **障害と隔離。** Adapter 側の resume/cancel・利用量取得に能力差がある。外部書込み直後の切断、split-brain、候補コードが動く CI と secret の分離を Pilot で確認する。
- **保存と判断コスト。** Decision Log の実装、保持期限、機密証拠を参照できる役割、GPU 原価配賦、品質下限と傾向を評価できる試行数を決める。記録負担は小さな WP で計測する。
- **採択後の Human Gate。** PD で最初の Web 承認経路、verifier と承認者、試験 repo・費用・許可操作を具体化する。Contract Gate では対象 PD の版と IP に進める範囲を判断し、実装開始は Plan Gate で別途判断する。2.0 採番、外部エンジンの製品選定、本番展開は後続判断とする。

## 17. Related Issues / References

調査時点の既存 Open Issue は12件。open/closed の本文・題名と main の設計文書を確認し、同じ ARUN 2.0 親 RFC は見つからなかった。下記は独立した既存作業であり、この RFC によって完了・統合・再割当を行うものではない。

| 既存 Issue（調査時 Open） | この RFC で使うもの・境界 |
|---|---|
| #350、#351 | #350 は実績ある preset・シナリオのリリース判定化、#351 は必須チェック・Chart 配布・デプロイ・rollback 証拠。Production の入力として再利用する。 |
| #357、#358 | #357 の実 LLM smoke と #358 の preset 比較を Pilot に利用する。シナリオ実装は既存。継続的な運用結果、独立検証済み WP あたりの原価、外部 Adapter の適合性は別に測る。 |
| #359、#349 | 3スプリントと複数 repo・cluster の評価は長期実行・回復の比較対象。スクラムの sprint と RDAD の Phase/WP は独立に対応付ける。 |
| #431 | brief、UI、実動作、最終報告の不一致は独立 Contract Test の具体例。現行のタイトル照合等を再利用し、意味の一致をどう判断するかは元 Issue で追う。 |
| #355、#356、#348、#360、#361 | 通知と保存期間は運用回帰に活用する。改名、UI 改善、ブランドは既存の作業範囲を維持する。 |

規範参照は [RDAD v0.3 指定原典](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/RDAD-v0.3.md) と [Practice Template 指定版](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/e5126b8a27037dea1e148bee8009efe7a93d993e/RDAD-v0.3-practice-template.md)。ARUN 固有の状態名、Adapter 操作、コスト指標、マイルストーンは本 RFC の設計提案である。
