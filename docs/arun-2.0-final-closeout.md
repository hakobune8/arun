# RDAD handoff

Format version: 1
RDAD version: 0.4+d9eafbbbbf86c76a125555b9c2eb214dbbe736f2

## Goal

Linux/Web の ARUN 2.0 を同じ版の実装・配布物・稼働証拠で受け入れる。Final Phase は [#463](https://github.com/hakobune8/arun/issues/463)、全体の受入と `main` 統合は [#458](https://github.com/hakobune8/arun/issues/458) で記録する。この文書は受入と引継ぎの暫定記録で、判断と証拠の正本は各 Issue に置く。

## Scope

対象は RDAD v0.4 正式仕様、組み込み Native、複数プロジェクトの Web UI、Helm、Rancher Desktop と運用クラスタ、両環境からの LiteLLM。外部エンジンは 2.1 以降、Windows・macOS のネイティブアプリ実証は後続の判断に引き継ぐ。復旧は 2.0 内で扱う。 [Final の採択範囲](https://github.com/hakobune8/arun/issues/463)

## Baseline

MVP・Pilot と Linux/Web Beta は受入済み。Pilot は `6ea639f`、Beta は `e4068e6`（`2.0.0-beta.2`）。Final は `develop/arun-2.0` の `a4d11de` から着手。先行候補の結果は、その候補 SHA と環境を付けて参照する。変更の影響を受ける検証と承認は受入候補で取り直す。 [Pilot の記録](arun-2.0.md)・[Beta の受入記録](https://github.com/hakobune8/arun/issues/460)

## Authority

オーナーが対象版・条件・範囲を指定して採択、受入、配布・本番適用を判断する。実装者は候補を作り、独立検証者が保護された契約・入力と候補を照合し、運用者が配備・復元と資格・台帳を確認する。外部操作、マージ、配布・本番適用の許可は、それぞれの判断記録を参照する。 [RDAD v0.4 正式仕様 §11](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-v0-4-md)

## Gates

- Final RFC v0.2（F1〜F7）を採択済み。PD v0.2（`d325cba`）と IP v0.2（`57fa3c6`）は承認済み。後続の設計・実装計画の追補は #463 の版別判断を参照する。
- 採択済みの条件や再現方法を変更する場合は、元の記録・影響・代替証拠を示してオーナー判断を記録する。発行前に、候補の最終 CI、署名、配備・復元、独立検証と受入の対象版を照合する。 [Final の判断記録](https://github.com/hakobune8/arun/issues/463)・[実装計画](arun-2.0-final-ip.md)

## Evidence

| 条件 | #463 に残す照合結果 |
| --- | --- |
| F1　RDAD／Native | 代表 WP、権限、各 Gate、停止と再開、独立検証、成果物の判断を実行 ID と候補 SHA で結ぶ。 |
| F2　Helm | 版、ソース SHA、chart と OCI の digest、署名者、SBOM、配布物の照合と不一致の拒否を記録する。 |
| F3　両クラスタ | Rancher Desktop と運用環境の Helm・復元・資格失効の証拠を残す。運用の正式版 `2.0.0` は Pod の実イメージと版、公開 HTTPS、実ログイン、永続領域と再起動で確認する。 |
| F4　LiteLLM | 両環境の実行 ID、予約・精算、測定範囲と欠測を対応付ける。Pilot 総原価の欠測と Final の計測可能範囲を併記する。 |
| F5　起点 Issue | 許可されたリポジトリ、既存 Issue の読取、新規起票、紐付け解除の結果を記録する。 |
| F6　Web UI | PC 幅・モバイル幅の次の行動と本人操作、誤対象と旧版の判断の拒否を記録する。 |
| F7　文書と引継ぎ | [README](../README.md) の導入入口、手順・画像・資料の対象版、[八項目の引継ぎ](arun-2.0-handoff.md) の再現を照合する。 |

条件ごとに合否・未確認、対象版、環境、独立検証者、証拠と再現入口を記録する。初回失敗・再試験・決定履歴は元の版の記録から辿り、公開記録には参照先と公開できる識別子を載せる。保護証拠は保持先・期限・アクセスを運用者が管理する。

## Repository

`hakobune8/arun` の実装は [#465](https://github.com/hakobune8/arun/pull/465) で `develop/arun-2.0` に統合し、[親 PR #462](https://github.com/hakobune8/arun/pull/462) で `main` に統合する。Final の Closeout に開始時の ref・SHA、検証した候補 SHA、push 後の read-back、統合先の実 SHA、最終 CI を残す。 [RDAD §11.5](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-v0-4-md)

## Completion

### #463 の Closeout

F1〜F7 の照合結果、承認した契約と成果物の版、最終判断者と判断記録、未実施範囲・残存リスク・担当を記入し、オーナーの Final 受入後に閉じる。保持する証拠を確認した上で、一時環境・資格・ブランチ・worktree は依存と権限に沿って扱う。引継ぎ時点で残る作業を #458 で辿れるようにする。実践上の改善案は、署名候補を固定する前に対象 SHA の統合 CI を確認し、候補の差替えと再署名を減らすこと。 [RDAD §11.4](https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9#file-rdad-v0-4-md)

### #458 と正式公開

1. 承認済みのコードと 2.0 文書を揃え、正式候補のソース SHA を確定する。その SHA の Helm と OCI を組み立てて署名し、SBOM とともに限定保管する。統合に使う CI とレビューは対象版で照合する。
2. 保管した配布物を使い、#463 の F1〜F7 と運用の証拠を揃える。運用の SLO・保持期間・予算・鍵管理、段階展開と復元の証拠を #458 に結び付け、オーナーの Final 受入と Production Readiness・提供の判断を記録する。
3. #462 に 2.0 文書と承認済みコードが揃い、`main` の必須チェックとレビューが通っていることを確認する。統合時は `Closes #458` を使い、統合後の実 SHA とツリーを読み戻す。タグの対象を署名済み配布物のソース SHA に結び付け、このコミットが `main` の履歴にあり、統合内容が検証済みのツリーと一致することを確かめる。 タグの作成前に、統合先とタグ対象にある公開ワークフローの起動条件も照合し、2.0 Final 用の公開手順を確定する。差分があれば、公開前に影響範囲の検証と判断に戻る。
4. 配布承認後、限定保管していた同じ chart・OCI・SBOM・署名を公開する。既存の [Beta 公開ワークフロー](../.github/workflows/release.yml) は Beta の Linux アーカイブ用。正式版の公開には、この手順の検証済み配布物を使う。公開先のタグ・各 digest と署名、運用の `2.0.0` を読み戻し、1.x の提供終了日、配布先と担当を記録する。発行後の製品修正には新しい版を採番する。 [親 Issue の完了条件](https://github.com/hakobune8/arun/issues/458#issuecomment-7269461518)・[Helm 運用手順](arun-2.0-helm.md)
