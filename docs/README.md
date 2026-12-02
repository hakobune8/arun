# ARUN 2.0 ドキュメント

## 利用と運用

| 用途 | 文書 |
| --- | --- |
| プロジェクトの登録、起点 Issue、Web での判断 | [製品 README](../README.md#プロジェクトを始める) |
| Kubernetes への導入、署名、更新、復元 | [Helm 運用手順](arun-2.0-helm.md) |
| PVC、GitHub OAuth／App、Issue 連携と通知 | [chart の設定](../charts/arun-2.0/README.md) |
| 初回の設計・実装計画の判断と実行許可 | [初回 Gate](arun-2.0-initial-planning.md) |
| LiteLLM の資格と予算、実績照合 | [モデル接続と費用台帳](arun-2.0-model-preflight.md)・[RFC 準備のモデル設定](arun-2.0-rfc-model.md) |
| RDAD の作業引継ぎ、Final の受入と公開 | [Markdown／JSON 引継ぎ](arun-2.0-handoff.md)・[Final の受入と公開](arun-2.0-final-closeout.md) |

RDAD の [v0.4 正式仕様](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4.md) と [最小実践テンプレート](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4-practice-template.md) は同じリビジョンに固定しています。実装のレビュー・試験には [2.0 の検証手順](arun-2.0-validation.md) を使います。

## 開発と旧版の履歴

- [親 RFC #458](https://github.com/hakobune8/arun/issues/458)・[MVP と Pilot](arun-2.0.md)
- [Linux/Web Beta #460](https://github.com/hakobune8/arun/issues/460)・[Beta の Linux アーカイブ](arun-2.0-install.md)・[Beta の復旧記録と手順](arun-2.0-recovery.md)
- [Final の追跡 #463](https://github.com/hakobune8/arun/issues/463)・[承認済み設計](arun-2.0-final-pd.md)・[実装計画](arun-2.0-final-ip.md)・[正式 RDAD への設計追補](arun-2.0-final-pd-v0.5-rdad-integrity.md)
- [ARUN 1.x の版付きドキュメント](https://github.com/hakobune8/arun/tree/v1.6.0)・[1.x 提供終了の告知案](arun-1.x-end-of-support.md)
