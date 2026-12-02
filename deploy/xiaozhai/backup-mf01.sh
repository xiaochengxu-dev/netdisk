#!/usr/bin/env bash
# backup-mf01.sh — 云匣 XDrive 的每日快照（硬链接增量，不复制未变文件）
#
# 备份什么：
#   ~/xdrive/seaweedfs-data   S3（SeaweedFS）里的全部文件，含 _trash/
#   ~/xdrive/state/           分享记录 shares.json 等元数据
#   ~/.config/xdrive/config.json  服务配置（含密码哈希与会话密钥，权限 600，只留本机）
#
# 怎么做：rsync --link-dest 做「快照树」——每天一个目录，没变的文件是硬链接（不占空间），
# 变了的才复制。保留 7 份日备 + 4 份周备；周末那份从当天的日备硬链接出来。
#
# 用法（在 mf01 上，user=boyce）：
#   bash ~/xdrive/backup-mf01.sh                # 正常跑一次
#   bash ~/xdrive/backup-mf01.sh --dry-run      # 只看会做什么
#   RESTORE_DIR=/tmp/restore bash ~/xdrive/backup-mf01.sh --restore <快照目录名>
#
# 恢复见 deploy/README.md「备份与恢复」。
set -euo pipefail

HOME_DIR="${XDRIVE_HOME:-/home/boyce}"
ROOT="$HOME_DIR/xdrive"
SRC_DATA="$ROOT/seaweedfs-data"
SRC_STATE="$ROOT/state"
SRC_CONF="$HOME_DIR/.config/xdrive/config.json"
DEST="$ROOT/backups"
DAILY_KEEP="${BACKUP_DAILY_KEEP:-7}"
WEEKLY_KEEP="${BACKUP_WEEKLY_KEEP:-4}"
STAMP=$(date -u +%Y-%m-%d)
LOG_PREFIX="[backup $(date -u +%H:%M:%SZ)]"

say() { printf '%s %s\n' "$LOG_PREFIX" "$*"; }
die() { printf '%s ERROR: %s\n' "$LOG_PREFIX" "$*" >&2; exit 1; }

MODE="${1:-}"
DRY=""
# 用数组传参：`rsync ... "$DRY" src dst` 在 DRY 为空时会把空串当成源（rsync: Empty source arg）
RSYNC=(rsync -a)
if [ "$MODE" = "--dry-run" ]; then
  DRY="--dry-run"
  RSYNC=(rsync -a --dry-run)
fi

if [ "$MODE" = "--restore" ]; then
  SNAP="${2:?用法: $0 --restore <快照目录名，如 daily/2026-12-02>}"
  SRC="$DEST/$SNAP"
  [ -d "$SRC" ] || die "快照不存在：$SRC"
  TARGET="${RESTORE_DIR:-/tmp/restore-$STAMP}"
  mkdir -p "$TARGET"
  say "恢复 $SNAP → $TARGET"
  rsync -a "$SRC/" "$TARGET/"
  say "已恢复。核对后按需覆盖回 $ROOT/seaweedfs-data（先停 xdrive-seaweedfs 容器！）"
  exit 0
fi

[ -d "$SRC_DATA" ] || die "找不到数据目录：$SRC_DATA"
command -v rsync >/dev/null || die "需要 rsync"

mkdir -p "$DEST/daily" "$DEST/weekly"
chmod 700 "$DEST" 2>/dev/null || true

DEST_TODAY="$DEST/daily/$STAMP"
# 选上一份快照做 link-dest，**必须排除今天自己**：
# 否则同一天重跑时 link-dest 指向目标目录本身，rsync 会把空文件硬链接自己，
# 结果「备份成功」但只有几 MB（2026-12-02 首次上线时踩过）。
LATEST=$(ls -1d "$DEST"/daily/*/ 2>/dev/null | sed 's:/$::' | grep -vx -- "$DEST_TODAY" | sort | tail -1 || true)
LINK_OPT=()
if [ -n "$LATEST" ]; then
  LINK_OPT=(--link-dest="$LATEST/")
  say "基于上一份快照做增量：$(basename "$LATEST")"
else
  say "首次备份（全量）"
fi

say "源：$SRC_DATA $(du -sh "$SRC_DATA" 2>/dev/null | cut -f1)，目标：$DEST_TODAY"
# rsync（即使 --dry-run）要求目标目录存在；这里建的是空骨架，dry-run 也会留一个空目录，可接受
mkdir -p "$DEST_TODAY/meta"
"${RSYNC[@]}" --delete "${LINK_OPT[@]}" "$SRC_DATA/" "$DEST_TODAY/data/"
"${RSYNC[@]}" "$SRC_STATE/" "$DEST_TODAY/meta/state/"
if [ -f "$SRC_CONF" ]; then
  "${RSYNC[@]}" "$SRC_CONF" "$DEST_TODAY/meta/config.json"
  [ -z "$DRY" ] && chmod 600 "$DEST_TODAY/meta/config.json" || true
fi
if [ -z "$DRY" ]; then
  printf '{"at":"%s","stamp":"%s","host":"%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$STAMP" "$(hostname)" \
    > "$DEST_TODAY/meta/backup.json"
  chmod 600 "$DEST_TODAY/meta/config.json" 2>/dev/null || true
  # SeaweedFS 的 volume 文件属主是 root（容器写的），所以脚本要以 root 跑；
  # 跑完把快照交还给数据目录的属主，让你不带 sudo 也能 ls/恢复。
  if [ "$(id -u)" = "0" ]; then
    OWNER=$(stat -c '%u:%g' "$SRC_DATA")
    chown -R "$OWNER" "$DEST_TODAY" 2>/dev/null || true
    chown "$OWNER" "$DEST" 2>/dev/null || true
  fi
fi

# 周日做一份周备（从当天日备硬链接，不额外占空间）
if [ "$(date -u +%u)" = "7" ] && [ -z "$DRY" ] && [ -d "$DEST_TODAY" ]; then
  WEEKLY="$DEST/weekly/$STAMP"
  if [ ! -d "$WEEKLY" ]; then
    cp -al "$DEST_TODAY" "$WEEKLY" 2>/dev/null || rsync -a "$DEST_TODAY/" "$WEEKLY/"
    say "已生成周备：$WEEKLY"
  fi
fi

# 轮转：只留 N 份（按名字排序即时间序）。
# 注意：目录为空时 `ls dir/*/` 会返回字面量并让 ls 以 2 退出，pipefail 下会误杀整个脚本，
# 所以这里用 find 取目录名，不依赖 glob。
prune() {
  local dir=$1 keep=$2 total removed=0
  local snaps=()
  while IFS= read -r name; do snaps+=("$name"); done < <(
    find "$dir" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | sort
  )
  total=${#snaps[@]}
  [ "$total" -gt "$keep" ] || return 0
  while [ "$total" -gt "$keep" ]; do
    local old="$dir/${snaps[$removed]}"
    [ -z "$DRY" ] && rm -rf "$old"
    say "清理旧快照：$(basename "$old")"
    removed=$((removed + 1))
    total=$((total - 1))
  done
}
prune "$DEST/daily" "$DAILY_KEEP"
prune "$DEST/weekly" "$WEEKLY_KEEP"

if [ -z "$DRY" ]; then
  printf '%s\n' "$DEST_TODAY" > "$DEST/LATEST"
fi

say "完成。日备 $(ls -1d "$DEST"/daily/*/ 2>/dev/null | wc -l) 份、周备 $(ls -1d "$DEST"/weekly/*/ 2>/dev/null | wc -l) 份，总占用 $(du -sh "$DEST" 2>/dev/null | cut -f1)"
say "注意：本备份与源在同一块盘——要防整盘故障，请再把 $DEST 同步到异地（COS/另一台机器）"
