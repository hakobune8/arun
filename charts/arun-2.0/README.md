# ARUN 2.0 control plane の検証用 chart

この版は WP-01 のローカル検証用。Linux/Web の control plane を1つ起動し、HTTPS の ClusterIP Service を公開する。モデル・GitHub App の資格を使用する機能や Native の独立した実行・検証環境は、後続の結合試験で確認する。

## ローカルで確かめる

リポジトリのルートで `ruby scripts/test-final-chart.rb` を実行する。Helm と Ruby の標準ライブラリを使い、試験値で lint、package、パッケージからの render、誤った digest や HTTP origin の拒否を検査する。実行するたびに、その回のパッケージの SHA-256 を出力する。

パッケージ作成者は `ruby scripts/package-final-chart.rb --image REPOSITORY@sha256:DIGEST --key NAME --keyring SIGNING_KEYRING --output NEW_DIRECTORY` を使い、Git HEAD の chart と配布するイメージを対応付ける。署名済みパッケージにはイメージが設定されている。受け取った運用者が用意する環境別 values の例を示す。

```yaml
publicOrigin: https://arun.example.test
existingClaim: arun-work
authSecret: arun-web-auth
tlsSecret: arun-web-tls
```

## 運用者が用意するもの

- **永続領域。** 検証対象 namespace に Bound の専用 PVC を用意する。`ReadWriteOncePod`、または同じ実体のレジストリをマウントし OS の排他ロックを共有できる `ReadWriteOnce` を使う。Controller は稼働中このロックを保持し、競合する起動は復旧・受付の前に止める。対象ストレージで2プロセスの競合と再起動後の引継ぎを試す。元の writer が停止したことを確認してから別の領域へ復元する。運用者は配備直前に context・namespace と claim 名を照合し、以下が失敗する場合は配備を保留する。Pod には Kubernetes API トークンを配布しない。

`WaitForFirstConsumer` の StorageClass では、先に次項の準備用 Pod で claim をマウントして初期配置を済ませる。準備用 Pod の終了後、control plane への引渡し時に Bound を確認する。

```sh
kubectl --context "$ARUN_CONTEXT" -n "$ARUN_NAMESPACE" get pvc "$ARUN_CLAIM" -o json |
  ruby -rjson -e '
    claim = JSON.parse(STDIN.read)
    spec = claim.fetch("spec")
    abort "Bound single-writer claim required" unless
      claim.dig("status", "phase") == "Bound" && [["ReadWriteOncePod"], ["ReadWriteOnce"]].include?(spec["accessModes"])
    puts spec.fetch("volumeName")
  '
```

- **カタログ。** 認可された準備環境で PVC を単独マウントする。マウントルートの下に `config/` と `data/registry/` を作成し、データ領域の所有者を UID 100・GID 101、`data/registry/` をモード 0700 にする。通常ファイル `config/catalog.json` は control plane が読める 0600 とし、例えば未登録の開始時は次の JSON を記す。準備環境のマウントを解除してから control plane に渡す。`config/` は Pod 内では読み取り専用、`data/` は読み書き可。fsGroup による配下の権限書換えを行わない。

```json
{"directory":"/var/lib/arun/data/registry","registrars":["YOUR_GITHUB_LOGIN"],"projects":[]}
```

- **認証。** `authSecret` は同じ namespace の既存 Secret で、キーは `GITHUB_OAUTH_CLIENT_ID`、`GITHUB_OAUTH_CLIENT_SECRET`、`ARUN_SESSION_SECRET`。OAuth App の callback を `publicOrigin` に `/auth/callback` を加えた URL に合わせる。`tlsSecret` の `tls.crt` と `tls.key` は公開ホストに対応する証明書と鍵。秘密の値は values に記載しない。
- **Web 入口。** クライアントからアプリまで TLS と公開 Host が届く信頼済みの経路を選ぶ。Service の 443 は Pod の HTTPS 8443 に接続する。公開ホスト・ポートを変換する入口では、ブラウザの Host が保たれることを事前に確認する。起動時にカタログを検査し、Pod の readiness は HTTPS の `/api/health` を確認する。実環境ではさらにログイン、同一 origin の案件操作、別 origin の拒否、再起動後の状態を照合する。

配備用の署名済みパッケージには元の commit と対象イメージが記録される。運用者は対象環境の許可、パッケージの SHA-256、イメージ digest を照合し、同じ版の `.tgz` と `.prov` を用意する。対象環境が配布者とは別の経路で用意した、許可署名者だけを含む公開鍵リングを使う。導入は `helm install ... --verify --keyring "$ARUN_TRUSTED_KEYRING"`、更新は `helm upgrade ... --verify --keyring "$ARUN_TRUSTED_KEYRING"` で実物を検証する。署名済み chart が指定するイメージは values で変更できない。PVC の準備・保持・復元は環境の運用者が管理する。

配備前に、承認記録から `CHART_SHA256`、`EXPECTED_COMMIT`、`EXPECTED_IMAGE`（リポジトリ名と `@sha256:…`）を取得する。次の照合がすべて成功した同じファイルを使う。注記の欠落も照合失敗として扱う。

```sh
helm verify "$CHART_PACKAGE" --keyring "$ARUN_TRUSTED_KEYRING" &&
  ruby -rdigest -e 'abort "chart checksum mismatch" unless Digest::SHA256.file(ARGV.fetch(0)).hexdigest == ENV.fetch("CHART_SHA256")' "$CHART_PACKAGE" &&
  helm show chart "$CHART_PACKAGE" | ruby -ryaml -e '
    a = YAML.safe_load(STDIN.read).fetch("annotations")
    abort "unexpected commit" unless a.fetch("arun.hakobune8.github.io/source-commit") == ENV.fetch("EXPECTED_COMMIT")
    abort "unexpected image" unless a.fetch("arun.hakobune8.github.io/image") == ENV.fetch("EXPECTED_IMAGE")
  '
```
