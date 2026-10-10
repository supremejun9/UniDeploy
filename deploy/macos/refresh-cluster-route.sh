#!/bin/bash
# 仅维护已知办公网络上 10.80.8.5 的单主机路由，不修改默认路由或 VPN 网段。
set -euo pipefail

task_target=10.80.8.5
task_expected_gateway=192.168.85.1
task_expected_interface=en0
task_check_only=0
case "${1:-}" in
  --check) task_check_only=1 ;;
  '') ;;
  *) echo "用法：$0 [--check]" >&2; exit 2 ;;
esac

task_read_network() {
  task_ip=$(/usr/sbin/ipconfig getifaddr "${task_expected_interface}" 2>/dev/null || true)
  [[ "${task_ip}" =~ ^192\.168\.85\.[0-9]{1,3}$ ]] || return 1
  task_router=$(/usr/sbin/ipconfig getoption "${task_expected_interface}" router 2>/dev/null || true)
  [ "${task_router}" = "${task_expected_gateway}" ] || return 1
  # 网关必须可从物理网卡直接到达，不能通过 VPN 递归到达。
  task_gateway_route=$(/sbin/route -n get -ifscope "${task_expected_interface}" "${task_expected_gateway}" 2>/dev/null) || return 1
  echo "${task_gateway_route}" | /usr/bin/awk -v iface="${task_expected_interface}" '
    /^[[:space:]]*interface:/ { found = ($2 == iface) }
    END { exit !found }
  '
}

task_read_route() {
  task_route=$(/sbin/route -nv get "${task_target}" 2>/dev/null || true)
  task_destination=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*destination:/ {print $2; exit}')
  task_gateway=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*gateway:/ {print $2; exit}')
  task_interface=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*interface:/ {print $2; exit}')
  task_source=$(echo "${task_route}" | /usr/bin/awk '/sockaddrs:.*IFA/ {getline; print $NF; exit}')
  task_flags=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*flags:/ {print $0; exit}')
}

# macOS 可能返回静态路由派生的 WASCLONED 缓存项，不一定带 STATIC。
# 以实际目标、网关、接口和源地址为准，避免重复修改已正常的路由。
task_route_correct() {
  [ "${task_destination}" = "${task_target}" ] &&
    [ "${task_gateway}" = "${task_expected_gateway}" ] &&
    [ "${task_interface}" = "${task_expected_interface}" ] &&
    [ "${task_source}" = "${task_ip}" ] &&
    [[ "${task_flags}" == *HOST* ]]
}

if ! task_read_network; then
  if [ "${task_check_only}" = 1 ]; then echo "当前不是原办公网络（en0 / 192.168.85.0/24 / 网关 192.168.85.1），未修改路由。"; fi
  exit 0
fi
task_read_route
if [ "${task_check_only}" = 1 ]; then
  echo "物理网卡地址：${task_ip}；当前集群出口：${task_interface:-未知}；网关：${task_gateway:-无}；关联地址：${task_source:-未知}"
  if task_route_correct; then
    echo "集群固定路由正常。"
  else
    echo "集群固定路由缺失、出口不符或关联旧 IP，需要修复。"
  fi
  exit 0
fi
if task_route_correct; then exit 0; fi
if [ "$(/usr/bin/id -u)" != 0 ]; then
  echo "恢复单条集群路由需要管理员授权。" >&2
  exit 1
fi

# 先验证办公网卡路径；不因处于同名网段就盲目抢占 VPN 路由。
# 仅检查连通性，不发送凭据；HTTP 401/403 也说明已抵达 API。
# 跳过证书检查只用于这次无认证探测，平台自身的 TLS 校验不变。
task_http=$(/usr/bin/curl --interface "${task_expected_interface}" --noproxy '*' -k -s \
  --connect-timeout 3 --max-time 5 -o /dev/null -w '%{http_code}' \
  "https://${task_target}:6443/version" 2>/dev/null) || exit 0
[[ "${task_http}" =~ ^[1-5][0-9][0-9]$ ]] || exit 0

# 探测期间可能切换网络，重新确认 DHCP 地址和当前路由。
task_previous_ip="${task_ip}"
if ! task_read_network; then exit 0; fi
if [ "${task_ip}" != "${task_previous_ip}" ]; then exit 0; fi
task_read_route
if task_route_correct; then exit 0; fi
task_action=add
# 只 change 精确单主机路由，绝不修改匹配到的 10/8 等 VPN 网段路由。
if [ "${task_destination}" = "${task_target}" ] && [[ "${task_flags}" == *HOST* ]]; then
  task_action=change
fi
if ! /sbin/route -n "${task_action}" -host "${task_target}" "${task_expected_gateway}" \
  -ifp "${task_expected_interface}" -ifa "${task_ip}" -static; then
  echo "$(/bin/date '+%Y-%m-%d %H:%M:%S') 单主机路由修复失败，下次检查重试。" >&2
  exit 1
fi
task_read_route
if ! task_route_correct; then
  echo "$(/bin/date '+%Y-%m-%d %H:%M:%S') 修复后路由仍不符合预期，下次检查重试。" >&2
  exit 1
fi
echo "$(/bin/date '+%Y-%m-%d %H:%M:%S') 集群路由已恢复：${task_target} -> ${task_expected_gateway} / ${task_expected_interface} / ${task_ip}（${task_action}）"
