# ARUN 2.0 Helm の導入・更新

この手順は ARUN 2.0 Final の Linux/Web 向けです。作業記録に対象版、Git commit、chart の SHA-256、イメージの digest、署名者、担当者を残します。同じ版を両環境で使います。1系との移行は対象外です。

| 環境 | 接続と設定 |
| --- | --- |
| 検証 | Rancher Desktop の `rancher-desktop` context。Final の専用 namespace は `arun-final-validation`。 |
| 運用 | 運用担当者が承認済みの kubeconfig で接続先を指定。context、クラスタ識別子、namespace、権限を作業前に照合。 |
| モデル | 両環境とも運用者が指定する `stapis-k3s` の LiteLLM HTTPS エンドポイント。専用資格・許可モデル・価格表・上限を環境ごとに用意。[事前確認](arun-2.0-model-preflight.md) |

環境ごとに専用 PVC、HTTPS origin、OAuth App、対象 repo の Issue 権限を持つ GitHub App を準備します。 RFC の自動準備には、対象 repo の [モデル予算と接続設定](arun-2.0-rfc-model.md) も用意します。環境別 values、カタログ、Secret のキー名、PVC の準備は [chart の手順](../charts/arun-2.0/README.md) に従います。リリース用の配布先と信頼済み署名者の指紋は、環境運用者が承認記録から確認します。

## 同じ版を照合する

承認された配布記録、署名、chart の `.tgz` と `.prov`、イメージの記録、SBOM を取得します。配布記録の署名と各ファイルのチェックサムを確認します。次に [chart の照合手順](../charts/arun-2.0/README.md#配備前の署名と版の照合) で chart の署名、チェックサム、commit、イメージ参照を突き合わせます。イメージ取得先で承認済み digest を解決し、対象ノードのアーキテクチャに対応することを確認します。どれかが食い違った場合は配備を止めます。

判定に使う契約、検証器、信頼済み署名者、実行権限に影響する候補では、正式適用前に既存 Gate の承認と原証拠の有効性を照合します。失効や検査不足がある場合は影響範囲の適用を保留します。[Gate の判断と検証記録](arun-2.0-initial-planning.md#承認済みの条件を変更するとき)

承認済みの対象で、専用の values を使って導入します。運用先では `KUBECONFIG` に指定されたファイルを設定した上で実行します。

```sh
helm --kube-context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" install "$ARUN_RELEASE" "$CHART_PACKAGE" \
  --verify --keyring "$ARUN_TRUSTED_KEYRING" --values "$ARUN_VALUES" --wait

kubectl --context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" get pods -o wide
```

対象 Pod の実イメージ、割当ノード、アプリの版を読み戻します。

```sh
kubectl --context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" get pod "$ARUN_POD" \
  -o jsonpath='{.status.containerStatuses[?(@.name=="arun")].imageID}{"\n"}'
kubectl --context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" exec "$ARUN_POD" -c arun -- arun version
```

コンテナランタイムが返した image ID を、承認済み OCI index および割当ノードのプラットフォーム manifest に照合します。正式版の受入記録は [Final の受入・公開と引継ぎ](arun-2.0-final-closeout.md) を参照してください。HTTPS の `/api/health`、公開 origin のログイン、一覧での既存 Issue と新規起票の両経路を試します。読取先のリモート書込が0件、起票先の Issue が1件であることを確認します。ログイン、Issue の登録、Web 判断と、再起動後に保持された記録を照合します。起票とモデル呼出は作業の許可範囲に従います。

## Native と独立検証を接続する

OCI イメージに含まれる `arun-codex-receive` の `native-queue` モードは、所管者が設置した Phase 構成の Job を受け渡します。プロジェクトごとに同じカタログと個別の Phase 構成・交換領域・Unix ソケットを指定し、別プロセスで起動します。キューは Controller と同時に起動でき、プロジェクトの登録が済むまで待機します。Worker は Job の実行 ID、有効期限、対象 OS、登録名、配備したバイナリの SHA-256 を照合します。Controller とキューの再起動後は保護された応答を読み、結果不明の実行は元の実行 ID で照合します。登録変更後は、そのプロジェクトのキューを再起動してください。

Helm の `nativeQueues` に各プロジェクトの設定を追加すると、同じイメージの受け渡しプロセスが起動します。`project`、`grant`、`worker`、`workerSHA256` をカタログと配備した Worker に合わせます。PVC には、既存の `config/`・`data/` と別に、`transport/<project>/native.sock` をホスト側の監督プロセスが公開します。受け渡しプロセスの接続先は `/run/arun/transport/native.sock` です。独立検証には同じプロジェクトの `verify.sock` を使えます。各ソケットの設定と監督プロセスは配備前に運用者が準備し、再起動後も再作成できます。データのバックアップは `config/` と `data/` を対象とします。 [chart の設定](../charts/arun-2.0/README.md)

Helm の外で受け渡しプロセスを管理する場合は、同じカタログとプロジェクトのソケットを指定します。

```sh
ARUN_RDAD_PROJECTS="$CATALOG" arun-codex-receive -engine native -mode native-queue \
  -grant "$PHASE_GRANT" -worker "$WORKER_ID" -cli-sha256 "$WORKER_SHA256" \
  -native-socket "$NATIVE_SOCKET" -timeout 60s
```

Unix ソケットは運用担当が所有する書込み保護されたディレクトリに置き、モード `0660` と運用グループで接続を制限します。リポジトリや Job／Result 領域の外に置きます。Linux の監督プロセスが1接続ごとに `arun-native-worker -worker "$WORKER_ID"` を起動し、接続を標準入出力に割り当てます。systemd ではソケットユニットの `Accept=yes`、停止時に古いパスを取り除く `RemoveOnStop=yes`、サービスの `StandardInput=socket`／`StandardOutput=socket` を使えます。Worker のルート領域には必要なバイナリだけを置き、非 root、ルート読み取り専用、capability なし、`NoNewPrivileges`、seccomp、ネットワークなしで動かします。API トークン、管理用ソケット、Controller と検証器の資格は作業領域の外に保管します。 [systemd.socket](https://www.freedesktop.org/software/systemd/man/latest/systemd.socket.html)・[systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)

独立検証には別の Unix ソケットを用意します。Helm を使う場合、Controller の Phase 構成で `independentVerifier.executable` を `/usr/local/bin/arun-verify-worker`、`args` を `['-connect', '/run/arun/transport/<project>/verify.sock']` とし、承認済みの `publicKey` と `targetOS: linux` を指定します。ソケット接続にはシンボリックリンクを含まない絶対パスを使います。独立したユーザーで稼働する検証プロセスが `arun-verify-worker -key … -store … -outputs …` で接続を処理します。署名鍵・検証台帳・保護された検査入力は検証プロセスが管理します。別の公開鍵・候補・実行・契約の結果は、Controller の署名照合で拒否されます。

## 更新・復帰とデータ復元

1. 受付を止め、実行中の処理、リモート操作、予算予約を照合します。対象2プロジェクトの状態、監査、判断、成果物の記録を残し、停止した writer の永続領域を保護コピーに取ります。現行版 A と更新版 B それぞれの署名・digest・互換性を確認します。
2. B の chart と values を使って次のコマンドで更新します。A へ戻す場合は、検証済みの A の chart と対応する values を同じ手順で指定します。

   ```sh
   helm --kube-context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" upgrade "$ARUN_RELEASE" "$CHART_PACKAGE" \
     --verify --keyring "$ARUN_TRUSTED_KEYRING" --values "$ARUN_VALUES" --wait
   ```

3. データ復元が必要な場合は、元の writer を止めてから、復帰版と互換な保護コピーを別の永続領域へ復元します。対象版・権限・鍵・案件ごとの状態・監査・保護コピー以降の GitHub／モデル操作を復元担当者が照合します。受入条件を満たしてから受付を再開し、Helm の版切替とデータ復元を別々に記録します。提供する復元範囲は [Final の契約](arun-2.0-final-pd.md) に従います。
