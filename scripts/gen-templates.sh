#!/usr/bin/env bash
# 从 templates-seed/_base 生成 4 套通用 Helm 模板到 templates-seed/<name>。
# 模板内容改动只改 _base，重跑本脚本即可同步 4 套。
set -euo pipefail
cd "$(dirname "$0")/.."

desc_for() {
  case "$1" in
    java-springboot) echo "Java / Spring Boot 应用通用 Helm 模板" ;;
    go-generic) echo "Go 应用通用 Helm 模板" ;;
    node-generic) echo "Node.js 应用通用 Helm 模板" ;;
    generic) echo "通用兜底 Helm 模板（任意应用）" ;;
  esac
}

for name in java-springboot go-generic node-generic generic; do
  dir="templates-seed/$name"
  mkdir -p "$dir/templates"
  sed -e "s|@NAME@|$name|" -e "s|@DESCRIPTION@|$(desc_for "$name")|" \
    templates-seed/_base/Chart.yaml.tpl > "$dir/Chart.yaml"
  cp templates-seed/_base/values.yaml "$dir/values.yaml"
  cp templates-seed/_base/templates/_helpers.tpl \
    templates-seed/_base/templates/deployment.yaml \
    templates-seed/_base/templates/service.yaml \
    templates-seed/_base/templates/ingress.yaml \
    "$dir/templates/"
  echo "生成 $dir"
done
