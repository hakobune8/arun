#!/bin/sh
set -eu

# Render the official RDAD v0.4 reference pinned by Final PD v0.5.
revision='d9eafbbbbf86c76a125555b9c2eb214dbbe736f2'
source_url="https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/$revision/RDAD-v0.4.md"
practice_url="https://gist.github.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/$revision#file-rdad-v0-4-practice-template-md"
expected='d82dd950293d6063e05691b67c4e96719089fceb92c327ae7e3c9511b354b0e5'
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
destination="$script_dir/../public/rdad-v0.4.html"
source_file=${1:?Provide the Markdown file from the pinned RDAD v0.4 URL}
actual=$(shasum -a 256 < "$source_file")
if [ "${actual%% *}" != "$expected" ]; then
  printf '%s\n' 'The Markdown does not match the pinned RDAD v0.4 specification.' >&2
  exit 1
fi

temporary=$(mktemp "$destination.XXXXXX")
trap 'rm -f "$temporary"' EXIT
document_title=$(sed -n '1s/^# //p' "$source_file")
sed '1d' "$source_file" | pandoc --from=gfm-raw_html --to=html5 --standalone --toc --toc-depth=2 \
  --template="$script_dir/rdad-reference.html" --metadata "title=$document_title" \
  --metadata "source-url=$source_url" --metadata "source-sha256=$expected" \
  --metadata "source-revision=$revision" --metadata "short-revision=$(printf '%.7s' "$revision")" \
  --metadata "practice-url=$practice_url" --output "$temporary"
chmod 644 "$temporary"
mv "$temporary" "$destination"
