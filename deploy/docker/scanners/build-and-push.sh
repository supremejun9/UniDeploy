#!/usr/bin/env bash
# UniDeploy 安全扫描器标准化内网镜像一键构建与推送脚本
# 默认推送至内网 Harbor（如 zh-harbor.dev.bitv-ex.com/base），需在具备 /opt/codeql、/opt/codeqlrules、
# /usr/bin/murphysec 与 /data/codeql/monkeycodescan 的 x86_64 构建节点执行。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REGISTRY_PREFIX="${SCANNER_REGISTRY_PREFIX:-zh-harbor.dev.bitv-ex.com/base}"
WORK_DIR="$(mktemp -d /tmp/ud-scanners-build.XXXXXX)"
trap 'rm -rf "$WORK_DIR"' EXIT

echo "[1/5] 编译零依赖静态传输助手 ud-transfer..."
if command -v go >/dev/null 2>&1; then
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" \
    -o "${WORK_DIR}/ud-transfer" "${SCRIPT_DIR}/ud-transfer/main.go"
elif [ -x /tmp/ud-transfer-amd64 ]; then
  cp /tmp/ud-transfer-amd64 "${WORK_DIR}/ud-transfer"
else
  echo "缺少 go 环境或预编译 /tmp/ud-transfer-amd64" >&2
  exit 1
fi
chmod +x "${WORK_DIR}/ud-transfer"

echo "[2/5] 构建并推送 unideploy-scanner-murphysec:v1..."
mkdir -p "${WORK_DIR}/murphy"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/murphy/ud-transfer"
cp /usr/bin/murphysec "${WORK_DIR}/murphy/murphysec"
docker build -f "${SCRIPT_DIR}/scanner-murphysec.Dockerfile" \
  -t "${REGISTRY_PREFIX}/unideploy-scanner-murphysec:v1" "${WORK_DIR}/murphy"
docker push "${REGISTRY_PREFIX}/unideploy-scanner-murphysec:v1"

echo "[3/5] 构建并推送 unideploy-scanner-sonar:v1..."
mkdir -p "${WORK_DIR}/sonar"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/sonar/ud-transfer"
SONAR_VER="6.2.1.4610"
curl -fsSL "https://repo1.maven.org/maven2/org/sonarsource/scanner/cli/sonar-scanner-cli/${SONAR_VER}/sonar-scanner-cli-${SONAR_VER}.zip" \
  -o "${WORK_DIR}/sonar/scanner.zip"
unzip -q "${WORK_DIR}/sonar/scanner.zip" -d "${WORK_DIR}/sonar/"
mv "${WORK_DIR}/sonar/sonar-scanner-${SONAR_VER}" "${WORK_DIR}/sonar/sonar-scanner"
docker build -f "${SCRIPT_DIR}/scanner-sonar.Dockerfile" \
  -t "${REGISTRY_PREFIX}/unideploy-scanner-sonar:v1" "${WORK_DIR}/sonar"
docker push "${REGISTRY_PREFIX}/unideploy-scanner-sonar:v1"

echo "[4/5] 构建并推送 unideploy-codeql-bundle:v2.25.6..."
mkdir -p "${WORK_DIR}/bundle"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/bundle/ud-transfer"
cp -a /opt/codeql "${WORK_DIR}/bundle/codeql"
docker build -f "${SCRIPT_DIR}/codeql-bundle.Dockerfile" \
  -t "${REGISTRY_PREFIX}/unideploy-codeql-bundle:v2.25.6" "${WORK_DIR}/bundle"
docker push "${REGISTRY_PREFIX}/unideploy-codeql-bundle:v2.25.6"

echo "[5/5] 构建并推送 unideploy-scanner-codeql:v1（含 .qlx 预编译规则缓存）..."
mkdir -p "${WORK_DIR}/codeql/codeqlrules" "${WORK_DIR}/codeql/monkeycodescan"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/codeql/ud-transfer"
cp -a /opt/codeql "${WORK_DIR}/codeql/codeql"
for d in java javascript go python ql shared misc config; do
  [ -e "/opt/codeqlrules/$d" ] && cp -a "/opt/codeqlrules/$d" "${WORK_DIR}/codeql/codeqlrules/"
done
for f in codeql-workspace.yml LICENSE README.md; do
  [ -f "/opt/codeqlrules/$f" ] && cp -a "/opt/codeqlrules/$f" "${WORK_DIR}/codeql/codeqlrules/"
done
cp -a /data/codeql/monkeycodescan/create_task.py /data/codeql/monkeycodescan/monkeycode "${WORK_DIR}/codeql/monkeycodescan/"
docker build -f "${SCRIPT_DIR}/scanner-codeql.Dockerfile" \
  -t "${REGISTRY_PREFIX}/unideploy-scanner-codeql:v1" "${WORK_DIR}/codeql"
docker push "${REGISTRY_PREFIX}/unideploy-scanner-codeql:v1"

echo "全部 4 个扫描器镜像构建并推送成功！"
