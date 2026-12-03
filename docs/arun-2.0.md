# ARUN 2.0 の開発履歴と Pilot の受入記録

ARUN 2.0 の利用・運用手順は、[製品 README](../README.md) と [2.0 ドキュメント一覧](README.md) から辿れます。以下は 2026年11月29日にオーナーが受け入れた RFC-458-r1 §15 の Pilot の記録です。Pilot は単一リポジトリで Native と Codex を比較しました。

[親 RFC #458](https://github.com/hakobune8/arun/issues/458) は、全体設計と段階別受入条件の正本です。Pilot の実装レビュー [#459](https://github.com/hakobune8/arun/pull/459) は [#461](https://github.com/hakobune8/arun/pull/461) へ引き継ぎました。Linux/Web Beta の受入は [#460](https://github.com/hakobune8/arun/issues/460)、Final の受入と運用は [#463](https://github.com/hakobune8/arun/issues/463) に記録します。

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
