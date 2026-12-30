#!/usr/bin/env bash
# 从 CHANGELOG.md 提取指定 tag 的更新记录，生成适用于 GitHub Release 的 Markdown。
#
# 用法:
#   bash scripts/extract-release-notes.sh <tag> [changelog_path]
#
# 环境变量:
#   GITHUB_REPOSITORY  仓库全名（默认 sparrow-agent/sparrow）
#   PREV_TAG           可选，上一版本 tag；非空时在末尾追加 Full Changelog 对比链接
set -euo pipefail

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  printf 'usage: %s <tag> [changelog_path]\n' "$0" >&2
  exit 2
fi

tag="$1"
changelog="${2:-CHANGELOG.md}"
repo="${GITHUB_REPOSITORY:-sparrow-agent/sparrow}"
prev_tag="${PREV_TAG:-}"

if [ ! -f "${changelog}" ]; then
  printf 'extract-release-notes: %s not found\n' "${changelog}" >&2
  exit 1
fi

python3 - "${tag}" "${changelog}" "${repo}" "${prev_tag}" <<'PYEOF'
import os
import re
import sys

tag, changelog_path, repo, prev_tag = sys.argv[1:5]

with open(changelog_path, encoding="utf-8") as f:
    lines = f.read().splitlines()

heading_re = re.compile(rf"^##\s+{re.escape(tag)}(?:\s|$)")
next_heading_re = re.compile(r"^##\s+")

collecting = False
found = False
section: list[str] = []

for line in lines:
    if not collecting:
        if heading_re.match(line):
            collecting = True
            found = True
        continue
    if next_heading_re.match(line):
        break
    section.append(line)

while section and not section[0].strip():
    section.pop(0)
while section and not section[-1].strip():
    section.pop()

if not found or not section:
    print(
        f"extract-release-notes: section for {tag} not found or empty in {changelog_path}",
        file=sys.stderr,
    )
    sys.exit(1)

body = "\n".join(section)

# 将相对路径的 Markdown 链接转换为 GitHub blob 绝对链接，避免在 Release 页面无法跳转。
link_re = re.compile(r"\]\(([^)]+)\)")


def rewrite_link(match: re.Match[str]) -> str:
    target = match.group(1).strip()
    if (
        target.startswith(("http://", "https://", "mailto:", "#", "/"))
        or "://" in target
    ):
        return match.group(0)
    clean_path = re.sub(r"^(?:\./)+", "", target)
    if not clean_path:
        return match.group(0)
    return f"](https://github.com/{repo}/blob/{tag}/{clean_path})"


if os.getenv("RAW_NOTES") != "1":
    body = link_re.sub(rewrite_link, body)

if prev_tag:
    body += f"\n\n**Full Changelog**: https://github.com/{repo}/compare/{prev_tag}...{tag}"

print(body)
PYEOF
