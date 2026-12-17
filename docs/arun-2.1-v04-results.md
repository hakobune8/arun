# V-04 実 Gitea 開発窓の記録

2026-12-17 14:49〜15:01 JST。オーナーのローカル隔離・合成データ限定の承認に基づき Codex が構築、操作、記録、撤去を担当。実行は終了し環境は撤去済み。**同日15:05〜15:12頃にケース16の実機・読み上げを追加確認。独立検証・正式受入は未実施。**

[着手票](arun-2.1-v04-readiness.md) の16件を維持。[RFC v0.4](arun-2.1-rfc.md) AC-12/13、[PD v0.2](arun-2.1-pd.md) C6/C8、[IP v0.2](arun-2.1-ip-v0.2.md) §5、RDAD v0.4 に対応。[Draft #488](https://github.com/hakobune8/arun/pull/488) の旧候補は初回 02 で失敗。修正版での成功と区別する。

## 版と境界

- 窓 A は `32b57eb8d407ce82a0a9508e992c7472cacfd2a3`。認可コード取得後に POST /login/oauth/token が 404。模擬 API も同じ経路を期待していた。[Gitea OAuth2](https://docs.gitea.com/development/oauth2-provider/) に合わせて許可経路、呼出側、模擬側を /login/oauth/access_token に修正。スコープと認可条件は維持した。
- 窓 B は同 SHA に [認証](../internal/server/gitea_auth.go) と [模擬 API](../internal/server/gitea_test.go) の3行修正を加えた。git diff の SHA-256 は `a55517ae9c315d23d8169173a36fe937594ebb7aedafda88f3d0ed7aa5680138`。この差分をコミット `d289d921067e8196716e7b627d134b6f83a271a2` と照合済み。Controller の本体にテスト用経路を追加せず、Go のテストファイルだけを overlay で置換した。登録・起票・後続判断は実ハンドラーをプロセス内でも呼び出した。通常配備の CLI 起動や複数 writer の検証は含まない。
- Darwin arm64 のため [Gitea v28.4.0](https://github.com/go-gitea/gitea/releases/tag/v28.4.0) の [Darwin arm64 公式 SHA-256](https://dl.gitea.com/gitea/28.4.0/gitea-28.4.0-darwin-arm64.sha256) `6c098261255badcfd2ae4c532ae5e388b475d80af728788474bf8270335a6d32` と実体を照合。独立 HOME、SQLite、SSH・Actions・登録無効。127.0.0.1 の Gitea、/team 配下の TLS 前段、localhost の HTTPS callback のみ。Controller は試験証明書を専用 trust pool で検証。Chromium は隔離コンテキストだけ証明書エラーを許容し、通信先を2 origin に制限。通常の端末信頼ストアでは未検証。
- 合成 owner、reader、非管理 writer、非公開 A と隔離内公開 B。前段は今回の試験専用。Controller 資格を A の Issue POST だけで上流資格へ交換した。B の拒否を実測したが、Gitea 素の PAT の限定や配備先の既存プロキシは未証明。配備時は既存前段と資格保管の独立性を再確認する。実 DNS・外部プロキシへの G704 の一般化はしない。
- Gitea、OAuth、権限、Issue、ARUN 台帳、ブラウザーでの RFC 判断は実動。モデル出力、証拠保管、成果物と署名鍵は合成。試験用別プロセスで署名。本人操作は合成利用者の自動操作。外部モデル・有料サービス使用なし。人による独立判断には計上しない。

## ケース別の証拠

下表はケースごとの最初の試行を保持する。窓 A の失敗後、窓 B で再試験。試験器の不備も初回成功から除く。16件に着手し初回成功10件、初回失敗5件、部分実施1件。当初は15件成功、1件部分実施。実機補足後の最終結果は開発窓の範囲で16件成功。窓間の合算を候補単独の成功率に使わない。証拠名は手元の tmp/v04-20261217/ 配下。controller.log 内の区切りに試験名を記載。

| ID | 初回 | 最終観測・証拠 |
|---|---|---|
| 01 | 成功 | 空台帳、同一設定で再生成、変更拒否。pin.log。 |
| 02 | 失敗 | 旧経路404の後、正規経路200。signed、direct で固定 callback・同じ state の再利用400・対象依頼への復帰を確認。PKCE は既存 race 試験でも照合。 |
| 03 | 失敗 | short/all は転送時に試験用 scope が反映されず、通常3権限が発行された。別アプリで認可要求を分け、limited、wide の実効 read:user と all、missing の照合通信遮断でいずれもセッション発行0。通常は3権限。counts.txt。 |
| 04 | 失敗 | 試験器が r10 を r1 と誤変換し404。対応修正後 pair2 で A/B の登録と #1 読取が各200、reader の登録403。recovery.json の rows は repo、番号、投稿者、PR、閉鎖、本文 SHA-256 の順。資料別権限の共有回帰は Fixture。 |
| 05 | 成功 | B の Issue 有効を確認。A 資格で前段に直接1試行、policy-deny 403、B は前後とも1件。proxy.log と teardown.log。 |
| 06 | 成功 | pair2 の別ホスト・別 repo と pr の実 PR #3 は400、B 起票403。指定外 Issue 取得・作成0。 |
| 07 | 失敗 | 既存 #1 の RFC 判断後に試験用 HOME から Chromium が見つからず中断。キャッシュ位置を明示して existing2 で全判断200。webold で画面の採択と保存も確認。 |
| 08 | 成功 | created で A #2 生成、RFC・Contract・Plan・開始・署名済み成果物の取得と判断200。webnew は復旧した #4 での画面採択。 |
| 09 | 成功 | sent で A #4 作成201直後に応答遮断し202。停止・台帳と DB 複製・再起動、認証前401、再認証後に閉鎖済み #4 を全状態から照合。settle の同一操作2回とも200。追加 POST 0。recovery.json で入力ダイジェストと一意な照合印を照合。 |
| 10 | 成功 | 09 の複製を毎回復元。empty、duplicate、edited は SQLite 複製の候補を変更。interrupted は2ページ目の通信を遮断。全て202、再起票0。 |
| 11 | 成功 | access の Issue 機能停止と member の実メンバー解除。直前の読取200、解除後は読取・起票・RFC 判断403、一覧から除外、判断未保存。 |
| 12 | 成功 | revoke で未確定コピーの認可 grant を削除。introspection と照合が401、自動採用・再起票0。 |
| 13 | 成功 | cancel と canceled。実同意画面で取消、access_denied、取消表示、セッションなし。後続の signed で回復。 |
| 14 | 成功 | failed は別アプリに無効な合成 secret を指定し交換400、失敗表示。signed は正常。 |
| 15 | 失敗 | access で期限を過去にして判断401。expirelog、expire2 は request なしの詳細 URL で一覧へ復帰。auth_return.go を照合し、direct で契約対象の request=rfc-版付き直リンクを試験。Cookie 喪失、401、再認証、同一依頼へ復帰。送信は最初の1回のみ、状態 ready を維持。通常の詳細 URL は一覧へ戻る。 |
| 16 | 部分 | 実接続の認証と RFC 画面28枚。Fixture の一覧・詳細・成果物の遅延、失敗、拒否、復帰など45枚。320・390・1440 CSS px。smoke.log、screens.log、fixture-幅-試験ソース行番号.png。タッチ模擬、キー、ARIA とフォーカス検査成功。実機と読み上げは下記の追加試験で成功。2.0.0 との最終比較は未実施。 |

設定時の補足。CLI 出力の引用符を含めた合成パスワードで401、引用符を除去し再実行。初期ブラウザー操作で Cancel が選択されたためボタン名を明示。初回の Cookie 全属性の型不一致は試験器で名前と値のみ取り込んで解消。これらの設定不備は製品の認可拒否として扱わない。

## 回帰・撤去

- go test -count=1 -race ./internal/server -run '^Test(GitHost|Gitea|FinalIssue|InitialPlanning|RemoteRFCRegistration|WP02OrdinaryController)'、go vet ./...、Web の npm run smoke は成功。go test -count=1 ./... は既存の TestGitCloneEnv_SkipsNonGitHubRemote が継承済み GIT_CONFIG_KEY_0 を検出。環境変数を PATH、USER、HOME、TMPDIR と GOPROXY=off に限定し、対象試験と全体を再実行して成功（33パッケージ）。initial-go-failure.log、clean.log。期待値変更なし。
- 前段で API GET 646、introspection 340、正規 token 交換42（意図した失敗1を含む）、旧経路1。別途、準備・確認の直接 GET は4回。Issue 作成は初期 #1 各1、検証中 A 2、B 0。A #3 は合成 PR。2時間以内。追加費用なし。
- OAuth アプリと writer token の DELETE は各204。DB の access_token、oauth2_grant、oauth2_authorization_code は全て0。前段と Gitea を停止し3ポート閉鎖を確認。試験用 DB と複製、秘密値、証明書、バイナリを含む一時ディレクトリの削除を確認。teardown.log。
- 合成証拠90件は Git 管理外、所有者のみ閲覧可。SHA256SUMS の SHA-256 は `9bf2c83421367f9b9cede82906395f1aaada55b1c1cb195bba38b7a22cf1f4ac`。照合は証拠ディレクトリで shasum -a 256 -c SHA256SUMS。保存はレビュー用に2027-01-16までを目安とし自動削除未設定。ソース控えは最終試験器の確認用。試験途中の版すべてを再実行できる配布物ではない。原証拠は PR に含めない。

### 16 補足検査

Gitea の合成セッションを設定し、Chromium 149 の Accessibility.getFullAXTree で、ナビとアカウントのボタン名・開閉状態が支援技術に公開されるか確認した。画面幅 320・390・1440 CSS px で順に15・15・6回成功。タップ、キー、フォーカス復帰、日英切替、サインアウトも確認した。初回はブラウザー内の静的応答だけでサインアウト後の遷移がタイムアウトし、同じ静的ファイルをループバックで配信して再試験した。試験サーバーと一時コピーは撤去済み。

追加の操作記録・画像8枚・試験ソースは tmp/v04-20261217-ax/ に分離し、SHA256SUMS で照合した。先の90件と同じ保管範囲。SHA256SUMS の SHA-256 は `dfd7d9fc1139bff2494c79fed7724835bb786c61a314c74f325f86775276794d`。

### 16 実機での再開と終了

2026-12-17、同一のプライベート Wi-Fi 上で利用者が iPhone の Safari と VoiceOver を操作した。Gitea 設定の合成 API と既存の画面を一時配信。実 Gitea や資格は再配信せず、実機の対象は画面操作と読み上げに限定した。配信 JS・CSS と専用ツリーのファイルは SHA-256 一致。開閉と幅を記録するスクリプトを試験用 HTML に加えた。

- 操作者がナビとアカウントの名前、展開・折りたたみの読み上げ、アカウントを閉じた後の @owner への焦点復帰を確認。開閉順を events.log と照合した。
- プロジェクト一覧への復帰と横のはみ出しなし、タブ閉鎖を操作者が確認。画面幅・文書幅はともに390 CSS px。
- 画像は先の Chromium 検査、実機は観測ログと操作者の報告を使用。実機の画像と音声は収録していない。サーバー正常終了、ポート閉鎖、配信用コピーと一時 URL のファイル削除を確認。
- tmp/v04-20261217-phone/ に observation.md、events.log、assets.sha256、fixture-source.txt を所有者限定で保存。SHA256SUMS の SHA-256 は 14a90790da278d8679df03ec5ec226649bcc9f637de85fe71a79a95b4e342ba1。先の証拠と同じ保管範囲。

開発窓 V-04 の実機待ちは解消。実機での実 OAuth 全経路、配備環境での確認、V-F、独立検証、正式受入はこの結果に含めない。

## WP-04 独立検証の引継ぎ

[Phase の役割分担](https://github.com/hakobune8/arun/issues/474#issuecomment-7396713095) に従い、候補作成から分離した検証担当が別の作業領域と新しい台帳・資格を使う。以下は着手準備。検証結果、署名、正式な判断は未登録。

1. **版の固定**　PR 本文に記載した head SHA を取得し、CI の head と一致することを確認する。基点は `2bb027d98527207eb479842854e257858af96396`。下記の diff が空なら開発窓 B と同じ製品・試験コード。差があれば対象ケースを再選定する。
2. **再現**　[WP-04 の設定とローカル検査](arun-2.1-wp-04.md) を参照。旧経路が模擬側でも通っていたため、独立した Gitea 28 系で先に 01〜05 を実施し、認可コード交換先、実効 scope、同番号の分離、公開 B での直接拒否と監査を確認する。G704 の2箇所は台帳の管理権限、TLS、プロキシと送信先も検査する。指定外拒否を証明できなければ起票前に停止し C6 に戻す。
3. **両受付と復旧**　[着手票](arun-2.1-v04-readiness.md) の 06〜12 を新しい操作 ID で実施。既存指定と起票の双方で対象版と本人の判断保存を照合する。応答喪失時は保存直後の回復点を確保し、再起動・再認証・同一操作再送で起票1件、曖昧時と失効時の追加起票0件を台帳と Gitea の双方で確認する。
4. **画面と証拠**　13〜16 は取消、失敗、依頼 ID 付き復帰、権限喪失、操作自動再送0件、狭幅のタッチ・焦点・読み上げを分ける。本人、候補 SHA、構成と入力の digest、実物と Fixture、初回・修正・再実行・未実施・残件を紐付ける。共有回帰は重複集計しない。資格失効・撤去結果も残す。

```sh
git rev-parse HEAD
git diff --exit-code d289d921067e8196716e7b627d134b6f83a271a2 HEAD -- . ':(exclude)docs/**'
go test -count=1 -race ./internal/server -run '^Test(GitHost|Gitea)'
```

実接続の対象・上限・期限・保管先は IP §5 と照合する。開発窓の資格は撤去済み。権限のある保管先で原証拠を参照する場合は、上記3つの一覧のハッシュを先に照合し、各ディレクトリで `shasum -a 256 -c SHA256SUMS` を実行する。開発側の合成署名や CI 成功を独立検証の結果に転記しない。
