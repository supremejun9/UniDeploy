#!/usr/bin/env bash
# UniDeploy 安全扫描器标准化镜像一键构建脚本（支持内网本地产物复用 + 全新环境公网自动下载 + 离线打包导出）
#
# 用法示例：
#   1) 推送至目标私有仓库（如新环境 Harbor）：
#      SCANNER_REGISTRY_PREFIX=harbor.new-env.local/base bash deploy/docker/scanners/build-and-push.sh
#   2) 仅本地构建并导出离线 tar.gz（供无外网环境 docker load / ctr import）：
#      bash deploy/docker/scanners/build-and-push.sh --local-only --export ./unideploy-scanners-offline.tar.gz
#   3) 可选环境变量覆盖：
#      SCANNER_REGISTRY_PREFIX  目标镜像前缀（默认 unideploy）
#      TARGET_ARCH              目标架构 amd64|arm64（默认按宿主机自动探测）
#      SONAR_SCANNER_VERSION    SonarScanner CLI 版本（默认 6.2.1.4610）
#      CODEQL_BUNDLE_VERSION    CodeQL Bundle 版本（默认 v2.25.6；公网下载时使用对应 Release tag）
#      MURPHYSEC_BIN            本地已有 murphysec 二进制路径（默认 /usr/bin/murphysec，不存在则公网自动下载）
#      CODEQL_DIR               本地已有 codeql CLI 目录（默认 /opt/codeql，不存在则公网自动下载 Bundle）
#      CODEQL_RULES_DIR         本地已有 codeql 规则库目录（默认 /opt/codeqlrules，不存在则复用官方 Bundle 内置 qlpacks）
#      MONKEYCODE_SDK_DIR       本地已有 monkeycodescan SDK 目录（默认 /data/codeql/monkeycodescan，不存在则留空占位）
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REGISTRY_PREFIX="${SCANNER_REGISTRY_PREFIX:-unideploy}"
LOCAL_ONLY=false
EXPORT_ARCHIVE=""
SONAR_VER="${SONAR_SCANNER_VERSION:-6.2.1.4610}"
CODEQL_TAG="${CODEQL_BUNDLE_VERSION:-v2.25.6}"
MURPHYSEC_BIN="${MURPHYSEC_BIN:-/usr/bin/murphysec}"
CODEQL_DIR="${CODEQL_DIR:-/opt/codeql}"
CODEQL_RULES_DIR="${CODEQL_RULES_DIR:-/opt/codeqlrules}"
MONKEYCODE_SDK_DIR="${MONKEYCODE_SDK_DIR:-/data/codeql/monkeycodescan}"
APK_MIRROR="${APK_MIRROR:-mirrors.aliyun.com}"
APT_MIRROR="${APT_MIRROR:-mirrors.aliyun.com}"
REQUIRE_DOWNLOAD_SHA256="${REQUIRE_DOWNLOAD_SHA256:-false}"

sha256_of_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

verify_download_sha256() {
  local file="$1" expected="$2" label="$3"
  local actual
  actual="$(sha256_of_file "$file")"
  if [ -n "$expected" ]; then
    if [ "${actual}" != "${expected}" ]; then
      echo "错误: ${label} SHA256 校验失败！期望=${expected} 实际=${actual}" >&2
      exit 1
    fi
    echo "  -> ${label} SHA256 校验通过: ${actual}"
  elif [ "${REQUIRE_DOWNLOAD_SHA256}" = "true" ]; then
    echo "错误: 已开启 REQUIRE_DOWNLOAD_SHA256=true，但未提供 ${label} 的期望 SHA256（实际=${actual}）" >&2
    exit 1
  else
    echo "  -> ${label} SHA256: ${actual}（可通过环境变量传入期望值强制校验）"
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --local-only)
      LOCAL_ONLY=true
      shift
      ;;
    --export)
      EXPORT_ARCHIVE="${2:-}"
      [ -n "$EXPORT_ARCHIVE" ] || { echo "--export 需要指定输出 tar.gz 路径" >&2; exit 1; }
      shift 2
      ;;
    -h|--help)
      sed -n '2,20p' "$0"
      exit 0
      ;;
    *)
      echo "未知参数: $1" >&2
      exit 1
      ;;
  esac
done

case "${TARGET_ARCH:-$(uname -m)}" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *) echo "不支持的目标架构: ${TARGET_ARCH:-$(uname -m)}" >&2; exit 1 ;;
esac

WORK_DIR="$(mktemp -d /tmp/ud-scanners-build.XXXXXX)"
trap 'rm -rf "$WORK_DIR"' EXIT

IMG_MURPHY="${REGISTRY_PREFIX}/unideploy-scanner-murphysec:v1"
IMG_SONAR="${REGISTRY_PREFIX}/unideploy-scanner-sonar:v1"
IMG_BUNDLE="${REGISTRY_PREFIX}/unideploy-codeql-bundle:${CODEQL_TAG}"
IMG_CODEQL="${REGISTRY_PREFIX}/unideploy-scanner-codeql:v1"

echo "[1/5] 编译零依赖静态传输助手 ud-transfer (linux/${ARCH})..."
if command -v go >/dev/null 2>&1; then
  CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -ldflags="-s -w" \
    -o "${WORK_DIR}/ud-transfer" "${SCRIPT_DIR}/ud-transfer/main.go"
elif [ -x "/tmp/ud-transfer-${ARCH}" ]; then
  cp "/tmp/ud-transfer-${ARCH}" "${WORK_DIR}/ud-transfer"
else
  echo "缺少 go 工具链（需要 Go >= 1.22）或预编译 /tmp/ud-transfer-${ARCH}" >&2
  exit 1
fi
chmod +x "${WORK_DIR}/ud-transfer"

echo "[2/5] 构建 ${IMG_MURPHY}..."
mkdir -p "${WORK_DIR}/murphy"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/murphy/ud-transfer"
if [ -x "${MURPHYSEC_BIN}" ]; then
  echo "  -> 使用本地二进制: ${MURPHYSEC_BIN}"
  cp "${MURPHYSEC_BIN}" "${WORK_DIR}/murphy/murphysec"
else
  MURPHY_URL="${MURPHYSEC_DOWNLOAD_URL:-https://s.murphysec.com/release/murphysec-linux-${ARCH}}"
  echo "  -> 本地未找到 ${MURPHYSEC_BIN}，正在从官方源下载: ${MURPHY_URL}"
  curl -fsSL "${MURPHY_URL}" -o "${WORK_DIR}/murphy/murphysec"
  verify_download_sha256 "${WORK_DIR}/murphy/murphysec" "${MURPHYSEC_SHA256:-}" "murphysec"
fi
chmod +x "${WORK_DIR}/murphy/murphysec"
docker build --platform "linux/${ARCH}" \
  --build-arg "APT_MIRROR=${APT_MIRROR}" \
  -f "${SCRIPT_DIR}/scanner-murphysec.Dockerfile" \
  -t "${IMG_MURPHY}" "${WORK_DIR}/murphy"

echo "[3/5] 构建 ${IMG_SONAR}..."
mkdir -p "${WORK_DIR}/sonar"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/sonar/ud-transfer"
SONAR_URL="${SONAR_SCANNER_DOWNLOAD_URL:-https://repo1.maven.org/maven2/org/sonarsource/scanner/cli/sonar-scanner-cli/${SONAR_VER}/sonar-scanner-cli-${SONAR_VER}.zip}"
echo "  -> 下载 SonarScanner CLI ${SONAR_VER}..."
curl -fsSL "${SONAR_URL}" -o "${WORK_DIR}/sonar/scanner.zip"
SONAR_EXPECTED_SHA="${SONAR_SCANNER_SHA256:-}"
if [ -z "${SONAR_EXPECTED_SHA}" ] && [ -z "${SONAR_SCANNER_DOWNLOAD_URL:-}" ]; then
  SONAR_EXPECTED_SHA="$(curl -fsSL "${SONAR_URL}.sha256" 2>/dev/null | awk '{print $1}' || true)"
fi
verify_download_sha256 "${WORK_DIR}/sonar/scanner.zip" "${SONAR_EXPECTED_SHA}" "sonar-scanner-cli-${SONAR_VER}.zip"
unzip -q "${WORK_DIR}/sonar/scanner.zip" -d "${WORK_DIR}/sonar/"
mv "${WORK_DIR}/sonar/sonar-scanner-${SONAR_VER}" "${WORK_DIR}/sonar/sonar-scanner"
docker build --platform "linux/${ARCH}" \
  --build-arg "APK_MIRROR=${APK_MIRROR}" \
  -f "${SCRIPT_DIR}/scanner-sonar.Dockerfile" \
  -t "${IMG_SONAR}" "${WORK_DIR}/sonar"

echo "[4/5] 构建 ${IMG_BUNDLE}..."
mkdir -p "${WORK_DIR}/bundle"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/bundle/ud-transfer"
if [ -x "${CODEQL_DIR}/codeql" ]; then
  echo "  -> 使用本地 CodeQL 目录: ${CODEQL_DIR}"
  cp -a "${CODEQL_DIR}" "${WORK_DIR}/bundle/codeql"
else
  if [ "${ARCH}" = "arm64" ] && [ -z "${CODEQL_BUNDLE_DOWNLOAD_URL:-}" ]; then
    echo "错误: GitHub CodeQL 官方 Release 仅提供 x86_64 (linux64) Bundle，直接打入 linux/arm64 镜像会导致 exec format error。" >&2
    echo "请改用 TARGET_ARCH=amd64 构建（或在 arm64 节点通过本地 CODEQL_DIR / CODEQL_BUNDLE_DOWNLOAD_URL 提供对应架构包）。" >&2
    exit 1
  fi
  # GitHub CodeQL Action Release tag 格式为 codeql-bundle-v2.25.6（无前置 v 时自动补全）
  BUNDLE_URL="${CODEQL_BUNDLE_DOWNLOAD_URL:-https://github.com/github/codeql-action/releases/download/codeql-bundle-${CODEQL_TAG}/codeql-bundle-linux64.tar.gz}"
  echo "  -> 本地未找到 ${CODEQL_DIR}，正在从 GitHub Release 下载官方 CodeQL Bundle: ${BUNDLE_URL}"
  curl -fsSL "${BUNDLE_URL}" -o "${WORK_DIR}/codeql-bundle.tar.gz"
  verify_download_sha256 "${WORK_DIR}/codeql-bundle.tar.gz" "${CODEQL_BUNDLE_SHA256:-}" "codeql-bundle-${CODEQL_TAG}"
  tar -xzf "${WORK_DIR}/codeql-bundle.tar.gz" -C "${WORK_DIR}/bundle"
fi
docker build --platform "linux/${ARCH}" \
  --build-arg "APK_MIRROR=${APK_MIRROR}" \
  -f "${SCRIPT_DIR}/codeql-bundle.Dockerfile" \
  -t "${IMG_BUNDLE}" "${WORK_DIR}/bundle"

echo "[5/5] 构建 ${IMG_CODEQL}..."
mkdir -p "${WORK_DIR}/codeql/codeqlrules" "${WORK_DIR}/codeql/monkeycodescan"
cp "${WORK_DIR}/ud-transfer" "${WORK_DIR}/codeql/ud-transfer"
cp -a "${WORK_DIR}/bundle/codeql" "${WORK_DIR}/codeql/codeql"
if [ -d "${CODEQL_RULES_DIR}" ]; then
  echo "  -> 打包本地 CodeQL 规则目录: ${CODEQL_RULES_DIR}"
  for d in java javascript go python ql shared misc config; do
    [ -e "${CODEQL_RULES_DIR}/$d" ] && cp -a "${CODEQL_RULES_DIR}/$d" "${WORK_DIR}/codeql/codeqlrules/"
  done
  for f in codeql-workspace.yml LICENSE README.md; do
    [ -f "${CODEQL_RULES_DIR}/$f" ] && cp -a "${CODEQL_RULES_DIR}/$f" "${WORK_DIR}/codeql/codeqlrules/"
  done
elif [ -d "${WORK_DIR}/bundle/codeql/qlpacks/codeql/java-queries" ]; then
  echo "  -> 未检测到独立 ${CODEQL_RULES_DIR}，将直接使用官方 Bundle 内置 qlpacks（可在扫描节点设置 queries_path=codeql/java-queries）"
  echo "builtin-qlpacks" > "${WORK_DIR}/codeql/codeqlrules/README.txt"
fi
if [ -f "${MONKEYCODE_SDK_DIR}/create_task.py" ]; then
  echo "  -> 打包 MonkeyCode SDK: ${MONKEYCODE_SDK_DIR}"
  cp -a "${MONKEYCODE_SDK_DIR}/create_task.py" "${MONKEYCODE_SDK_DIR}/monkeycode" "${WORK_DIR}/codeql/monkeycodescan/"
else
  echo "  -> 未检测到本地 MonkeyCode SDK (${MONKEYCODE_SDK_DIR})，以纯 CodeQL SARIF 模式构建（不影响 CodeQL 与 SonarQube 导入）"
  echo "monkeycode-sdk-not-bundled" > "${WORK_DIR}/codeql/monkeycodescan/README.txt"
fi
docker build --platform "linux/${ARCH}" \
  --build-arg "APT_MIRROR=${APT_MIRROR}" \
  -f "${SCRIPT_DIR}/scanner-codeql.Dockerfile" \
  -t "${IMG_CODEQL}" "${WORK_DIR}/codeql"

if [ "${LOCAL_ONLY}" = false ]; then
  echo "正在推送 4 个镜像至 ${REGISTRY_PREFIX}..."
  docker push "${IMG_MURPHY}"
  docker push "${IMG_SONAR}"
  docker push "${IMG_BUNDLE}"
  docker push "${IMG_CODEQL}"
fi

if [ -n "${EXPORT_ARCHIVE}" ]; then
  echo "正在导出离线镜像归档至 ${EXPORT_ARCHIVE}..."
  docker save "${IMG_MURPHY}" "${IMG_SONAR}" "${IMG_BUNDLE}" "${IMG_CODEQL}" | gzip > "${EXPORT_ARCHIVE}"
  echo "离线归档完成: ${EXPORT_ARCHIVE}"
fi

echo "全部 4 个安全扫描器镜像处理完成！"
