# Kubernetes 上の登録ワーカーを復旧する

オーナーの設定ファイルの `workerLifecycle.native` または `workerLifecycle.codex` に、稼働先を確認するプログラムの絶対パス `executable`、その `sha256`、起動引数 `args` を指定できます。付属の [Kubernetes 用プロセス監視](rdad-kube-lifecycle.py) を使う場合は、運用者専用の領域に設置し、`--registry`、`--kubectl`、`--kubeconfig` に絶対パスを、`--context` と `--namespace` に対象の値を指定します。Pod は登録ワーカーと同名の ServiceAccount で起動し、Downward API の `metadata.uid` を環境変数 `POD_UID` に渡します。コンテナ内では Linux の pidfd に対応する `/usr/bin/python3` を使用します。

信頼された起動担当は実行ごとに `<registry>/<executionID>/assignment.json` を作成します。ここには配車原本から得た `engine, worker, wp, executionID, generation, jobSHA256`、Pod 名の `pod`、コンテナ名の `container` と起動時の `containerID`、実プロセスの `binding` を保存します。`binding` は `podUID`、数値の `pid`、Linux の `/proc/<pid>/stat` 第22フィールドを文字列にした `startTicks`、実行バイナリの `executableSHA256` です。運用者は登録・計量用のディレクトリをワーカーのマウントから外し、記録を一時ファイルから原子的に配置します。

通常終了時は起動担当が元の接続で出力を引き渡した後に Pod を削除します。サーバーは稼働中に照合したプロセスを対象に取消を送り、再起動後も同じ実行の終了または消失を照合します。使用量が不明な間は予約を保持します。計量担当が使用量を確認したら、同じ場所に原本の `usage-evidence.json` と `usage.json` を置きます。`usage.json` には上記の配車6項目、同一の `binding`、実測した `units` と原本の `evidenceSHA256` を記録します。Codex の上流送信については専用の利用量照合を使います。ワーカー消失後の再配車は、終了と精算が確定し、計画で `reassign` が許された時点で、同じ基点と revision から新しい世代を割り当てます。
