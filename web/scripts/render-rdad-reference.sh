#!/bin/sh
set -eu

# Render the exact draft approved for Final PD v0.2.
source_url='https://gist.githubusercontent.com/kazyamaz200/94595a2045a9562b9c804c17780fede9/raw/6252c2f5b624b61ac754f458523a97691df8ceb3/RDAD-v0.4-draft.md'
expected='2b35bc43946e40bc2ddce709a2ed645367e30ecd78af0a87edde4fb94b872c65'
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
destination="$script_dir/../public/rdad-v0.4-draft.html"
source_file=${1:?Provide the Markdown file from the pinned RDAD draft URL}
actual=$(shasum -a 256 < "$source_file")
if [ "${actual%% *}" != "$expected" ]; then
  printf '%s\n' 'The Markdown does not match the pinned RDAD draft.' >&2
  exit 1
fi

temporary=$(mktemp "$destination.XXXXXX")
trap 'rm -f "$temporary"' EXIT
document_title=$(sed -n '1s/^# //p' "$source_file")
sed '1d' "$source_file" | pandoc --from=gfm-raw_html --to=html5 --standalone --toc --toc-depth=2 \
  --template="$script_dir/rdad-reference.html" --metadata "title=$document_title" \
  --metadata "source-url=$source_url" --metadata "source-sha256=$expected" --output "$temporary"
chmod 644 "$temporary"
mv "$temporary" "$destination"
