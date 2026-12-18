# V-08 一次資料と合成比較（2026-12-18 JST）

[IP v0.2 §4](arun-2.1-ip-v0.2.md) の事前検査。候補作成側、Darwin arm64、合成入力のみ。検証用の依存を製品に加えず、試験データの外部送信・課金推論・実サービス操作なし。実験を採用条件へ昇格しない。

## E-01 共有枠

[試験](../internal/rdad/shared_load_test.go) を Go 1.25.6 で `go test -race -v -count=1 -run '^TestSharedLoad$' ./internal/rdad` として再現できる。実装 63087c2 の対象 race 併走時の一巡。単一の模擬台帳、各案件1件、3 ms の模擬処理。単位は µs。待ちは共通開始から処理入口まで。応答 p95 は Busy 再試行を含む Start の最近順位、n はその呼出数。

| 案件 / 枠 | 待ち（開始順） | n | p95 | 総時間 | 最大並行 |
|---|---|---:|---:|---:|---:|
|1 / 1|2070|1|7650|7694|1|
|1 / 2|894|1|6164|6174|1|
|2 / 1|1557,6607|4|9210|13996|1|
|2 / 2|1432,2136|2|10145|10161|2|
|4 / 1|8739,16256,36552,50414|17|30313|62881|1|
|4 / 2|4293,6108,16484,19704|8|22273|33321|2|
|8 / 1|2863,72081,118406,151213,183221,221203,252695,287687|46|73608|307028|1|
|8 / 2|17181,22123,47286,64700,82923,113997,138274,154533|29|77100|175949|1|

30件完了、枠超過0。8案件で総時間は減ったが、2枠でも最大並行1で p95 は増えた。容量の推奨値は保留。実 Linux Native と PostgreSQL 17、受付起点の待ち、CPU秒・最大 RSS・行待ち・障害復旧は未測定。単一構成の測定後に V-F の2 Pod 引継ぎを別集計する。

## E-02 モデル・費用

- 基準の Qwen／vLLM／LiteLLM は [V-02](https://github.com/hakobune8/arun/issues/474#issuecomment-7607321292) のゲートウェイ読取 0.004654、起票 0.005698、合計 0.010352 USD のみ参照。上流帰属・埋め込み・Pilot 欠測は unknown。予約維持。独立検証済み WP の単価への転用不可。
- [Recursive の Flint 1.1](https://huggingface.co/RecursiveSI/flint-v1.1) は総39.8B、トークン当たり約2.5B 有効の MoE。BF16 全重み単純換算79.6 GB。[同社の NVFP4](https://huggingface.co/RecursiveSI/flint-v1.1-nvfp4) は Apache-2.0、約22.9 GB で専用対応ローダーが必要。[RTX 5090](https://www.nvidia.com/en-us/geforce/graphics-cards/50-series/rtx-5090/) の32 GBとの差約9.1 GBから KV キャッシュ・作業域を確保できるか未確認。[vLLM の量子化対応](https://docs.vllm.ai/en/latest/features/quantization/) だけではこの配布版・ツール形式・LiteLLM の組合せを保証できない。実機候補は NVFP4 とし、重み revision、ローダー、テンプレート、ツール往復を先に固定する。
- [AWS AI Factories FAQ](https://aws.amazon.com/about-aws/global-infrastructure/ai-factories/faqs/) は顧客施設の専用設備で Bedrock 経由の Claude を提供し、AWS が管理する。選択リージョンと接続し、親リージョンの管理 API を使う。価格は個別見積。完全オフライン運用、日本国内の対象施設・モデル提供、管理通信の内容と保管国、顧客による重み管理は確認できず。一般 Bedrock の国内提供から推定しない。[Bedrock 保持設定](https://docs.aws.amazon.com/bedrock/latest/userguide/data-retention.html) では none と保持必須モデルの組合せは拒否される。対象施設での適用、保持・削除・契約・費用上限の書面確認まで採用保留。
- 同一 RFC・Contract・Harness による実行は未実施。初回受入率、ツール成功率、VRAM、実効 Context、総時間、権限逸脱、版付き価格表と再試行込み実費は全て未測定。性能順位を付けない。

## E-03・04 再現と結果

[合成入力と比較器](../scripts/v08/) を使用。Python 3.12.11 の隔離環境に PyPI の duckdb 2.0.1、cedarpy 4.12.2 を入れ、OPA 1.23.3 darwin arm64 の絶対パスを OPA に指定。制御 DB や資格へのアクセス不要。実行時の SHA-256 は _duckdb.abi3.so が `625cd5778e1b2f104d518f5d240b4cfe5ef9308e09afbf573bab5abcc9a27ced`、cedarpy の _internal が `a9e7207090f45fa8e36d23ec0e8a8915ab578e4c6c623e19ad4cb8190792b32e`、OPA が `25bb390076004088c21f5f8ecf99ff75f3d7510a208217301d8d009bc7d384f1`。

```sh
go test -count=1 -v -run 'TestWP07ReviewComparison|TestAC08LocalSearchRebuildAndLiveAuthorization' ./internal/rdad/admission
OPA_TELEMETRY_OPTOUT=1 python scripts/v08/compare.py
```

[DuckDB と Parquet](https://duckdb.org/docs/stable/data/parquet/overview) で CSV 5行を2回独立に変換・再読込。b2 の完全重複を除き4試行、初回合格2、独立合格3 WP。B の初回失敗を含む既知額0.60 USD。C 欠測により総額・単価とも unknown。両回一致。分析用の一時領域だけに書き、再構築可能。実証拠の取込・保管形式変更なし。

[現行 Catalog と読取専用の操作制限](../internal/rdad/admission/v08_test.go)、[OPA](https://www.openpolicyagent.org/docs/policy-language)、[Cedar](https://docs.cedarpolicy.com/auth/authorization.html) は同じ owner と資料 source 版1で6件一致。許可・再構築後のみ可、別 repo・失効・Gate 上書き・同内容別権限は拒否。Gate 上書きは操作種別で拒否し、実 Gate 更新は行わない。再構築は固定入力から再生成。ローカルのキー検索と repo→資料版→出典の辺をたどる模擬検索は、許可2件のみ fixture:alpha/source@1、残りは出典なし。判断を検索の前に適用した試験で、検索製品固有の権限保証は評価外。

[Qdrant](https://qdrant.tech/documentation/search/filtering/) は条件で候補を絞り、アプリで原本の権限と版を再照合する。既存のメモリ索引で再構築・検索時失効を回帰。[AWS Context](https://docs.aws.amazon.com/context/latest/userguide/what-is-capabilities.html) は検索・グラフ探索や出典付き取得を提供。元資料への再照会も考慮し、同期・失効伝播・再構築・課金・保管先を要確認。実サービスでの同条件検索、品質、実費は未測定。追加の認可運用・同期依存を正当化する差は得られず現行維持を推奨。実測の延期・欠測の受容はオーナー判断。
