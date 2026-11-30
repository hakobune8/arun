# ARUN 2.0 Pilot の検証

レビューするコミットをチェックアウトし、リポジトリ直下から以下を実行する。Go の回帰試験と Web の操作試験で、RDAD の配車・復旧・判断画面を確認できる。必要なツールは Git、Go 1.22 以降、Node.js 24 と npm、Python 3、Chromium。Go・npm の依存とブラウザの初回取得にはネットワークを使う。以下のローカル試験に外部モデルのキー、稼働中の ARUN、Kubernetes クラスタは不要。[CI のバージョンと手順](../.github/workflows/ci.yml)

## クリーンな作業場所で製品を検証する

`npm run build` はサーバーに埋め込む追跡済みの `internal/server/static/` を再生成する。変更中のファイルがある場合は、対象コミットから作った専用の Git worktree で実行する。fixture の接続設定を引き継いでいないシェルを使う。

```sh
(
  cd web || exit 1
  npm ci &&
  npm run lint &&
  npm run build &&
  npx playwright install chromium &&
  node scripts/rdad-pilot-e2e.mjs
)
```

最後のコマンドはループバックでビルド済み Web を起動し、RDAD API には合成の応答を返す。Chromium で判断予定を選択して対象の SHA と manifest を表示し、対象の差替えと閲覧権限の失効も検証する。既設の Chromium を使う場合はブラウザのインストールを省き、同じスクリプトを `CHROMIUM_EXECUTABLE_PATH=/path/to/chromium node scripts/rdad-pilot-e2e.mjs` で実行できる。[操作試験](../web/scripts/rdad-pilot-e2e.mjs)

```sh
go build ./...
go vet ./...
go test -count=1 -v ./...
python3 -B -m unittest discover -s internal/rdad/kubelifecycle/tests
git status --short
```

Go の全件試験には RDAD と従来機能の回帰試験が含まれる。環境条件で実行できなかった項目は `SKIP` 行と理由を記録する。Python の試験は一時ディレクトリと模擬の Pod 応答で、ワーカーの識別・状態観測・取消を検査する。実行後は `git status` で埋め込み Web の差分を確認できる。npm の依存は worktree の `web/node_modules/`、Playwright のブラウザはユーザーのキャッシュに置かれる。[ワーカー監視の試験](../internal/rdad/kubelifecycle/tests/test_rdad_kube_lifecycle.py)

## Pilot で使った環境と試料

| 対象 | 追加の実証に使う環境 |
|---|---|
| Native・Codex の通常配車と独立検証 | 登録済みの隔離 Linux worker、固定版 Codex CLI、Builder から独立した検証器。例えば `TestRDADDispatchPinnedCodexLoopback` は Linux の対向 fixture と合成入力で CLI の往復を検証する。実上流での計数・生成・請求照合は別の接続試験で扱う。[Codex 配車試験](../internal/server/rdad_codex_loopback_test.go)・[独立検証の試験](../internal/server/rdad_verifier_link_test.go) |
| Kubernetes 上の取消・復旧 | 対象の context と専用 namespace を明示し、登録ワーカーの Pod UID・コンテナ・プロセスを照合する。試行ごとにレジストリ、発行証拠、作業用リポジトリを分ける。[Kubernetes ワーカーの設定](../internal/rdad/kubelifecycle/README.md)・[RDAD サーバーの起動](arun-2.0-local.md) |
| Linux／Firefox の比較課題 | `pilot/specimens` は意図的な初期不良を含む固定の入力。A の共通試験は加算、B は基本設定だけを確認する。Pilot の独立検証では A の実ブラウザ操作と B の境界値も調べた。両課題の親ディレクトリには先行の macOS 用試料がある。[A の Linux 版](../pilot/specimens/A/linux-web-r1/README.md)・[B の Linux 版](../pilot/specimens/B/linux-web-r1/README.md) |

## Windows ホストでの回帰試験

Windows の Go テストは、RDAD の登録ワーカーへの配車、使用量の照合、提案取り込み、判断画面に渡す証拠の検証を扱う。サーバーが使用する Git はシステムの Program Files 配下の `Git\cmd\git.exe` にインストールする。テストは一時ルートに明示的な DACL を設定し、子ファイル・ディレクトリが継承する。保存領域が他の利用者から読み書きできる場合は処理を拒否する。[Windows の保護判定](../internal/rdad/protectedfs/storage_windows.go)

書き込み済みの不変レコードと操作の予約は、同じディレクトリ内で既存名を置換せず write-through で公開する。Windows の CI では二重予約の拒否と既存内容の保持も確認する。Unix のファイル記述子を使った Git 公開や、対象 OS のワーカー隔離が必要な実証には対応環境を使う。[公開の境界試験](../internal/rdad/publish/broker_other_test.go)・[Windows の移動 API](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-movefileexw)

## 1.x の検証と切り分ける

旧リリースの挙動を比較する場合は、対象タグの別 worktree を用意する。例えば `git worktree add --detach ../arun-v1.6.0 v1.6.0` で 1.6.0 を展開できる。版ごとに専用のデータディレクトリ、待受ポート、テスト用リポジトリを使い、その版に含まれる手順を実行する。従来の Orchestrate・Agents・Audit の確認手順は [Web UI Testing Guide](testing.md) にある。
