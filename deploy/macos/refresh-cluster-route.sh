#!/bin/bash
# 仅修复原有集群主机路由的过期接口地址，不新增路由、不改变网关。
set -euo pipefail

task_target=10.80.8.5
task_expected_gateway=192.168.85.1
task_expected_interface=en0
task_check_only=0
if [ "${1:-}" = --check ]; then task_check_only=1; fi

task_read_state() {
  task_ip=$(/usr/sbin/ipconfig getifaddr "${task_expected_interface}" 2>/dev/null || true)
  [[ "${task_ip}" =~ ^192\.168\.85\.[0-9]{1,3}$ ]] || return 1
  task_route=$(/sbin/route -nv get "${task_target}" 2>/dev/null) || return 1
  task_destination=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*destination:/ {print $2; exit}')
  task_gateway=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*gateway:/ {print $2; exit}')
  task_interface=$(echo "${task_route}" | /usr/bin/awk '/^[[:space:]]*interface:/ {print $2; exit}')
  task_source=$(echo "${task_route}" | /usr/bin/awk '/sockaddrs:.*IFA/ {getline; print $NF; exit}')
  [ "${task_destination}" = "${task_target}" ] || return 1
  [ "${task_gateway}" = "${task_expected_gateway}" ] || return 1
  [ "${task_interface}" = "${task_expected_interface}" ] || return 1
  echo "${task_route}" | /usr/bin/grep -q 'flags:.*STATIC' || return 1
  [[ "${task_source}" =~ ^192\.168\.85\.[0-9]{1,3}$ ]] || return 1
}

if ! task_read_state; then
  if [ "${task_check_only}" = 1 ]; then echo "当前网络或路由不符合原 Wi-Fi 路径，保持设置。"; fi
  exit 0
fi
if [ "${task_check_only}" = 1 ]; then
  echo "Wi-Fi 当前地址：${task_ip}；集群路由关联地址：${task_source}"
  if [ "${task_source}" != "${task_ip}" ]; then echo "路由地址已过期，需要更新。"; fi
  exit 0
fi
if [ "${task_source}" = "${task_ip}" ]; then exit 0; fi
if [ "$(/usr/bin/id -u)" != 0 ]; then
  echo "更新单条集群路由需要管理员授权。"
  exit 1
fi

# 复核 DHCP 和路由，避免检查期间网络发生变化。
task_previous_ip="${task_ip}"
task_previous_source="${task_source}"
if ! task_read_state; then exit 0; fi
if [ "${task_ip}" != "${task_previous_ip}" ] || [ "${task_source}" != "${task_previous_source}" ]; then exit 0; fi
if /sbin/route -n change -host "${task_target}" "${task_expected_gateway}" -ifa "${task_ip}"; then
  echo "$(/bin/date '+%Y-%m-%d %H:%M:%S') 集群路由本机地址已更新：${task_previous_source} -> ${task_ip}"
else
  echo "集群路由更新失败，下次检查会重试。" >&2
  exit 1
fi
