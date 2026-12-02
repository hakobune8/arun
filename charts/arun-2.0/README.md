# ARUN 2.0 control plane の Helm chart

Linux/Web の control plane を1つ起動し、HTTPS の ClusterIP Service を提供する。環境別の作業は [導入・更新手順](../../docs/arun-2.0-helm.md) を参照。

## ローカルで確かめる

リポジトリのルートで `ruby scripts/test-final-chart.rb` を実行する。Helm と Ruby の標準ライブラリを使い、試験値で lint、package、パッケージからの render、誤った digest や HTTP origin の拒否を検査する。実行するたびに、その回のパッケージの SHA-256 を出力する。

パッケージ作成者は `ruby scripts/package-final-chart.rb --image REPOSITORY@sha256:DIGEST --key NAME --keyring SIGNING_KEYRING --output NEW_DIRECTORY` を使い、Git HEAD の chart と配布するイメージを対応付ける。署名済みパッケージにはイメージが設定されている。受け取った運用者が用意する環境別 values の例を示す。

正式版をパッケージ化するときは `--version 2.0.0` を追加する。署名前に、同じ Git コミットから `VERSION=2.0.0` を指定して組み立てたイメージの digest と、各提供プラットフォームでの `arun version` を照合する。パッケージでは chart の `version` と `appVersion` をこの版にそろえる。正式提供時には、稼働 Pod の実イメージも同じ配布記録に照合する。 [導入・更新手順](../../docs/arun-2.0-helm.md)

```yaml
publicOrigin: https://arun.example.test
existingClaim: arun-work
authSecret: arun-web-auth
tlsSecret: arun-web-tls
```

## 運用者が用意するもの

指定 Issue の読取試験には、同じイメージの `arun issue-preflight --repository OWNER/REPO --repository-id ID --issue NUMBER` を使う。実行環境に `GITHUB_APP_ID` と `GITHUB_APP_INSTALLATION_ID` を設定する。検証 Pod では `--app-jwt-stdin` を付け、運用者の Mac で署名した短命 JWT を標準入力から渡す。署名鍵を置く環境で直接試す場合は `GITHUB_APP_PRIVATE_KEY_FILE` に鍵ファイルのパスを指定できる。コマンドは対象リポジトリの Issues 読取に限定したトークンを要求し、リポジトリの不変 ID と名前を照合してから指定 Issue を取得する。成功時の JSON は App・installation・リポジトリ・Issue の識別情報と、取得した内容の SHA-256 を含む。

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

### リポジトリを紐付けて Issue から着手する

`remoteRepositories` には許可するリポジトリの不変 ID、GitHub App の installation ID、所管者の GitHub ログイン、起票の可否を指定する。次の例の ID とログインは環境の値に置き換える。登録者と対象リポジトリの両方に許可された本人が操作できる。

```json
{"directory":"/var/lib/arun/data/registry","registrars":["YOUR_GITHUB_LOGIN"],"projects":[],"remoteRepositories":[{"repositoryId":123,"installationId":456,"actors":["YOUR_GITHUB_LOGIN"],"allowCreate":true}]}
```

`githubAppSecret` には同じ namespace に用意した GitHub App 専用 Secret の名前を指定する。キーは数値の `GITHUB_APP_ID` と PEM 形式の `GITHUB_APP_PRIVATE_KEY`。起票するリポジトリの installation には Issues の書込権限、既存 Issue の指定には読取権限が必要。Web ログインには従来の OAuth App を使う。

一覧の「新規プロジェクト」で名前とリポジトリを指定する。同じ画面で既存の起点 Issue の番号・URL を指定するか、タイトルと本文を確認して新規 Issue を作成する。登録時の内容と出典を保存し、RFC 案の作成を始める。起票結果が未確認なら同じ操作を照合する。Beta のプロジェクトを引き継ぐ場合は、モーダル内で対象を指定する。紐付け解除後も過去の記録を権限に応じて閲覧できる。

### RFC 準備の実行環境

起点 Issue の確定後に RFC 案を作成するには、対象リポジトリのカタログに `rfcPreparation` を設定する。`expires` は RFC3339 の期限、`units` は許可する処理回数、`modelBudgetDirectory` はそのプロジェクト世代専用の保護されたモデル予算ディレクトリの絶対パス。永続領域の `data` 配下で、運用者が既存の予算と重複しない承認記録に対応付ける。Issue の権限とモデルの予算は別に照合する。

```json
{"repositoryId":123,"installationId":456,"actors":["YOUR_GITHUB_LOGIN"],"allowCreate":true,
 "rfcPreparation":{"expires":"2026-12-01T18:00:00+09:00","units":1,"modelBudgetDirectory":"/var/lib/arun/data/model-goals/rfc-123"}}
```

期限と ID は承認された値を指定する。モデル用の既存 Secret を `rfcModelSecret` に指定すると、キー `token` を Controller が `/var/run/arun/rfc-model/token` から読み取る。専用の予算、モデルの保護設定、予約や不明結果の扱いは [RFC 準備のモデル運用](../../docs/arun-2.0-rfc-model.md) を参照する。

### Final の環境別モデル接続

署名済み chart を使い、承認された環境・既存 Secret・保護済みの台帳パスを指定する。

```yaml
modelGateway:
  environment: rancher-desktop
  secret: arun-validation-model
  ledgerDirectory: /var/lib/arun/data/final-rancher-goal
```

運用先には `operations` と運用先の専用 Secret・PVC を指定する。Secret の `token` は Controller だけが読める場所にマウントする。Final の RFC 準備も `rfcPreparation.modelBudgetDirectory` にこの台帳を指定する。`modelGateway` と従来の `rfcModelSecret` は同時に設定できない。配備前に署名・commit・イメージ digest を照合する。実行許可の配置は [Final のモデル承認と台帳](../../docs/arun-2.0-model-preflight.md#final-の環境別承認) を参照する。

### Web ログインと公開経路

- **認証。** `authSecret` は同じ namespace の既存 Secret で、キーは `GITHUB_OAUTH_CLIENT_ID`、`GITHUB_OAUTH_CLIENT_SECRET`、`ARUN_SESSION_SECRET`。OAuth App の callback を `publicOrigin` に `/auth/callback` を加えた URL に合わせる。`tlsSecret` の `tls.crt` と `tls.key` は公開ホストに対応する証明書と鍵。秘密の値は values に記載しない。
- **Web 入口。** クライアントからアプリまで TLS と公開 Host が届く信頼済みの経路を選ぶ。Service の 443 は Pod の HTTPS 8443 に接続する。公開ホスト・ポートを変換する入口では、ブラウザの Host が保たれることを事前に確認する。起動時にカタログを検査し、Pod の readiness は HTTPS の `/api/health` を確認する。実環境ではさらにログイン、同一 origin のプロジェクト操作、別 origin の拒否、再起動後の状態を照合する。

## 配備前の署名と版の照合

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

### GitHub での判断通知

対象リポジトリの `notifications` をカタログで有効にします。現在の紐付け世代、通知開始日時、個人の GitHub ユーザー ID とログイン名、投稿先を指定します。既存の依頼に遡って投稿することはありません。Phase Tracking Issue を設定すると、投稿できない場合も起点 Issue へ振り替えません。起点 Issue に投稿する場合は `phaseIssue` を省き、`sourceIssueId` に登録済みの起点 Issue の不変 ID を指定します。

```json
{
  "repositoryId": 123,
  "installationId": 456,
  "actors": ["YOUR_GITHUB_LOGIN"],
  "allowCreate": true,
  "notifications": {
    "generation": 1,
    "enabledAt": "2026-12-01T19:00:00+09:00",
    "phaseIssue": {"id": 789, "number": 12},
    "recipients": [{"userId": 1001, "login": "YOUR_GITHUB_LOGIN"}]
  }
}
```

Issues 書込権限のある専用 GitHub App と、通知対象者のリポジトリ閲覧権限を確認します。投稿前に対象 Issue の ID・リポジトリ・依頼・宛先を照合します。投稿本文にはプロジェクト名、必要な操作、`publicOrigin` の ARUN へのリンクを載せます。通知対象者はログインし直すと元の依頼に戻れます。詳細画面の「GitHub に投稿済み」は App の投稿記録です。本人への到達は GitHub の通知から確認します。

通知台帳はプロジェクト台帳と同じ保護領域の `github-notifications` に保存します。投稿結果が不明な場合は、元の Issue のコメントを照合する間、その不明な通知を再送せず、別の投稿先への切り替えを保留します。復旧時は writer を止め、保護コピーより後に外部で成立したコメントを照合してから受付を再開します。判断は Web の依頼画面で記録します。
