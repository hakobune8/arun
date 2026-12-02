# ARUN 2.0

ARUN は RFC に沿ってソフトウェア開発を進める自律開発ランタイムです。Linux 上の control plane を Helm で導入し、Web から複数のプロジェクト、進捗、自分の判断待ちを確認できます。実行には組み込みの Native エンジンを使います。

ARUN 2.0 Final の基準は、2026年12月2日に採択された RDAD v0.4 です。正式版を配備候補に反映する条件は設計追補で扱います。[正式仕様](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4.md)・[最小実践テンプレート](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4-practice-template.md)・[Final の設計追補](docs/arun-2.0-final-pd-v0.5-rdad-integrity.md)

## 導入する

1. 承認された版の chart、イメージ、署名、SBOM を用意します。版と署名を照合し、対象クラスタ、専用の永続領域、HTTPS、GitHub のログイン・Issue 連携を設定します。
2. [Helm の導入・更新手順](docs/arun-2.0-helm.md) に沿って導入し、Web に GitHub でサインインします。
3. 検証クラスタは Rancher Desktop です。運用クラスタは運用者が用意した kubeconfig で指定します。両方のモデル接続先は `stapis-k3s` の LiteLLM です。

## プロジェクトを始める

1. 一覧の「新規プロジェクト」でプロジェクト名と GitHub リポジトリを指定します。
2. 起点 Issue に既存 Issue の番号・URL を指定するか、タイトルと本文を確認して GitHub に新規作成します。登録後、エージェントが RFC 案を作成します。
3. 初回 Gate が設定されたプロジェクトでは、RFC の採択後に設計案、実装計画の順に判断します。実行許可が揃ったら「実装を開始」を選びます。
4. 一覧で工程と次の担当を確認します。判断が必要なときは、計画や成果物、検証結果を開いて回答します。停止時は理由を確認し、利用できる場合は「再開を依頼」を選びます。

起点 Issue は開発依頼です。Phase Tracking Issue は RDAD の工程・判断・証拠の記録です。適用する RDAD 本文は Web の「RDAD 仕様」から読めます。

## 運用と引継ぎ

- [Helm chart の設定と GitHub App の権限](charts/arun-2.0/README.md)
- [初回 Gate の準備と開始認可](docs/arun-2.0-initial-planning.md)
- [LiteLLM の事前確認と費用台帳](docs/arun-2.0-model-preflight.md)
- [RDAD 八項目の Markdown／JSON 引継ぎ](docs/arun-2.0-handoff.md)
- [Final の受入条件と実施計画](docs/arun-2.0-final-ip.md)
- [1系の版付きドキュメント](https://github.com/hakobune8/arun/tree/v1.6.0) と [提供終了の告知案](docs/arun-1.x-end-of-support.md)

[LICENSE](LICENSE)
