# ARUN 2.0 MVP 予備設計と Contract Gate

**PD-01 r2 · Contract Gate 承認済み**　2026-11-26

対象は単一 repo・単一 Phase の MVP。基準は [採択済み RFC-458-r1](arun-2.0-rfc.md)（[親 Issue #458](https://github.com/hakobune8/arun/issues/458)）、開発ブランチは `develop/2.0`、コード調査基点は `2b854af974d81ee1d57db6363e250a7e6ded3c01`。運用規約は [RDAD v0.3 §2.2、§11](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/a8ee6d4021e58bbd8c74371ac20eac2db5964e57/RDAD-v0.3.md) と [Practice Template](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/e5126b8a27037dea1e148bee8009efe7a93d993e/RDAD-v0.3-practice-template.md) に固定する。

## 1. この Gate で決めること

既存のバックエンドに RDAD Controller を追加し、Native Adapter で最初の WP を実行する。ここで判断するのは下記 C1–C6 の契約と、これに沿って IP（実装計画）を作成してよいかである。実装開始、GitHub への書込み、本番利用、追加予算は後続の操作別判断とする。

| 設計判断 | MVP の推奨と理由 |
|---|---|
| Human Gate の入口 | **ARUN Web UI の承認画面を1経路**とする。既存のブラウザ認証を入口に使え、対象版と証拠を同じ画面で確認できる。GitHub／Gitea Issue は後から同じ判断契約を呼べる。初回の自己適用では、画面の完成までは親 RFC §7.1 の既存 Web 承認手順と担当者の記録を使う。製品の受入試験では実際の Web UI を通す。 |
| 実行・保管 | 単一 Controller、版付きローカル状態、ローカル証拠、逐次 WP から始める。状態遷移・判断・副作用の実行意図を原子的に保存できる仕組みを選ぶ。SDK、DB 製品、キュー形式は契約で拘束しない。 |
| 最初の試験 | 使い捨てローカル repo、Native Adapter、決定的な fixture、ローカルの bare remote を使用。外部推論・公開・本番 credential は不要。クラスタ、実モデルへの課金、Windows／macOS 実機は Pilot で個別承認する。 |
| 主体 | Builder は候補を書く。独立 verifier は読取り専用の候補と保護されたテストを受け取り、検証専用領域に証拠を書く。人間の判断者は承認要求の対象と操作について許可された主体。具体的な担当者と委譲・期限は Kickoff／Plan Gate で記名する。 |

## 2. Brownfield の影響範囲

| 現行実装と根拠 | 変更後の境界 | 回帰として残すもの |
|---|---|---|
| [Runtime](../internal/runtime/runtime.go) の Review エラー経路でも completed になり得る。[既存テスト](../internal/runtime/runtime_test.go) の `TestRuntime_RunCompletesWhenReviewReturnsError` | 旧 run の終了は Native 結果。検証と受入は Controller が別に記録 | 旧 API/CLI/UI は旧履歴を読める。既存 fixture に承認を補わない |
| [Quality Gate](../internal/orchestrator/quality_gate.go) は作業木内のファイル・コマンドを評価。[既存テスト](../internal/orchestrator/orchestrator_test.go) の `TestFrontendQualityGateFailsForProductConceptDrift` | 検査手段は再利用。契約・テスト定義を保護し、独立環境で同じ SHA を評価 | 現行の生成物チェックと、必須の検証が未実施のケースを区別 |
| [Server](../internal/server/server.go) は source Issue close の承認、起動時の interrupted 記録、push 前の lease 照合を持つ。[既存テスト](../internal/server/server_test.go) の `TestServer_ReconcileInterruptedOrchestrationsMarksStaleRunningRecords`、`TestGitPushHeadUsesExplicitRemoteLease` | RDAD の判断と既存の Issue close は別操作。外部副作用は実行意図と実状態を照合。push が契約対象なら push 後にも remote ref を読む | 旧 run の復旧表示、旧 Issue close の認可、他者 ref を上書きしない公開 |
| [既存 Web 認証](../internal/server/auth.go) の `requireAuth` は認証無効時に匿名の通過を許す | RDAD の判断受付は認証済み主体と対象操作について有効な判断権限（オーナーの権限または明示的な委譲）を必須にする。未構成・期限切れ・権限取消済みなら承認待ちを維持する | テスト用の認証済み主体で UI の正規経路を通し、匿名の承認要求が拒否されることも確認 |
| [CI](../.github/workflows/ci.yml) は `main` への push と `main` 宛て PR が対象 | `develop/2.0` 統合用の Day 0 検証経路・必須チェックと保護された検証元を IP に明記 | 最初の機能変更の前に、開発ブランチ宛ての試験 PR または同等の承認済み経路で対象 SHA の build/test 証拠を採取。リリース・配布 workflow を起動対象に含めない |

## 3. コンポーネント契約

| ID・責務／所有者 | 入力 → 出力・成功条件 | 異常・回復と検査方法 |
|---|---|---|
| **C1 Workflow / Policy**。Controller が Goal・Phase・WP、版、操作権限、現在の状態を所有 | 採択済み契約、許可された IP、満たした依存 → ready。許可範囲の実行と再試行だけを進める。検証・人間判断・実行終了を別状態で表示 | 前提不足は Blocked、実行した検査の不合格は Fail、判断者が必要なら承認待ち。同じ WP で期限切れと予算超過を入力し、後続実行が増えないことを照合 |
| **C2 Dispatch / Engine**。Scheduler が割当と lease、Adapter が実行 handle を所有 | 工程ごとの OS/SDK/GUI・隔離・許可ツール、base SHA、attempt と予算 → 適合 worker と handle。同じ開始操作と同じ入力なら同じ handle。同一キーで入力が違えば拒否 | 対象環境がなければ未検証として停止し、不足条件を Web 表示。切断時は新世代で照合。公開は broker が現世代でのみ実行し、旧 worker に直接書ける credential を渡さない。期限切れ worker の公開拒否、再配信時の二重起動防止を試験 |
| **C3 Contract / Verification**。契約管理者が基準、独立 verifier が検証結果を所有 | 承認済み契約、保護された検証器、候補 SHA、必要なターゲット → 各条件の初回・再検証結果、各成果物 digest、実環境を記した manifest。必須条件が全て合格した候補だけ verified | Builder にテスト・承認記録の書換権を渡さない。初回失敗を保存し、修正後は新しい検査窓に記録。別 OS での成功、空の検査、証拠欠損を合格に数えない |
| **C4 Web / Approval**。人間が判断し、Controller が受付・失効・遷移を所有 | 認証済み回答、request ID、対象、操作、期限 → 許可・差戻し・却下の決定を一度だけ記録。最終受入の対象は §4 の組に一致する必要がある | 無権限・古い対象・失効・矛盾する再回答は遷移しない。差戻しは該当工程へ、却下は対象操作停止へ。二つのタブ、回答の再送、契約が同じ A→B の順序逆転を検査 |
| **C5 Evidence / Recovery**。Controller が決定と副作用の実行意図、verifier が証拠を所有 | 状態更新と決定・実行意図を同じ永続化境界で確定。監査には主体・時刻・操作・理由・条件 ID・対象を残し、用途に応じて証拠を参照 | 再起動時は engine、Git ref、既知の副作用を照合してから再送。成否不明は保留。ローカル bare remote で push 直後の停止を再現し、意図した SHA と実 remote ref を読み比べる |
| **C6 Budget / Trust**。Policy が権限上限、予算台帳が予約・精算を所有 | 許可済み操作について実行時間・token 等の上限を開始前に予約する。外部アクセスは別途認可する。再試行も同じ Goal に集計。決定的な fixture は外部費用ゼロを明示 | 上限超過は停止。欠測は unknown。repo 指示、MCP 応答、候補コードから権限・予算・契約を書き換えられないことを検査。ログは credential を除去し証拠の閲覧権を分ける |

### 切断・再送・権限境界の扱い

- **割当と取消（C1/C2/C5）。** Controller は現在の Execution ID・lease 世代・入力版に一致する通知だけを、候補・状態・承認要求の更新に使う。再割当後に届いた旧 worker の成功は旧 attempt の観測履歴に残す。取消要求を受理した時点で後続の割当・公開を止め、終了確認までは `cancel_requested` とする。既に発行済みの副作用は完了・未完了を照合して記録する。
- **予算（C5/C6）。** 操作 ID ごとの実行意図と attempt の予約を一度だけ永続化してから起動する。使用量確定時に一度だけ精算し、未使用分を解放する。開始・課金の成否が不明なら予約を保持して照合し、使える残高には戻さない。新しい試行には別の予約が必要で、残高不足なら停止する。予算増額は Web の判断対象とする。
- **独立検証（C3/C6）。** 候補コード・そのテストの実行主体は、正式な証拠の書込み先や verifier の資格情報にアクセスできない。保護された収集処理が固定テストの結果を観測し、対象・成果物 digest と対応させて manifest を確定する。候補が出力した「Pass」や manifest は診断資料として扱う。必要な隔離を提供できない worker では対象検証を Blocked とする。
- **反復の上限（C1）。** 失敗履歴を再起動後も引き継ぎ、IP で決めた Bounded Iteration の見直し条件に達した時点で自動再試行を止める。原因・影響と選択肢を提示し、継続には必要な再計画・承認を得る。

## 4. 承認対象と状態遷移

RFC/PD の承認要求には文書版と本文 digest、実装開始には契約・IP の版と許可対象の WP/操作、最終受入には以下の組を用いる。設計だけの Goal に存在しない実行 ID やビルド成果物を要求しない。

```text
受入対象 = (承認済み契約版, 候補 commit SHA, 対象別成果物 digest の集合, 独立検証 manifest digest)
承認要求 = (request ID, Goal/Phase/WP, 受入対象, 許可する操作, 判断者の権限範囲, 期限)
```

要求生成時に組を固定し、Web で成果物・条件別結果とともに提示する。回答時には、認可、現行 request ID、未決状態、期限、対象の組を同じ状態更新内で照合する。A の受入後に B が生まれた場合、A の正式記録は保持し、B は再検証・新規承認へ進む。既に差し替わった A への遅延回答は B を進めない。同じ回答の再配送は閲覧権限を確認して記録済みの結果を返し、新たな権限行使を発生させない。表示名・ファイル順に依存しない対象識別と digest 算出を IP の fixture で固定する。

## 5. 最小 E2E と設計証拠

| ID | 準備・操作 | 観測すべき結果 |
|---|---|---|
| **E1** 契約から受入まで | 1 WP で初回検査を失敗させ、修正後 A を独立検証。Web で証拠を読んで判断 | 初回 Fail と再検証 Pass を別々に再現。承認前は待機。正当な A の承認だけが A を accepted にし、同じ回答を再送しても決定は1回。差戻し・却下は別ケースで確認 |
| **E2** A/B の競合 | A の承認画面を開いたまま同一契約で B を登録し、A の回答を再配送。候補 SHA を維持して成果物だけ、検証 manifest だけを替えるケースも試す | A の要求は失効し、変更された各候補は新しい要求待ち。匿名・委譲取消済みの actor、期限切れ、並行回答でも誤った対象への受入・公開はゼロ |
| **E3** 再起動と副作用 | 開始受理後、push 後応答前、承認保存後応答前にそれぞれ停止。旧 worker も遅れて応答 | 再送で handle・予算予約・精算・承認・公開が重複しない。再割当後の旧 worker の成功で現候補・状態・承認要求は変わらない。取消直後の再起動でも終了確認まで追跡し、成否不明なら予約を保持して自動再送を止める |
| **E4** 境界と互換 | Windows GUI 必須・適合 worker なし、Builder の条件更新、候補からの証拠書込み、残高不足での再試行、同型失敗の反復、旧 completed の読込を各々試す | Web に対象未検証と不足条件、契約・証拠への書込み拒否、予算停止・反復停止の理由、legacy completed を表示。いずれも accepted へ進まない |

**MVP の自己適用証拠。** E1–E4 の決定的な fixture に加え、ARUN 2.0 自身の開発 WP を1件選ぶ。第三者が、採用した RDAD 版 → 承認済み契約 → 初回検証と実際に生じた再試行 → Web 判断 → Closeout を証拠から辿れることを MVP 受入時に確認する。初回で通った場合もその結果を保存する。待機・介入・記録の負担を Closeout に残す。RDAD の改善候補は対象条項・根拠・反例・次回の評価方法とともに検討する。現行契約の改訂は別判断とする。

## 6. Contract Gate の点検結果

点検対象はこの PD の設計内容。以下は RDAD §2.2 の8項目に対する設計上の根拠で、E1–E4 は IP で実行可能にする試験仕様である。

| RDAD 点検項目 | 判定の根拠 |
|---|---|
| 責務・所有データ | C1–C6 に正本と書込み主体を指定 |
| 入出力・状態遷移・成否 | §3–4、承認待ちと Blocked/Fail、差戻し・却下・失効を区別 |
| 重大な異常・再試行・復旧 | C2/C4/C5、E2/E3 で二重処理・遅延回答・未確定な副作用を扱う |
| 契約検証方法 | E1–E4 に操作と期待結果を対応付け |
| 最低限の E2E | E1 が正常系と修正ループ、E2 が今回の承認条件の回帰を担う |
| 複雑性・互換の範囲 | 単一 Controller/Native/逐次 WP/Web 1経路。旧履歴を正式受入に変換しない |
| Brownfield の影響と fixture | §2 のコード・既存テスト、§3–5 の新しい境界ケース |
| 信頼境界・認証認可・データ保護 | C2–C6、資格情報分離、保護 ref、操作別認可、証拠 ACL |

r2 のセルフレビューでは、再割当・取消後の遅延通知、成否不明の予算予約、認証無効時の Web 判断、候補からの証拠書込みを条件に加えた。MVP の自己適用は実際の開発 WP で確かめる。

**Gate 判定は「承認」。** 2026-11-26、本チャットで依頼者が「PD-01 r2のcontract gate承認します。次はIP策定をお願いします」と明示した。判断対象はコミット `c7381e587e45315b49f7136144744eca8ad1f1da` の本ファイル全体（SHA-256 `f639f7bcd6ea21f2bd8fed82eb48b97c58b2e4be865015f6c32f4204bfb06551`）に記載した C1–C6 と E1–E4。この digest は判断記録を追記する前の承認対象を識別する。許可範囲は IP 策定まで。実装開始は [IP-01 の Plan Gate](arun-2.0-implementation-plan.md) で別途判断する。
