# ARUN 2.0

ARUN は RFC に沿ってソフトウェア開発を進める自律開発ランタイムです。Linux 上の control plane を Helm で導入し、Web から複数のプロジェクト、進捗、自分の判断待ちを確認できます。実行には組み込みの Native エンジンを使います。

ARUN 2.0 の基準は RDAD v0.4 正式仕様です。適用する仕様とテンプレートは同じリビジョンに固定しています。[正式仕様](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4.md)・[最小実践テンプレート](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4-practice-template.md)・[Final の設計追補](docs/arun-2.0-final-pd-v0.5-rdad-integrity.md)

## 導入する

1. 公開された版は [GitHub Releases](https://github.com/hakobune8/arun/releases) で確認します。対象版の配布記録、Helm chart、イメージ、署名、SBOM を照合し、専用の永続領域、HTTPS、GitHub のログイン・Issue 連携を設定します.
2. [Helm の導入・更新手順](docs/arun-2.0-helm.md) に沿って導入し、Web に GitHub でサインインします。
3. 検証クラスタは Rancher Desktop です。運用クラスタは運用者が用意した kubeconfig で指定します。両方のモデル接続先は `stapis-k3s` の LiteLLM です。

## プロジェクトを始める

1. 一覧の「新規プロジェクト」でプロジェクト名と GitHub リポジトリを指定します。
2. 起点 Issue に既存 Issue の番号・URL を指定するか、タイトルと本文を確認して GitHub に新規作成します。RFC の準備が認可されたプロジェクトでは、登録した起点 Issue から RFC 案の作成が始まります。
3. 初回 Gate が設定されたプロジェクトでは、RFC の採択後に設計案、実装計画の順に判断します。実行許可が揃ったら「実装を開始」を選びます。
4. 一覧で工程と次の担当を確認します。判断が必要なときは、計画や成果物、検証結果を開いて回答します。停止時は理由を確認し、利用できる場合は「再開を依頼」を選びます。

起点 Issue は開発依頼です。Phase Tracking Issue は RDAD の工程・判断・証拠の記録です。適用する RDAD 本文は Web の「RDAD 仕様」から読めます。

## 運用と引継ぎ

- [2.1 開発候補の構成図・データフロー・移行と障害時の確認手順](docs/arun-2.1-wp-07.md)

- [Helm chart の設定と GitHub App の権限](charts/arun-2.0/README.md)
- [初回 Gate の準備と開始認可](docs/arun-2.0-initial-planning.md)
- [LiteLLM の事前確認と費用台帳](docs/arun-2.0-model-preflight.md)
- [RDAD 八項目の Markdown／JSON 引継ぎ](docs/arun-2.0-handoff.md)
- [2.0 ドキュメント一覧](docs/README.md)
- [Final の受入・公開と引継ぎ](docs/arun-2.0-final-closeout.md)

[LICENSE](LICENSE)
