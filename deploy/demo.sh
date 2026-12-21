#!/usr/bin/env bash
# 一条命令启动插件 demo 的后端：建库、模拟 VipOps、rpc、worker、devgw，发布示例任务类型并推送三个样例任务。
#
#   ./deploy/demo.sh                              # 默认连 127.0.0.1:3306，root 无密码
#   WB_MYSQL='root:pass@tcp(127.0.0.1:3306)' ./deploy/demo.sh
#   RESET=1 ./deploy/demo.sh                      # 先清空 demo 库
#
# 只使用独立的库 wb_plugin_demo 与 wb_plugin_demo_biz，不碰已有的 ai_workbench。
# 前端另开一个终端：cd web && npm ci && npm run dev，然后打开 http://127.0.0.1:5173
set -euo pipefail
cd "$(dirname "$0")/.."
export WB_MYSQL="${WB_MYSQL:-root:@tcp(127.0.0.1:3306)}"
tmp="$(mktemp -d)"
trap 'trap - EXIT; kill $(jobs -p) 2>/dev/null || true; rm -rf "$tmp"' EXIT INT TERM

go build -o "$tmp/" ./app/rpc ./app/worker ./cmd/devgw ./cmd/wbctl ./cmd/mockvipops ./cmd/demodb
"$tmp/demodb" ${RESET:+-reset}

esc="$(printf '%s' "$WB_MYSQL" | sed 's/[&|\\]/\\&/g')"
for f in app/rpc/etc/workbench.yaml app/worker/etc/worker.yaml; do
  sed -e "s|root:@tcp(127.0.0.1:3306)/ai_workbench|$esc/wb_plugin_demo|" -e "s|root:@tcp(127.0.0.1:3306)/biz_mock|$esc/wb_plugin_demo_biz|" \
      -e 's|Interval: 30s|Interval: 3s|' "$f" > "$tmp/$(basename "$f")"
done

"$tmp/mockvipops" & "$tmp/rpc" -f "$tmp/workbench.yaml" & "$tmp/worker" -f "$tmp/worker.yaml" & "$tmp/devgw" &
"$tmp/wbctl" publish -f "$tmp/worker.yaml" examples/task_types/*.yaml

push() { # key fields
  curl -sf --retry 20 --retry-connrefused --retry-all-errors --retry-delay 1 -o /dev/null -H 'Content-Type: application/json' -H 'X-Dev-User: ops@example.com' \
    http://127.0.0.1:8088/byai_platform/api/v1/ingest/push \
    -d "{\"task_type\":\"vip_large_withdraw\",\"key\":\"$1\",\"op\":\"upsert\",\"occurred_at\":\"$(date +%s)000\",\"fields_json\":\"$(printf '%s' "$2" | base64 | tr -d '\n')\"}"
}
now="$(date +%s)"
push demo-1 "{\"uid\":\"10000001\",\"site_id\":\"BYBIT\",\"vip_level\":\"VIP 3\",\"net_withdraw\":\"52000.10\",\"coin\":\"USDT\",\"detected_at\":\"$now\"}"
push demo-2 "{\"uid\":\"10000002\",\"vip_level\":\"VIP 2\",\"net_withdraw\":\"18800.00\",\"coin\":\"USDT\",\"detected_at\":\"$now\"}"
push demo-3 "{\"uid\":\"10000004\",\"site_id\":\"EU\",\"vip_level\":\"VIP 1\",\"net_withdraw\":\"9100.50\",\"coin\":\"USDT\",\"detected_at\":\"$now\"}"
remind() {
  curl -sf -o /dev/null -H 'Content-Type: application/json' -H 'X-Dev-User: ops@example.com' \
    http://127.0.0.1:8088/byai_platform/api/v1/ingest/push \
    -d "{\"task_type\":\"vip_gift_reminder\",\"key\":\"$1\",\"op\":\"upsert\",\"occurred_at\":\"$(date +%s)000\",\"fields_json\":\"$(printf '%s' "$2" | base64 | tr -d '\n')\"}"
}
remind gift-1 "{\"uid\":\"10000001\",\"site_id\":\"BYBIT\",\"vip_level\":\"VIP 3\",\"reason\":\"客户下周生日\",\"event_at\":\"$now\"}"
echo
echo "demo 后端已就绪。打开前端后在右上角切换身份：rm.alice（RM）、coe.frank（COE）、ops（Admin）"
wait
