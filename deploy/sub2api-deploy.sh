#!/usr/bin/env bash
# sub2api-deploy.sh — 蓝绿部署（零停机）
# 用法:
#   sub2api-deploy /path/to/new/binary   部署新二进制到空闲槽位，冒烟通过后切 nginx
#   sub2api-deploy --rollback            把 nginx 切回上一个槽位
#   sub2api-deploy --status              查看当前槽位/端口/服务状态
set -euo pipefail

BASE=/opt/sub2api-kdy
SLOT_BLUE=8090
SLOT_GREEN=8091
NGINX_CONF=/etc/nginx/sites-available/ai.arcuchi.com
KEY_FILE=/etc/sub2api-deploy.key
STATE=$BASE/deploy-state
LOG=/var/log/sub2api-deploy.log
PUBLIC=https://ai.arcuchi.com

log() { echo "$(date '+%F %T') $*" | tee -a "$LOG"; }
die() { log "ERROR: $*"; exit 1; }

unit_for_port() { case "$1" in 8090) echo sub2api-kdy-blue;; 8091) echo sub2api-kdy-green;; *) die "未知端口 $1";; esac; }
dir_for_port()  { case "$1" in 8090) echo blue;; 8091) echo green;; *) die "未知端口 $1";; esac; }
other_port()    { case "$1" in 8090) echo 8091;; 8091) echo 8090;; *) die "未知端口 $1";; esac; }

active_port() {
  grep -oE 'server 127\.0\.0\.1:80(90|91)' "$NGINX_CONF" | head -1 | grep -oE '80(90|91)'
}

health() { # port
  curl -s -o /dev/null -w '%{http_code}' --max-time 3 "http://127.0.0.1:$1/health" || true
}

wait_health() { # port timeout_sec
  local port=$1 t=${2:-90} i
  for ((i=1;i<=t;i++)); do
    [ "$(health "$port")" = "200" ] && { log "slot $port 健康 (${i}s)"; return 0; }
    sleep 1
  done
  return 1
}

smoke() { # port label
  local port=$1 label=$2
  [ -f "$KEY_FILE" ] || die "缺少冒烟密钥 $KEY_FILE"
  local K; K=$(cat "$KEY_FILE")
  local code
  code=$(curl -s -o /tmp/deploy_models.json -w '%{http_code}' --max-time 10 -H "Authorization: Bearer $K" "http://127.0.0.1:$port/v1/models")
  [ "$code" = "200" ] || { log "$label /v1/models=$code"; return 1; }
  code=$(curl -s -o /tmp/deploy_chat.json -w '%{http_code}' --max-time 60 -H "Authorization: Bearer $K" -H 'Content-Type: application/json' \
    -d '{"model":"fast","stream":false,"max_tokens":8,"messages":[{"role":"user","content":"deploy smoke"}]}' \
    "http://127.0.0.1:$port/v1/chat/completions")
  grep -q '"choices"' /tmp/deploy_chat.json || { log "$label chat=$code 失败"; return 1; }
  log "$label 冒烟通过（models/chat 200）"
  return 0
}

switch_nginx() { # target_port
  local p=$1
  cp -a "$NGINX_CONF" "$NGINX_CONF.bak-$(date +%Y%m%d-%H%M%S)"
  sed -i "s/server 127\.0\.0\.1:80\(90\|91\) max_fails/server 127.0.0.1:${p} max_fails/" "$NGINX_CONF"
  nginx -t >/dev/null 2>&1 || die "nginx 配置校验失败"
  systemctl reload nginx
  log "nginx 已切到 $p"
}

public_smoke() {
  local K code
  K=$(cat "$KEY_FILE")
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 15 -H "Authorization: Bearer $K" "$PUBLIC/v1/models")
  [ "$code" = "200" ] || { log "公网 models=$code"; return 1; }
  code=$(curl -s -o /tmp/deploy_pub_chat.json -w '%{http_code}' --max-time 60 -H "Authorization: Bearer $K" -H 'Content-Type: application/json' \
    -d '{"model":"think","stream":false,"max_tokens":8,"messages":[{"role":"user","content":"deploy smoke"}]}' \
    "$PUBLIC/v1/chat/completions")
  grep -q '"choices"' /tmp/deploy_pub_chat.json || { log "公网 chat=$code 失败"; return 1; }
  log "公网冒烟通过"
}

stop_slot() { # port
  local u; u=$(unit_for_port "$1")
  systemctl stop --no-block "$u" 2>/dev/null || true
  local i
  for ((i=1;i<=60;i++)); do
    [ "$(systemctl is-active "$u" 2>/dev/null || true)" != "active" ] && return 0
    sleep 1
  done
  systemctl kill -s SIGKILL "$u" 2>/dev/null || true
  sleep 1
}

save_state() { # active previous
  { echo "active=$1"; echo "previous=$2"; echo "updated=$(date -Iseconds)"; } > "$STATE"
}

status() {
  local ap; ap=$(active_port || true)
  echo "当前对外槽位: ${ap:-未知} ($( [ "$ap" = 8090 ] && echo blue || echo green ))"
  for p in 8090 8091; do
    echo "  $p $(unit_for_port "$p"): $(systemctl is-active "$(unit_for_port "$p")" 2>/dev/null || true)"
  done
  echo "nginx:"; grep -n 'server 127.0.0.1:80' "$NGINX_CONF" | head -3
  [ -f "$STATE" ] && cat "$STATE"
}

deploy() {
  local src=$1
  [ -f "$src" ] || die "二进制不存在: $src"
  file "$src" | grep -q "ELF" || log "警告: 文件不像 Linux ELF 二进制"
  chmod 755 "$src"

  local cur next; cur=$(active_port); [ -n "$cur" ] || die "无法从 nginx 识别当前槽位"
  next=$(other_port "$cur")
  local ndir; ndir=$(dir_for_port "$next")
  local nunit; nunit=$(unit_for_port "$next")

  log "===== 开始部署: 当前 $cur -> 新 $next ====="
  stop_slot "$next"
  install -o sub2api -g sub2api -m 755 "$src" "$BASE/slots/$ndir/sub2api"
  systemctl start "$nunit"
  wait_health "$next" 90 || { log "新槽位未健康，部署中止（当前 $cur 未动）"; stop_slot "$next"; exit 1; }
  smoke "$next" "新槽位($next)" || { log "冒烟失败，部署中止（当前 $cur 未动）"; stop_slot "$next"; exit 1; }

  switch_nginx "$next"
  if ! public_smoke; then
    log "公网冒烟失败，回滚到 $cur"
    switch_nginx "$cur"
    stop_slot "$next"
    exit 1
  fi

  log "新版本对外，停止旧槽位 $cur"
  stop_slot "$cur"
  systemctl enable "$nunit" >/dev/null 2>&1 || true
  systemctl disable "$(unit_for_port "$cur")" >/dev/null 2>&1 || true
  save_state "$next" "$cur"
  log "===== 部署完成: 对外 $next（旧 $cur 已停）====="
  status
}

rollback() {
  [ -f "$STATE" ] || die "没有部署状态，无法回滚"
  local cur prev; cur=$(active_port); prev=$(sed -n 's/^previous=//p' "$STATE" | head -1)
  [ -n "$prev" ] || die "没有可回滚的槽位"
  [ "$cur" != "$prev" ] || die "当前已在上一个槽位"
  log "===== 回滚: $cur -> $prev ====="
  systemctl start "$(unit_for_port "$prev")"
  wait_health "$prev" 90 || die "回滚槽位未健康，保持现状"
  smoke "$prev" "回滚槽位($prev)" || die "回滚槽位冒烟失败，保持现状"
  switch_nginx "$prev"
  public_smoke || die "回滚后公网冒烟失败"
  stop_slot "$cur"
  systemctl enable "$(unit_for_port "$prev")" >/dev/null 2>&1 || true
  save_state "$prev" "$cur"
  log "===== 回滚完成: 对外 $prev ====="
}

case "${1:-}" in
  --status) status ;;
  --rollback) rollback ;;
  ""|-h|--help) sed -n '2,8p' "$0" ;;
  *) deploy "$1" ;;
esac

