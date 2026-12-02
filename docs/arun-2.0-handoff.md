# RDAD の引継ぎ

別の担当者に作業を渡す際に、Goal、Scope、Baseline、Authority、Gates、Evidence、Repository、Completion を一つの文書にまとめます。形式版は `1` です。新規文書は [RDAD v0.4 正式仕様](https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/d9eafbbbbf86c76a125555b9c2eb214dbbe736f2/RDAD-v0.4.md) の `0.4+d9eafbbbbf86c76a125555b9c2eb214dbbe736f2` を使います。固定 draft の文書は当時の版と本文を保持して変換できます。

[Markdown の例](../examples/final/rdad-handoff.md) は架空のプロジェクトです。ファイルを UTF-8・LF で記述し、リポジトリのルートで次を実行します。

```sh
python3 scripts/rdad-handoff.py to-json examples/final/rdad-handoff.md > handoff.json
python3 scripts/rdad-handoff.py to-markdown handoff.json > handoff.md
```

JSON では `formatVersion` と `rdadVersion` に続く `sections` に、例の八見出しと同じ名前で本文を入れます。本文は Markdown 文字列です。Markdown の八見出しは専用なので、本文では別の名前か第3レベル以深の見出しを使います。未知版、必須項目の欠落、空の本文、重複はエラーになります。

担当者は証拠と判断の参照先を開き、対象版、現行の許可、次に担当する操作を照合します。変換はローカルのファイルを読み、標準出力に文書を出します。受け取った文書は引継ぎの参照用で、操作の許可は対象環境の現行の承認記録で確認します。秘密、個人環境のパス、内部 DB の主キーは記載せず、対象 repo・ref、commit、閲覧権限付きの証拠へのリンクを使います。
