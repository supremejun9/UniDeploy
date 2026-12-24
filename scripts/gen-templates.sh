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

# 同步到后端内置 embed 目录，确保平台内「一键同步模板到 GitLab」与 templates-seed 同源一致
embed_dir="backend/internal/takeover/seedcharts/base"
mkdir -p "$embed_dir/templates"
cp templates-seed/_base/Chart.yaml.tpl "$embed_dir/Chart.yaml.tpl"
cp templates-seed/_base/values.yaml "$embed_dir/values.yaml"
cp templates-seed/_base/templates/_helpers.tpl \
  templates-seed/_base/templates/deployment.yaml \
  templates-seed/_base/templates/service.yaml \
  templates-seed/_base/templates/ingress.yaml \
  "$embed_dir/templates/"
echo "同步内置 embed 模板 $embed_dir"
