#!/usr/bin/env bash
# check-mf01.sh — 云匣 XDrive 线上健康巡检（只读，不改任何东西）
#
# 用法（在 mf01 上）：bash ~/xdrive/check-mf01.sh [--site https://netdisk.xiaochengxu.dev]
# 退出码 0 = 全部通过；1 = 有 FAIL。
set -uo pipefail

SITE="https://netdisk.xiaochengxu.dev"
PORT="${XDRIVE_PORT:-13002}"
# 允许覆盖：check-mf01.sh --site https://netdisk.xiaozhai.dev（旧域别名仍然有效）
while [ $# -gt 0 ]; do
  case "$1" in
    --site) SITE="${2:?--site 需要 URL}"; shift 2 ;;
    *) shift ;;
  esac
done
HOME_DIR="${HOME:-/home/boyce}"
ROOT="$HOME_DIR/xdrive"
CONF="$HOME_DIR/.config/xdrive/config.json"
PASS=0; FAIL=0
ok()   { PASS=$((PASS+1)); printf '  PASS  %s\n' "$*"; }
bad()  { FAIL=$((FAIL+1)); printf '  FAIL  %s\n' "$*"; }
info() { printf '        %s\n' "$*"; }

echo "== 服务 =="
systemctl is-active --quiet xdrive && ok "xdrive.service active" || bad "xdrive.service 未运行"
systemctl is-enabled --quiet xdrive-backup.timer 2>/dev/null \
  && ok "备份定时器已启用" || info "备份定时器未启用（可选）"

echo "== 本机 API =="
H=$(curl -fsS --max-time 5 "http://127.0.0.1:${PORT}/api/healthz" 2>/dev/null || true)
if [ -n "$H" ]; then
  ok "healthz 200：$H"
  case "$H" in
    *'"driver":"s3"'*) ok "驱动 = s3（SeaweedFS）" ;;
    *'"driver":"local"'*) info "驱动 = local（本地磁盘）" ;;
  esac
else
  bad "healthz 不通（127.0.0.1:${PORT}）"
fi

echo "== 公网 =="
CODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$SITE/" 2>/dev/null || echo 000)
[ "$CODE" = "200" ] && ok "首页 200" || bad "首页 HTTP $CODE"
MCODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$SITE/manifest.webmanifest" 2>/dev/null || echo 000)
[ "$MCODE" = "200" ] && ok "manifest 200" || bad "manifest HTTP $MCODE"
ACODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$SITE/api/healthz" 2>/dev/null || echo 000)
[ "$ACODE" = "200" ] && ok "/api/ 反代 200" || bad "/api/ 反代 HTTP $ACODE"
SCODE=$(curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$SITE/s/definitely-not-a-share/meta" 2>/dev/null || echo 000)
[ "$SCODE" = "404" ] && ok "/s/ 反代 404（预期）" || bad "/s/ 反代 HTTP $SCODE（期望 404）"

echo "== 配置与数据 =="
if [ -f "$CONF" ]; then
  PERM=$(stat -c '%a' "$CONF")
  [ "$PERM" = "600" ] && ok "config.json 权限 600" || bad "config.json 权限 $PERM（应为 600）"
else
  bad "缺少 $CONF"
fi
[ -d "$ROOT/state" ] && ok "state 目录存在" || bad "缺少 $ROOT/state"
if [ -f "$ROOT/state/shares.json" ]; then
  SPERM=$(stat -c '%a' "$ROOT/state/shares.json")
  [ "$SPERM" = "600" ] && ok "shares.json 权限 600" || bad "shares.json 权限 $SPERM"
fi
USED=$(df -P "$ROOT" | awk 'NR==2 {print $5}' | tr -d '%')
[ "${USED:-100}" -lt 90 ] && ok "磁盘使用 ${USED}%" || bad "磁盘使用 ${USED}%（>=90%）"

echo "== 备份 =="
if [ -f "$ROOT/backups/LATEST" ]; then
  LATEST=$(cat "$ROOT/backups/LATEST")
  DAYS=$(( ( $(date +%s) - $(stat -c %Y "$LATEST" 2>/dev/null || echo 0) ) / 86400 ))
  [ "$DAYS" -le 2 ] && ok "最近快照 ${DAYS} 天前（$LATEST）" || bad "最近快照 ${DAYS} 天前（过期）"
  info "总占用 $(du -sh "$ROOT/backups" 2>/dev/null | cut -f1)、日备 $(ls -1d "$ROOT/backups"/daily/*/ 2>/dev/null | wc -l) 份"
else
  info "还没有备份（可跑 bash $ROOT/backup-mf01.sh）"
fi

echo "== webhook 队列 =="
ST=$(curl -fsS --max-time 5 http://127.0.0.1:9091/status 2>/dev/null || true)
if [ -n "$ST" ]; then
  echo "$ST" | python3 -c '
import json,sys
d=json.load(sys.stdin); q=d.get("queue",{})
print("        pending=%s running=%s failed=%s" % (q.get("pending"), q.get("running"), q.get("failed")))
sys.exit(0 if (q.get("pending") or 0) <= 3 else 1)
' && ok "队列正常" || bad "队列积压"
else
  info "webhook 服务未响应（不影响网盘本身）"
fi

echo
if [ "$FAIL" -eq 0 ]; then
  echo "== 全部通过：$PASS 项"
  exit 0
fi
echo "== 有 $FAIL 项失败（通过 $PASS 项）"
exit 1
