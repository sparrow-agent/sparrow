#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/log" <<'LOG'
## v1.0.0-beta.2 - 2026-12-30

查看 [文档](./docs/a.md)、[官网](https://example.org) 和 [章节](#top)。

## v1.0.0-beta.1
旧版本

## v0.0.1
LOG
unset GITHUB_REPOSITORY PREV_TAG
extract() { bash scripts/extract-release-notes.sh "$1" "$tmp/log"; }
notes=$(PREV_TAG=v1.0.0-beta.1 extract v1.0.0-beta.2)
base=https://github.com/sparrow-agent/sparrow
[[ $notes == "查看 [文档]($base/blob/v1.0.0-beta.2/docs/a.md)、[官网](https://example.org) 和 [章节](#top)。"* ]]
[[ $notes == *"**Full Changelog**: $base/compare/v1.0.0-beta.1...v1.0.0-beta.2" && $notes != *旧版本* ]]
[[ $(extract v1.0.0-beta.1) == 旧版本 ]]
for bad in v0.0.1 v1.0.0; do
  if extract "$bad" 2>/dev/null; then exit 1; fi
done
