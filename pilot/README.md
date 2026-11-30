# ARUN 2.0 Pilot の比較入力

このディレクトリには、2つの課題の初期状態を保存している。実装担当と独立検証担当が同じ入力から始められるよう、不具合を含む版を固定した。ARUN 本体の回帰試験を実行する場合は [2.0 の検証手順](../docs/arun-2.0-validation.md) を参照。

| 課題 | Pilot で比較した版 | 初期の macOS 案 |
|---|---|---|
| A　カウンターの画面操作 | [Linux／Firefox 用入力](specimens/A/linux-web-r1/README.md) | [AppKit 用入力](specimens/A/README.md) |
| B　設定の読み込み | [Linux／Node.js 用入力](specimens/B/linux-web-r1/README.md) | [macOS 用入力](specimens/B/README.md) |

各課題を変更して試すときは、入力を一時ディレクトリにコピーしてから、その版に同梱した README の手順を実行する。Pilot で得た比較結果と受入範囲は [2.0 の仕様](../docs/arun-2.0.md) にまとめた。
