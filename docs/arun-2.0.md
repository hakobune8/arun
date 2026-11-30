# ARUN 2.0 の仕様と Pilot 受入範囲

ARUN 2.0 は、作業契約、実行権限、予算、独立検証、人の判断をサーバーで管理する。ARUN Native と Codex はその契約に基づいて作業する。2026年11月29日に RFC-458-r1 §15 の Pilot を受け入れた。対象は単一リポジトリでの開発と検証で、製品リリースや本番配備には別の判断が必要になる。

Beta を新しく使う方は、Linux 用パッケージの導入、案件の登録、最初の Phase の開始までを導入手順で確認できます。[Linux/Web 導入手順](arun-2.0-install.md)・[1.x 提供終了の告知案](arun-1.x-end-of-support.md)

## RFC #458 と実装 PR #459

[Issue #458](https://github.com/hakobune8/arun/issues/458) は、ARUN 2.0 の設計と段階別の受入条件を定めた RFC-458-r1 の記録。RFC の採択後、MVP と Pilot はそれぞれの契約と判断を経て進んだ。[Draft PR #459](https://github.com/hakobune8/arun/pull/459) は、そのうち MVP・Pilot までの実装、仕様への入口、回帰試験を `main` 向けにレビューする場である。Pilot の受入基点は下表の commit に固定し、PR 上での互換性修正はその後の変更として追跡する。Production Readiness とリリースには後続の判断が必要になる。

## どの文書を参照するか

| 知りたいこと | 対象と文書 |
|---|---|
| 2.0 全体の設計、v1.x から移行する際の扱い、各段階の受入条件 | [採択済み RFC-458-r1](arun-2.0-rfc.md)（[Issue #458](https://github.com/hakobune8/arun/issues/458)） |
| MVP で承認した単一 Phase の責任分界と実装計画 | [予備設計 PD-01 r2](arun-2.0-preliminary-design.md)・[実装計画 IP-01 r2](arun-2.0-implementation-plan.md) |
| Beta の統合候補と配布対象を確認する | [Linux/Web Beta の統合・配布条件](arun-2.0-beta-release.md) |
| 2.0 の障害で案件の登録・判断・証拠を復元する | [Linux/Web でのバックアップ、復元と稼働確認](arun-2.0-recovery.md) |
| 開発版での Phase の起動、Web での判断・差戻し、停止・再開 | [2.0 のローカル操作](arun-2.0-local.md) |
| レビュー用の環境構築と、ローカルで再実行できるテスト | [2.0 の検証手順](arun-2.0-validation.md) |
| v1.x の Run／Orchestrate、CLI、既存のデプロイ手順 | [1.x の運用・機能ガイド](../README.md#documentation)・[v1.6.0 のリリース記録](release-v1.6.0.md) |

2.0 の RDAD 画面は構成済みの Phase について、WP ごとの担当・実行世代・予算・検証結果・判断対象を表示する。Beta の案件一覧からは案件ごとの証拠と判断履歴を開ける。1.x の Run／Orchestrate は旧版の運用資料に記載している。[ローカル操作](arun-2.0-local.md)・[1.x の Orchestrator](orchestrator.md)

## MVP から Pilot へ

| 段階 | 基点・成果 |
|---|---|
| v1.6.0 | `2b854af`。従来の Run／Orchestrate と Helm 運用の基点。 |
| 2.0 MVP | `f851e75`。単一 Phase の Native 実行、独立検証、対象を指定した Web 判断とローカル復旧。 |
| 2.0 Pilot | `6ea639fc137f519543278cf43a2c5a48c0a4029d`。全6 WP、受入条件 P1〜P8 が合格。統合版はこの commit で再現できる。 |

Pilot の実機条件は承認済みの変更により **Linux/arm64 の隔離ワーカーと Firefox**。RFC にある Windows・macOS のネイティブデスクトップ実証は後続の対象である。リポジトリの [合成課題](../pilot/README.md) には、初期の AppKit 用入力と実際の比較で用いた Linux/Web 用入力の両方を保存している。

| 受入条件 | Pilot で確認した結果 |
|---|---|
| P1・P2　エンジンと配布物 | 同じ2課題を Native、実 Codex、従来方式で比較し、初回提出から6件すべてが独立検証に合格。Web課題は Firefox で初期不具合を再現し、修正版が操作に応答することを確認した。 |
| P3・P4　配車と並列動作 | 必要な環境・権限・予算の不足時には配車を停止。別ワーカーの実作業が重なった区間でも、共用ブラウザ1席の同時利用は0件だった。 |
| P5・P6　復旧と使用量 | 取消、ワーカー消失、Git 書込後の応答喪失と ref 競合を両経路で検証。実行・予算予約・使用量を照合し、個別請求に帰属できない金額は留保した。全期間の実工数・総原価・保存容量のピークには欠測がある。 |
| P7・P8　ARUN 自身の開発と最終受入 | ARUN を使って、判断予定から有効な要求を開く機能を開発した。オーナーはその候補と Pilot 全体を別々に承認し、独立担当が統合先、受入資料15件、両方の判断原本を照合した。 |

受入時の監査 manifest は SHA-256 `e18c065c1763580070772a9f4ab8bcfba4fb359c6aa9d1f1f54443c18c6dd44f`。署名・本人判断の原本と実行台帳はオーナーが管理する。P7・P8 で個別に認めたチャット受付はこの Pilot の運用記録であり、通常の人の判断は [認証済み Web 画面](arun-2.0-local.md) で行う。
