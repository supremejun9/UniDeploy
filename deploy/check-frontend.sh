#!/bin/bash
# HTTP 200 的入口页可能引用不存在的 JS；同时检查资源状态和 MIME 类型。
set -euo pipefail
base_url="${1:-http://localhost}"
page="$(curl --noproxy '*' -fsS --max-time 2 -H 'Cache-Control: no-cache' "$base_url/")"
assets="$(printf '%s\n' "$page" | tr '"' '\n' | awk '/^\/assets\/[^?]+\.(js|css)$/ { print }')"
if ! printf '%s\n' "$assets" | grep -q '\.js$'; then
  echo "前端入口页缺少 JS 资源。" >&2
  exit 1
fi
while IFS= read -r asset; do
  [ -n "$asset" ] || continue
  if ! content_type="$(curl --noproxy '*' -fsS --max-time 2 -o /dev/null -w '%{content_type}' "$base_url$asset")"; then
    echo "前端资源 $asset 无法加载。" >&2
    exit 1
  fi
  case "$asset:${content_type%%;*}" in
    *.js:application/javascript|*.js:text/javascript|*.css:text/css) ;;
    *) echo "前端资源 $asset 类型异常：$content_type" >&2; exit 1 ;;
  esac
done <<< "$assets"
