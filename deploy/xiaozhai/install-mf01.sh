#!/usr/bin/env bash
# install-mf01.sh — 在 mf01 上幂等安装/升级云匣 XDrive 的「运行环境」（不含代码发布）
#
# 做四件事（重复跑只会补齐，不会破坏已有数据）：
#   1. 目录与权限：~/xdrive/{data,.uploads} ~/.config/xdrive
#   2. 首次生成生产配置（随机会话密钥 + 随机初始密码，只存 sha256；明文写 INITIAL-PASSWORD.txt 600）
#   3. 装 systemd 单元 xdrive.service（127.0.0.1:13002）
#   4. 装 nginx vhost 90-netdisk.conf 到 zhai-demo-router 的 conf.d 并 reload
#
# 用法（在 mf01 上）：
#   bash ~/xdrive/install-mf01.sh
#   XDRIVE_PASSWORD='你自己定的密码' bash ~/xdrive/install-mf01.sh     # 指定初始密码
#
# 注意：本脚本**不碰** COS / SeaweedFS 凭据；S3 驱动的 access_key/secret_key
#       由你手工填 ~/.config/xdrive/config.json（600）或 ~/.config/xdrive/env。
set -euo pipefail

HOME_DIR="${HOME:-/home/boyce}"
ROOT="$HOME_DIR/xdrive"
CONF_DIR="$HOME_DIR/.config/xdrive"
CONF="$CONF_DIR/config.json"
ENVFILE="$CONF_DIR/env"
UNIT_DST=/etc/systemd/system/xdrive.service
CONF_DIR_NGINX="$HOME_DIR/zhai-demo/nginx/conf.d"
CONTAINER=zhai-demo-router
PORT="${XDRIVE_PORT:-13002}"

say() { printf '[install-mf01] %s\n' "$*"; }

say "1/5 目录"
mkdir -p "$ROOT" "$ROOT/data" "$ROOT/.uploads" "$ROOT/state" "$CONF_DIR"
chmod 700 "$CONF_DIR" "$ROOT"
# 分享记录（shares.json）落在这里：只给服务账号读写
chmod 700 "$ROOT/state" 2>/dev/null || true

say "2/5 生产配置"
if [ -f "$CONF" ]; then
  say "配置已存在，保留不动：$CONF"
else
  PASS="${XDRIVE_PASSWORD:-}"
  if [ -z "$PASS" ]; then
    PASS=$(python3 -c 'import secrets,string; a=string.ascii_letters+string.digits; print("".join(secrets.choice(a) for _ in range(20)))')
    say "未指定 XDRIVE_PASSWORD，已生成随机初始密码"
  fi
  PASS_HASH=$(printf '%s' "$PASS" | sha256sum | cut -d' ' -f1)
  SESSION_SECRET=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
  cat > "$CONF" <<JSON
{
  "addr": "127.0.0.1:${PORT}",
  "driver": "local",
  "local": { "root": "$ROOT/data" },
  "s3": {
    "endpoint": "http://127.0.0.1:18333",
    "region": "us-east-1",
    "bucket": "xdrive",
    "path_style": true,
    "access_key": "",
    "secret_key": ""
  },
  "auth": {
    "password_sha256": "${PASS_HASH}",
    "session_secret": "${SESSION_SECRET}",
    "session_ttl_hours": 720
  },
  "limits": {
    "max_file_bytes": 34359738368,
    "chunk_bytes": 8388608,
    "zip_max_entries": 20000
  },
  "state": { "dir": "$ROOT/state" },
  "log": { "level": "info" }
}
JSON
  chmod 600 "$CONF"
  printf '%s\n' "$PASS" > "$ROOT/INITIAL-PASSWORD.txt"
  chmod 600 "$ROOT/INITIAL-PASSWORD.txt"
  say "初始密码已写入 $ROOT/INITIAL-PASSWORD.txt（600）：$(printf '%s' "$PASS" | sed 's/./*/g' | cut -c1-6)……"
  say "登录后建议在网盘里改密码（改完删掉 INITIAL-PASSWORD.txt）"
  if [ ! -f "$ENVFILE" ]; then
    cat > "$ENVFILE" <<'ENV'
# 可选覆盖（600）。S3 凭据建议放这里而不是 config.json，方便 git 管理 config 时对比。
# XDRIVE_S3_ACCESS_KEY=
# XDRIVE_S3_SECRET_KEY=
ENV
    chmod 600 "$ENVFILE"
  fi
fi

say "3/5 systemd 单元"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -w /etc/systemd/system ] || sudo -n true 2>/dev/null; then
  SRC_UNIT="$HERE/xdrive.service"
  if [ -f "$SRC_UNIT" ]; then
    sudo install -m 644 "$SRC_UNIT" "$UNIT_DST"
    sudo systemctl daemon-reload
    sudo systemctl enable xdrive.service >/dev/null 2>&1 || true
    say "已安装 $UNIT_DST（enable，未启动；首次发布后由流水线 start）"
  else
    say "WARN: 找不到 $SRC_UNIT，跳过单元安装"
  fi

  # 备份脚本 + 每日快照定时器（可选但强烈建议：数据只在这块盘上）
  for f in backup-mf01.sh check-mf01.sh; do
    if [ -f "$HERE/$f" ]; then
      install -m 755 "$HERE/$f" "$ROOT/$f"
    fi
  done
  if [ -f "$HERE/xdrive-backup.service" ] && [ -f "$HERE/xdrive-backup.timer" ]; then
    sudo install -m 644 "$HERE/xdrive-backup.service" /etc/systemd/system/xdrive-backup.service
    sudo install -m 644 "$HERE/xdrive-backup.timer" /etc/systemd/system/xdrive-backup.timer
    sudo systemctl daemon-reload
    sudo systemctl enable --now xdrive-backup.timer >/dev/null 2>&1 \
      && say "已启用每日快照定时器（UTC 19:30 / 北京 03:30，保留 7 日 + 4 周）" \
      || say "WARN: 快照定时器启用失败"
  fi
else
  say "WARN: 没有 sudo，跳过 systemd 单元"
fi

say "4/5 nginx vhost"
SRC_CONF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/90-netdisk.conf"
if [ -f "$SRC_CONF" ] && [ -d "$CONF_DIR_NGINX" ]; then
  if ! cmp -s "$SRC_CONF" "$CONF_DIR_NGINX/90-netdisk.conf" 2>/dev/null; then
    [ -f "$CONF_DIR_NGINX/90-netdisk.conf" ] && cp -a "$CONF_DIR_NGINX/90-netdisk.conf" \
      "$CONF_DIR_NGINX/90-netdisk.conf.bak-$(date -u +%Y%m%dT%H%M%SZ)" || true
    install -m 644 "$SRC_CONF" "$CONF_DIR_NGINX/90-netdisk.conf"
    if docker ps --format '{{.Names}}' | grep -qx "$CONTAINER"; then
      docker exec "$CONTAINER" nginx -t >/dev/null 2>&1 && docker exec "$CONTAINER" nginx -s reload && say "nginx reload 完成"
    else
      say "WARN: 容器 $CONTAINER 不在跑，vhost 已就位但未 reload"
    fi
  else
    say "vhost 无变化"
  fi
else
  say "WARN: 找不到 $SRC_CONF 或 conf.d 目录，跳过"
fi

say "5/5 自检"
systemctl is-enabled xdrive.service >/dev/null 2>&1 && say "unit: enabled" || say "unit: 未安装"
[ -f "$CONF" ] && say "config: $CONF ($(stat -c '%a' "$CONF"))"
echo
say "下一步：发布代码（push 到 GitHub 走 webhook，或在仓库本机跑 tools/deploy.ps1）"
say "健康检查：curl -s 127.0.0.1:${PORT}/api/healthz"
