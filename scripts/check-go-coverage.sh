#!/usr/bin/env bash
# 校验 Go coverprofile 的总覆盖率与核心子包分包覆盖率红线。
# 用法: scripts/check-go-coverage.sh <coverage.out>
#
# 算法与 `go tool cover` 完全一致：按基本块 key (file:range) 合并多包 -coverpkg 命中，
# 统计各包已覆盖语句数 / 总语句数；阈值可通过环境变量覆盖以便渐进上调。
set -euo pipefail

PROFILE="${1:-coverage.out}"
if [ ! -f "$PROFILE" ]; then
  echo "覆盖率文件不存在: $PROFILE" >&2
  exit 1
fi

TOTAL_MIN="${COV_TOTAL_MIN:-55}"
# 核心安全/状态机子包分层阈值（包路径前缀相对于 internal/）
# 格式: "<subpkg>=<min_pct>"，冒号分隔，可在 CI 中按阶段上调
PKG_GATES="${COV_PKG_GATES:-netguard=60:middleware=55:pipeline=50:takeover=50:service=45:sshclient=25}"

awk -v total_min="$TOTAL_MIN" -v pkg_gates="$PKG_GATES" '
NR == 1 && /^mode:/ { next }
NF >= 3 {
  key = $1
  stmts = $2 + 0
  cnt = $3 + 0
  block_stmts[key] = stmts
  if (cnt > 0) {
    block_hit[key] = 1
  }
}
END {
  total_stmts = 0
  total_hit = 0
  for (key in block_stmts) {
    s = block_stmts[key]
    h = (key in block_hit) ? s : 0
    total_stmts += s
    total_hit += h

    # 从 github.com/unideploy/unideploy/internal/<subpkg>/... 提取顶层子包名
    file = key
    sub(/:.*/, "", file)
    if (index(file, "/internal/") > 0) {
      rel = file
      sub(/.*\/internal\//, "", rel)
      sub(/\/.*/, "", rel)
      pkg_stmts[rel] += s
      pkg_hit[rel] += h
    }
  }

  if (total_stmts == 0) {
    print "覆盖率文件无有效语句统计" > "/dev/stderr"
    exit 1
  }

  failed = 0
  total_pct = (total_hit * 100.0) / total_stmts
  printf "internal 总覆盖率（按语句加权）: %.1f%% (门禁 >= %s%%)\n", total_pct, total_min
  if (total_pct + 0 < total_min + 0) {
    printf "::error::internal 总覆盖率 %.1f%% 低于门禁阈值 %s%%\n", total_pct, total_min
    failed = 1
  }

  n = split(pkg_gates, gates, ":")
  for (i = 1; i <= n; i++) {
    if (gates[i] == "") continue
    split(gates[i], kv, "=")
    pkg = kv[1]
    min_pct = kv[2] + 0
    if (!(pkg in pkg_stmts) || pkg_stmts[pkg] == 0) {
      printf "  [skip] internal/%-14s 无采样语句\n", pkg
      continue
    }
    pct = (pkg_hit[pkg] * 100.0) / pkg_stmts[pkg]
    status = "OK"
    if (pct + 0 < min_pct) {
      status = "FAIL"
      failed = 1
      printf "::error::internal/%s 覆盖率 %.1f%% 低于核心包红线 %d%%\n", pkg, pct, min_pct
    }
    printf "  [%4s] internal/%-14s %5.1f%% (红线 >= %d%%, %d/%d stmts)\n", status, pkg, pct, min_pct, pkg_hit[pkg], pkg_stmts[pkg]
  }

  exit failed
}
' "$PROFILE"
