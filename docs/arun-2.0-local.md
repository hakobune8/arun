# ローカルの RDAD Phase と Web 承認

この開発版では、オーナーが設置した実行計画を単一の ARUN サーバーが読み込みます。計画を認可した後は、依存条件・操作権限・予算が揃った WP を順に進めます。

## 起動と作業の確認

既存の Web ログインを設定し、`ARUN_AUTH_REQUIRED=true` とセッション署名用の `ARUN_SESSION_SECRET` を指定します。次の例で `ARUN_RDAD_CONFIG` に渡すのはオーナー管理の JSON の絶対パスです。サーバーはこの構成でループバックに待ち受けます。

```sh
ARUN_RDAD_CONFIG=/absolute/private/phase.json arun serve --port 8080
```

設定の `repository` は作業元のローカル repo、`directory` は専用の既存ディレクトリ（0700）です。設定ファイル、repo と保存領域は分けます。`plan` には Goal・Phase・版・オーナーのログイン名・期限・許可操作・予算・WP 一覧を指定します。WP の契約は対象 OS と、検証すべき各成果物のパス・SHA-256 を持ちます。型と JSON フィールド名は [計画](../internal/rdad/model.go) と [検証契約](../internal/rdad/verify/verify.go) を参照してください。

オーナーの認証済み API セッションから、一意の `key` を指定して `POST /api/rdad/start` を送ると、承認済み Phase が開始します。同じ開始要求には同じキーを使います。オーナーが事前に開始を許可した Phase は、構成の最上位に任意の `startKey` を指定すると初回のサーバー起動で開始します。再起動時は既存 Phase を照合します。候補の受入には別途、認証済みの判断者が必要です。隔離できない worker、期限切れ、予算不足では Web の状態に停止理由が表示されます。

## 人が判断するタイミング

Web ナビゲーションの **RDAD** を開くと、予定されている判断と残りの権限を確認できます。`humanGate: true` の WP は検証合格後に人の判断を待ちます。`false` の WP は検証済みの証拠を確認して後続に進みます。省略時の既定は終端 WP です。計画の `decide` 権限と、有効なオーナー権限または WP を指定した委譲が判断に必要です。

判断欄に表示された契約版、候補 commit、成果物 digest、manifest、条件別結果を確かめ、理由を添えて承認・差戻し・却下を選びます。別のタブで候補が入れ替わったときは、古い画面からの回答は競合として記録されます。「更新」で新しい対象を開いてください。以前に受け入れた候補への判断は履歴から確認できます。

`revise` を許可した計画では次の承認済み編集を新候補として提出できます。`reverify` は同じ commit を再検証します。独立ビルドの成果物も判断対象とする場合は、オーナーが `outputsDirectory` に保護された発行元を指定します。検証器は commit と契約 digest に紐付いた発行記録および各 blob のバイト列を照合し、受入対象の一部として保管します。

## 実行の停止と再開

`cancel` と `reassign` は WP、対象の execution ID と世代、操作キー、理由を指定します。停止や再起動で使用量が不明になったときは予約を保持し、Native の永続 handle と候補 commit を照合して精算します。承認済みの試行で `meter: "files"` を指定した場合は、候補と親 commit の実ファイル差分数を使います。反復上限に達した WP の `resume` には理由と有効な権限が必要です。公開先を許可した WP では、専用のローカル bare remote の対象 ref を読み直し、結果と世代を確認できます。

### Kubernetes 上の登録ワーカーを復旧する

オーナーの設定ファイルの `workerLifecycle.native` または `workerLifecycle.codex` に、稼働先を確認するプログラムの絶対パス `executable`、その `sha256`、起動引数 `args` を指定できます。付属の [Kubernetes 用プロセス監視](../scripts/rdad-kube-lifecycle.py) を使う場合は、運用者専用の領域に設置し、`--registry`、`--kubectl`、`--kubeconfig` に絶対パスを、`--context` と `--namespace` に対象の値を指定します。Pod は登録ワーカーと同名の ServiceAccount で起動し、Downward API の `metadata.uid` を環境変数 `POD_UID` に渡します。コンテナ内では Linux の pidfd に対応する `/usr/bin/python3` を使用します。

信頼された起動担当は実行ごとに `<registry>/<executionID>/assignment.json` を作成します。ここには配車原本から得た `engine, worker, wp, executionID, generation, jobSHA256`、Pod 名の `pod`、コンテナ名の `container` と起動時の `containerID`、実プロセスの `binding` を保存します。`binding` は `podUID`、数値の `pid`、Linux の `/proc/<pid>/stat` 第22フィールドを文字列にした `startTicks`、実行バイナリの `executableSHA256` です。運用者は登録・計量用のディレクトリをワーカーのマウントから外し、記録を一時ファイルから原子的に配置します。

通常終了時は起動担当が元の接続で出力を引き渡した後に Pod を削除します。サーバーは稼働中に照合したプロセスを対象に取消を送り、再起動後も同じ実行の終了または消失を照合します。使用量が不明な間は予約を保持します。計量担当が使用量を確認したら、同じ場所に原本の `usage-evidence.json` と `usage.json` を置きます。`usage.json` には上記の配車6項目、同一の `binding`、実測した `units` と原本の `evidenceSHA256` を記録します。Codex の上流送信については専用の利用量照合を使います。ワーカー消失後の再配車は、終了と精算が確定し、計画で `reassign` が許された時点で、同じ基点と revision から新しい世代を割り当てます。

## 開始後に候補を提出する

承認済み revision に `proposalPaths` を指定すると、その WP は `proposalDirectory` への提出を待ちます。Builder は `<WP>-r<版番号>.json` に Goal・Phase・計画版・WP・版番号・基点 commit と編集内容をまとめ、同じディレクトリ内で一時ファイルから rename して提出します。Controller はパスと内容を検査して専用領域に固定し、その digest を attempt に記録します。独立検証で不合格になった場合と人が差し戻した場合は、次の revision と操作が許可済みなら次の提出を待ちます。入力待ちでは新たな予算を予約せず、反復上限に達した場合は次の提出が届いても再開しません。[提出形式](../internal/rdad/proposal.go)

動作試験を条件にするときは、契約に試験プログラムの `verifierSHA256` を固定します。独立した発行元が同じ候補で試験を実行し、条件 ID、候補 commit、契約・試験の digest、対象 OS、終了コード、実行時刻を含む報告を `outputsDirectory` から渡します。報告の到着後、Controller が再照合します。Builder、発行元、Controller の保存先には各役割のアクセス制限を設定してください。[検証形式](../internal/rdad/verify/verify.go)
