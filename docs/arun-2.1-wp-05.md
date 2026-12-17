# ARUN 2.1 WP-05　Linux Native の割当境界と検証記録

2026-12-17 JST。基点 `ab4fbc46ee7d87661c63f901b02fad04005d3dd7` と本 PR の差分。[RFC v0.4 R6](arun-2.1-rfc.md)・[PD v0.2 C4](arun-2.1-pd.md)・[IP v0.2 V-05](arun-2.1-ip-v0.2.md) を適用する。[担当と検証経路](https://github.com/hakobune8/arun/issues/474#issuecomment-7396713095) を継続。今回は候補作成側のローカル検証まで。

## AC-09　実行条件から結果確定まで

| 段階 | 判断者・実装 | 入力と失敗時の扱い |
| --- | --- | --- |
| 開始 | 所管者の承認を [authorizeInitialStart](../internal/server/rdad_initial_start.go) で照合 | 現行のプロジェクト世代、承認版、保護設定のダイジェスト、操作、期限、予算を確認。[SupportsNativeTargets](../internal/rdad/native_assignment.go) が対応外を検出した場合は理由付き HTTP 409。開始許可と案件の紐付けを保存しない。再開時も activeInitialStart で確認。 |
| 実行許可 | [Controller.preflight](../internal/rdad/controller.go) と [rdadController](../internal/server/rdad.go) | 現行 Plan のハッシュ、承認済み改訂、currentContract の版・対象 OS、能力、検証鍵を照合。登録履歴の LegacyProjectID に結び付いた現役世代と、存在するモデル・保管の世代指定を照合する。静的登録は専用 ID を維持し、保管有効時は世代1。単独 grant は既存の Plan 境界を維持する。 |
| 割当 | Controller.run と [controlLocked](../internal/rdad/execution.go) | 初回は承認基点、修正は直前候補、同一改訂の再割当は同じ基点。[snapshot](../internal/rdad/store.go) でも検査する。依存証拠・予約上限・枠を確認してから writer ロック内で Attempt、予約、`reserve_and_dispatch` を一括保存。Controller.Start の操作記録は Phase の受付であり、実行ごとの許可と割当はこの保存で成立する。 |
| 配送 | Controller.advance、CheckDispatch、[codexMailbox と NativeReceiver](../internal/server/rdad.go) | 2.0 の engine 省略は既定の Native。worker 指定がなければ組込みの Build を使う。登録式は OS・識別子・隔離能力・バイナリ・期限を確認し、保存済み予約とジョブ全体を再照合する。契約ダイジェスト、基点、実行 ID、実行世代の不一致では配送しない。 |
| 取消・停止 | Controller.CancelExecution、実行側、[recordObservation](../internal/rdad/execution.go) | 取消要求後も終結・利用量の観測を続ける。登録式では未終結のまま同一枠を再割当しない。従来の同期ローカル置換では旧世代の予約と遅延精算を維持。旧世代の応答で現候補を更新しない。停止不明・計測不足時は予約を残し、運用担当が実行ハンドルと台帳を照合する。 |
| 成果と判断 | [verifylink.Client](../internal/rdad/verifylink/client.go)、Controller.verifyWithSeat・completeReceipt、判断者 | 終結と候補を記録し、独立検証経路では固定公開鍵による署名、ジョブ、候補、契約版とハッシュ、実行・試行、対象 OS、条件別結果を確認。応答待ちでは候補を維持し、世代失効や不一致時は判断へ進めない。検証成功後の承認は別操作。署名形式、既存のローカル検証、保存形式を変更しない。 |

**OS と容量の区別**　対象は Linux。登録情報が一致しても Darwin・Windows を許可しない。Linux を検証対象に固定して独立検証器を指定する従来のローカル `build-os` はビルド元の指定。ブラウザー占有、予算不足、停止未確認は個別の理由を維持する。

単一 writer の Phase 内では Native を同時に1枠とし、他 WP の未終結 Attempt から使用中かを判定する。空きがなければ `native_capacity` と `waiting for Native capacity` を記録し、予約を増やさない。再起動時も保存済み状態から判定し、終結後は [DriveGranted](../internal/rdad/drive.go) と Pump で再照合する。プロジェクト間の共有枠・複製時の排他・容量実測は WP-06 へ引き継ぐ。

## AC-10　合成ケースと再現

Darwin arm64、Go 1.25.6。外部接続用環境変数を渡さず、一時リポジトリと合成 grant を使う。

```sh
go test -race -count=1 -v ./internal/rdad ./internal/server -run '^Test(NativeAssignment.*|RDADNativeAssignment.*|RDADArchiveNativeGateAndRestore|RDADRegisteredNativeSelection)$'
go test -count=1 ./internal/rdad/verifylink -run '^TestReceiptRequiresPinnedSignerAndExactJob$'
go test -count=1 ./...
```

| 観測点 | 初回と再実行 |
| --- | --- |
| [対応外入力](../internal/rdad/native_assignment_test.go) と [開始許可](../internal/server/rdad_initial_planning_test.go) | 変更前は模擬登録の Windows・Darwin で各1件割当、3単位予約。変更後は両方で OS を含む理由、許可・Attempt・予約・投入が各0。Windows の HTTP 試験でも開始許可0、案件の紐付けと Phase 作成なし。 |
| 枠と再起動 | 変更前のブラウザー併用時は2件投入、6単位予約。変更後は直列・ブラウザー併用とも1件、3単位。再起動と未終結時の再割当で追加0。終結後に次の WP を1回だけ投入。 |
| 失効と改変 | 登録世代1に対する保管世代2でキュー投入0。配送時の世代・基点・契約差替え、保存基点の改変、検証中の世代失効、別署名者と別ジョブを拒否。 |
| [Linux 契約の正常系](../internal/server/rdad_native_assignment_test.go) | 既定 Native で割当・終結・検証各1件、精算1、予約残0。判断待ち1件。署名付き証拠を再読込。候補とマニフェストの SHA は試験ログに出力。 |
| 回帰 | 全体初回でホスト OS を対象とした Fixture と停止未確認の理由に回帰。合成契約を Linux に揃え、既存の[別プロセス署名 Fixture](../internal/rdad/rdadtest/signedfixture/signer.go) を共用。複数条件を製品と同順に整列し、停止未確認を容量より優先して再検査。 |

Mac では組込み Native の隔離ビルドと Git、署名検査を実行し、別プロセスで Linux の結果メタデータを合成する。登録式の転送は模擬。候補作成者が用意した試験であり、実 Linux の V-05 判定は保留。

## 引継ぎ

- 検証担当は承認後に候補 SHA と隔離 Linux の worker・検証器・鍵・実行枠を固定し、[TestRDADNativeQueueFromInitialGates](../internal/server/rdad_native_queue_test.go) で開始から割当、終結、署名付き結果、判断までを確認する。対応外と正常を初回各1件以上、理由・件数・署名・再試行・撤去とともに記録する。保管・復元は [V-01 の共有証拠](https://github.com/hakobune8/arun/issues/474#issuecomment-7404267796) を参照する。
- 将来の worker 接続では、設計担当が登録・配送時の相互認証、資格の更新と失効、取消の到達確認、通信断後の停止証明、重複配送と遅延結果の照合を検討する。変更候補は nativeTarget、ExecutionAdapter、NativeReceiver、WorkerObservation、verifylink。運用担当と隔離、鍵の管理、配備、復旧を確認する。Mac／Windows の API・通信・資格・常駐・配備・実機試験は未決定。
