# ARUN 2.0 Beta を Linux に導入する

このページは Beta の Linux アーカイブ用です。Final は [Helm の導入手順](arun-2.0-helm.md) に従います。

この手順で、2つのローカル Git リポジトリを別々の案件として登録し、案件ごとに最初の Phase を開始できます。使うものは Linux 用の配布候補、Web ブラウザ、GitHub OAuth App、空の 2.0 保存先です。1.x を利用中の方は、CLI・API・定期実行・履歴の扱いをご確認ください。[1.x 提供終了の告知案](arun-1.x-end-of-support.md)

## 配布候補を展開する

対象マシンの `uname -m` が `x86_64` なら `amd64`、`aarch64` なら `arm64` を使います。以下は、対応するアーカイブと同名の `.sha256` ファイルを置いた Linux ディレクトリで実行します。

```sh
arch=amd64
candidate="arun-2.0.0-beta.2-linux-$arch"
sha256sum -c "$candidate.tar.gz.sha256"
tar -xzf "$candidate.tar.gz"
cd "$candidate"
./bin/arun version
./bin/arun --help
```

バージョン表示は `ARUN 2.0.0-beta.2` です。Web 画面は `bin/arun` に同梱されています。サーバーとローカル Native ワーカーを通常ユーザーで実行します。この例に必要なのは次の環境です。

- コミットのある2つの Git 作業ツリー、システムの `/usr/bin/git`、案件の状態を保存できる領域。サンプル設定の生成には Python 3.8 以降を使います。
- Linux の非特権ユーザー名前空間と `/usr/bin/bwrap`。ディストリビューションが提供する root 所有・非 setuid の bubblewrap を使い、`--unshare-all` と `--disable-userns` を使用できるようにします。コンテナでは、コンテナ内からワーカー用の名前空間と専用の `/proc` を作成できる環境が必要です。隔離を作成できないと、Phase を開始した後の WP は停止し、画面に理由が表示されます。
- GitHub へサインインできるブラウザと、OAuth のトークン取得と利用者照会を行えるサーバー。ここで使う組み込み Native ワーカーは、設定した編集を実行します。

## 2件の案件の計画と保存先を用意する

実際に登録したいリポジトリと GitHub ログイン名を指定します。`--root` はまだ存在しないパスを使います。カタログ・計画・状態はリポジトリの外に置きます。

```sh
beta_root="$HOME/arun-beta-2"
python3 examples/beta/init-projects.py \
  --root "$beta_root" --owner YOUR_GITHUB_LOGIN \
  --repo /absolute/path/to/repository-one \
  --repo /absolute/path/to/repository-two
```

生成された `catalog.json` の `registrars` は登録担当者、各 `project-1.json` と `project-2.json` の `plan.owner` は開始と受入を判断する人です。各計画は生成時の HEAD を基点とし、期限は生成から7日、予算は1ファイルです。サンプルでは元のリポジトリの作業ツリーを保ち、別の候補コミットに `arun-beta-welcome.txt` を作って、その内容を計画に固定した SHA-256 と照合します。開始前に、計画の `baseSHA`、`attempts` の編集、`contract` の対象、オーナー、期限を確認してください。設定作成には [同梱のスクリプト](../examples/beta/init-projects.py) を使えます。

## サインインを設定して起動する

到達先のオリジンと OAuth App の Authorization callback URL を揃えます。この例では両方に `http://127.0.0.1:8080` を使い、callback URL は `http://127.0.0.1:8080/auth/callback` です。リモート Linux を使う場合は、ブラウザを使う端末で `ssh -N -L 8080:127.0.0.1:8080 USER@LINUX_HOST` を起動し、同じローカル URL を開きます。Web の開始・判断には、サーバーが受ける要求と一致するオリジンが必要です。GitHub のユーザー照会には `read:user` スコープを使います。

Bash で以下を実行します。サービス管理ツールから起動する場合の設定項目は [同梱の環境変数例](../.env.example) にあります。セッション署名鍵は初回に作成した十分長い乱数（32バイト以上を推奨）を運用者の秘密保管先に保持し、再起動時にも同じ値を渡してください。

```bash
export ARUN_RDAD_PROJECTS="$beta_root/catalog.json"
export ARUN_AUTH_REQUIRED=true
export GITHUB_OAUTH_SCOPE=read:user
export GITHUB_OAUTH_CALLBACK_URL=http://127.0.0.1:8080/auth/callback
read -rp 'OAuth client ID: ' GITHUB_OAUTH_CLIENT_ID
read -rsp 'OAuth client secret: ' GITHUB_OAUTH_CLIENT_SECRET; echo
read -rsp 'Session signing secret: ' ARUN_SESSION_SECRET; echo
export GITHUB_OAUTH_CLIENT_ID GITHUB_OAUTH_CLIENT_SECRET ARUN_SESSION_SECRET
./bin/arun serve --port 8080
```

`ARUN_RDAD_CONFIG` は単一案件の Pilot 用です。複数案件の構成ではこの変数を空にしてください。サービスが待ち受けるループバックアドレスをブラウザで開き、「GitHub でサインイン」を選びます。

## 登録、開始、確認

1. 「案件一覧」で登録するリポジトリを選び、「案件を登録」を押します。もう一方のリポジトリにも同じ操作をします。登録後も各案件は「開始前」です。
2. 案件名を開き、表示された対象を確認して「Phase を開始」を押します。もう一方の案件も個別に開始します。
3. 検証結果が届くと、権限を持つ人の「自分の判断待ち」に候補が現れます。「成果物を確認して判断」で案件名、WP、候補、成果物本文を確認します。今回の本文は `ARUN 2.0 Beta project-1` または `ARUN 2.0 Beta project-2` です。
4. `$beta_root/registry/` に案件登録が、`project-1/controller/phase.json` と `project-2/controller/phase.json` にそれぞれの Phase と監査イベントが保存されます。検証後の証拠は各 `evidence/` にあります。同じカタログ、保存先、署名鍵でサーバーを起動し直すと、登録された案件と進捗を再表示します。

認証セッションで個別に操作する場合は `GET /api/rdad/projects` で候補を読み、`POST /api/rdad/projects` に `{"id":"project-1"}` を送ります。開始は `POST /api/rdad/projects/project-1/start` に `{"key":"initial-phase"}` を送ります。同じ開始要求の再送には同じキーを使い、状態は `GET /api/rdad/projects/project-1/state` で確認できます。

稼働中の2案件のバックアップ、展開に失敗したときの復元、現在の権限での照合には同梱の手順とツールを使えます。[Linux/Web の復旧手順](arun-2.0-recovery.md)

## 対応するソースから配布候補を再作成する

この版と同じソース、コミット済みの Web 資産、同じ Go ツールチェーンを用います。正式なローカル候補のビルド条件は Go 1.22.12 と Python 3 です。プロジェクトのルートで次を実行すると、各アーカイブとチェックサムが `dist/` に生成されます。依存モジュールを取得済みの環境では `GOPROXY=off` でもビルドできます。

```sh
GOTOOLCHAIN=go1.22.12 make beta-package BETA_ARCH=amd64
GOTOOLCHAIN=go1.22.12 make beta-package BETA_ARCH=arm64
```

パッケージ作成はリポジトリの埋め込み Web 資産を使います。Web のソースを変更した開発者は、パッケージ作成前に `make web-build` でその資産を更新します。
