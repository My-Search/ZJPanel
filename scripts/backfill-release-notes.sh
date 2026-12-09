#!/usr/bin/env bash
# 一次性回填历史 Release 正文：把只有 "**Full Changelog**" 链接的旧版本
# 替换为 scripts/release-notes.sh 生成的分类说明。已手写正文的版本不动。
# 用法：bash scripts/backfill-release-notes.sh [--dry-run]
set -eo pipefail

DRY_RUN=0
[[ "${1:-}" == "--dry-run" ]] && DRY_RUN=1

command -v gh >/dev/null || { echo "需要 gh CLI" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

updated=0
skipped=0
failed=0

# 逐版本处理：只取 tag 列表，正文由 gh 现场读，避免分页/编码坑
while IFS= read -r TAG; do
  [[ -z "$TAG" ]] && continue
  if ! gh release view "$TAG" --json body -q .body > "$TMP/body.md" 2>/dev/null; then
    echo "跳过（无 Release）: $TAG"
    skipped=$((skipped + 1))
    continue
  fi

  # 判定「只有 Full Changelog」：去掉空行与链接行后无实质内容
  SUBSTANCE="$(grep -v -E '^\s*$|^\*\*Full Changelog\*\*' "$TMP/body.md" || true)"
  if [[ -n "$SUBSTANCE" ]]; then
    skipped=$((skipped + 1))
    continue
  fi

  if ! bash scripts/release-notes.sh "$TAG" > "$TMP/notes.md" 2>/dev/null; then
    echo "生成失败: $TAG"
    failed=$((failed + 1))
    continue
  fi

  if ((DRY_RUN)); then
    echo "===== $TAG ====="
    cat "$TMP/notes.md"
    updated=$((updated + 1))
    continue
  fi

  if gh release edit "$TAG" --notes-file "$TMP/notes.md" >/dev/null 2>&1; then
    echo "已更新: $TAG"
    updated=$((updated + 1))
  else
    echo "更新失败: $TAG"
    failed=$((failed + 1))
  fi
done < <(gh release list --limit 300 --json tagName -q '.[].tagName' | sort -V)

echo "----"
echo "更新 $updated，跳过 $skipped，失败 $failed"