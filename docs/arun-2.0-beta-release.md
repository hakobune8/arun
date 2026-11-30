# Linux/Web Beta の統合と配布を判断する

WP-05 の対象は、Linux の `arm64`・`amd64` 向けアーカイブと同梱の Web、導入案内、復旧手順。オーナーは Beta の受入、`main` への統合、利用者への配布を個別に判断する。受入候補の SHA、案件別の照合、実機とエミュレーターの区別、CI の実施範囲はローカルの `refs/arun/evidence/beta-wp05` から確認できる。利用者向けの 1.x 提供終了日は 2.0 正式提供日と同日とする。[導入ガイド](arun-2.0-install.md)・[1.x 提供終了の告知案](arun-1.x-end-of-support.md)

## 統合前に照合するもの

| 操作 | WP-05 の候補に含まれる設定で起きること |
| --- | --- |
| `main` 向け PR、`main` 更新 | 通常 CI を実行する。CI のカバレッジは既存の Codecov 資格が設定されている場合に送信する。GHCR の `latest`、GitHub Release、Chart リポジトリはこの操作では更新しない。 |
| Chart ファイルの変更、候補を指す `v*` タグの作成 | 製品配布は起動しない。以前のバージョンのコミットには当時の自動公開設定が残る。タグ作成前に対象コミットの workflows、既存の配布 run とタグ保護を確認する。 |
| オーナーによる Release の手動起動 | 指定した Linux アーカイブと各チェックサムを GitHub の prerelease 1件に添付する。GitHub が提供するソースアーカイブもタグに対応する。既存の Latest リリース、GHCR のイメージ、Helm の index は維持する。 |

`main` と候補の差分、候補 SHA の CI を確認し、統合操作を判断する。マージ後に `main` の実 SHA を読み戻す。レビュー時の候補と異なる場合はツリー差分・影響経路・アーカイブの再現性をその SHA で再照合し、配布対象として改めて固定する。以前の Draft PR #459 との関係は、実際に許可された統合の記録に残す。1.x を運用中の利用者向けには使用中のイメージの固定タグまたは digest を案内する。[CI](../.github/workflows/ci.yml)・[配布ワークフロー](../.github/workflows/release.yml)

## 配布を選んだ場合

1. オーナーが配布先を GitHub prerelease として、対象 commit、Beta タグ、配布するアーキテクチャ、各アーカイブの SHA-256 と時期を承認する。候補番号は `2.0.0-beta.2`。ホスト CI と amd64 実機の結果があるかも判断材料に含める。
2. リポジトリ管理者が変数 `ARUN_DISTRIBUTION_OWNER` に承認担当の GitHub ログイン名を指定し、対象タグの移動・削除を防ぐルールを確認する。許可を得たタグ操作の後、`main` と既存タグを commit まで解決し、同じ承認済み SHA を指すことを確かめる。
3. 本番リポジトリの Actions で **Publish approved Linux/Web Beta archives** を `main` から手動起動する。`commit` は承認済みの40桁 SHA、`tag` は既存の `v2.0.0-beta.2`。配布するものだけ `arm64_sha256` または `amd64_sha256` を入力する。両方を配布するときは同じ初回実行で両方を指定する。手動起動にはワークフローがデフォルトブランチに存在する必要がある。[GitHub Actions の公式仕様](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#workflow_dispatch)
4. ワークフローは固定したソースでアーカイブを再作成し、選択した全ファイルの SHA-256 とチェックサム本文を照合する。公開直前にリモートの ref と同一版の既存 release・draft を確認する。失敗時は run、対象タグ、draft と添付済みファイルを調べ、記録を保全してオーナーに戻す。GitHub CLI は添付ファイルを伴う作成で draft 作成・アップロード・公開を別々の API 呼び出しで行う。[GitHub CLI の公式仕様](https://cli.github.com/manual/gh_release_create)
5. 配布後はタグの実 SHA、prerelease の状態、Latest の指す版、添付ファイルの名前・件数を読み戻す。各アーカイブをダウンロードして承認時の SHA-256 と比較し、run URL と照合値を配布記録に残す。GHCR と Chart の更新、macOS/Windows 版の提供を選ぶ場合は、それぞれの実体と利用経路の検証を先に行う。
