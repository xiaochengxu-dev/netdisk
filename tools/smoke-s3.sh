#!/usr/bin/env bash
# S3（SeaweedFS / COS 兼容口）驱动的端到端冒烟。
# 依赖：curl + python3（mf01 没有 unzip，ZIP 校验用 python3 zipfile）。
#
#   bash tools/smoke-s3.sh [base]        # 默认 http://127.0.0.1:13003
#
# 前置：服务端用 S3/SeaweedFS 驱动跑起来（密码由 XDRIVE_PASSWORD 或 config 决定，
# 本脚本默认 s3-dev，可用 XDRIVE_SMOKE_PASSWORD 覆盖）。
set -uo pipefail
BASE=${1:-http://127.0.0.1:13003}
PASS=0; FAIL=0
ck=$(mktemp); jar=$(mktemp); work=$(mktemp -d)
trap 'rm -rf "$ck" "$jar" "$work"' EXIT
PW=${XDRIVE_SMOKE_PASSWORD:-s3-dev}

ok()   { PASS=$((PASS+1)); echo "PASS  $*"; }
bad()  { FAIL=$((FAIL+1)); echo "FAIL  $*"; }
jget() { python3 -c 'import json,sys;d=json.load(sys.stdin);print(eval(sys.argv[1],{"d":d}))' "$1"; }
api()  { curl -sS --max-time 120 -b "$jar" -c "$jar" -H 'X-XD-Request: 1' "$@"; }
code() { curl -sS -o /dev/null -w '%{http_code}' --max-time 120 -b "$jar" -c "$jar" -H 'X-XD-Request: 1' "$@"; }

[ "$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 "$BASE/api/healthz")" = 200 ] && ok "healthz 200" || bad "healthz"

drv=$(curl -sS "$BASE/api/healthz" | jget "d['driver']")
[ "$drv" = "s3" ] && ok "driver=s3（真实 S3 网关）" || bad "driver=$drv"

printf '{"password":"%s"}' "$PW" > "$ck"
[ "$(code -X POST --data-binary @"$ck" "$BASE/api/login")" = 200 ] && ok "登录 200" || bad "登录"

# 清理上次残留，保证脚本可重复跑（失败无妨：本来就不存在）。
# 恢复时若原路径被占会落成「原名 (恢复 1)」，一并清掉。
api -X POST -d '{"all":true}' "$BASE/api/trash/purge" >/dev/null 2>&1 || true
api -X POST -d '{"paths":["/s3smoke/","/s3smoke (恢复 1)/","/s3smoke2/"],"permanent":true}' "$BASE/api/delete" >/dev/null 2>&1 || true

api "$BASE/api/list?path=/" > "$work/list.json" || true
python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));sys.exit(0 if isinstance(d.get("entries"),list) else 1)' "$work/list.json" \
  && ok "list 根目录可解析" || bad "list 根目录：$(cat "$work/list.json")"

R=$(api -X POST -d '{"path":"/s3smoke/"}' "$BASE/api/mkdir")
echo "$R" | grep -q '"ok":true' && ok "mkdir /s3smoke/" || bad "mkdir：$R"

# 关键回归：根目录必须能看到刚建的目录（SeaweedFS 把目录 marker 放 Contents，
# 只认 CommonPrefixes 的实现会返回空盘）。
api "$BASE/api/list?path=/" > "$work/list2.json"
python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));names=[e["name"] for e in d.get("entries",[])];sys.exit(0 if "s3smoke" in names else 1)' "$work/list2.json" \
  && ok "根目录 list 含 s3smoke/（marker/CommonPrefixes 都认）" || bad "根目录 list 缺 s3smoke/：$(cat "$work/list2.json")"

# 1.5 MiB 测试文件（跨两个分片）
head -c 1572864 /dev/urandom > "$work/blob.bin"
SIZE=$(stat -c %s "$work/blob.bin")
R=$(api -X POST -d "{\"path\":\"/s3smoke/\",\"name\":\"测试大文件.bin\",\"size\":$SIZE}" "$BASE/api/upload/begin")
UPID=$(echo "$R" | jget "d['uploadId']")
CH=$(echo "$R" | jget "d['chunkSize']")
[ -n "$UPID" ] && ok "begin upload（chunk=$CH）" || bad "begin upload：$R"

off=0
while [ -n "$UPID" ] && [ "$off" -lt "$SIZE" ]; do
  dd if="$work/blob.bin" of="$work/part" bs=1 skip="$off" count="$CH" 2>/dev/null
  R=$(api -X PUT --data-binary @"$work/part" "$BASE/api/upload/part?uploadId=$UPID&offset=$off")
  got=$(echo "$R" | jget "d['received']")
  if [ "$got" = "$(( off + $(stat -c %s "$work/part") ))" ]; then PASS=$((PASS+1)) ; else FAIL=$((FAIL+1)); echo "FAIL part off=$off：$R"; fi
  off=$(( off + $(stat -c %s "$work/part") ))
done
[ -n "$UPID" ] && ok "分片上传完成（$off 字节）" || bad "分片上传未开始"

R=$(api -X POST -d "{\"uploadId\":\"$UPID\"}" "$BASE/api/upload/finish")
echo "$R" | grep -q '"ok":true' && ok "finish 落位" || bad "finish：$R"

api -o "$work/dl.bin" "$BASE/api/download?path=%2Fs3smoke%2F%E6%B5%8B%E8%AF%95%E5%A4%A7%E6%96%87%E4%BB%B6.bin"
[ "$(sha256sum "$work/blob.bin" | cut -d' ' -f1)" = "$(sha256sum "$work/dl.bin" | cut -d' ' -f1)" ] \
  && ok "下载字节一致（sha256）" || bad "下载字节不一致"

rc=$(code -H 'Range: bytes=0-99' "$BASE/api/download?path=%2Fs3smoke%2F%E6%B5%8B%E8%AF%95%E5%A4%A7%E6%96%87%E4%BB%B6.bin")
[ "$rc" = 206 ] && ok "Range → 206" || bad "Range → $rc"

api -X POST -d '{"paths":["/s3smoke/"]}' "$BASE/api/zip" -o "$work/pack.zip"
python3 -c 'import zipfile,sys; names=zipfile.ZipFile(sys.argv[1]).namelist(); sys.exit(0 if any(n.endswith("测试大文件.bin") for n in names) else 1)' "$work/pack.zip" \
  && ok "ZIP 条目名正确（S3）" || bad "ZIP 条目名"

# 只读分享链接：创建 → 公开 meta（无会话）→ 下载 sha256 → 撤销 → 404
SH=$(api -X POST -d '{"path":"/s3smoke/测试大文件.bin","expiresInHours":1}' "$BASE/api/share")
TOK=$(echo "$SH" | jget "d['share']['token']")
[ -n "$TOK" ] && ok "创建分享（token=${TOK:0:8}…）" || bad "创建分享：$SH"
api "$BASE/s/$TOK/meta" > "$work/share-meta.json"
python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));sys.exit(0 if d.get("locked") is False and d.get("name")=="测试大文件.bin" else 1)' "$work/share-meta.json" \
  && ok "公开 meta（无会话）" || bad "公开 meta：$(cat "$work/share-meta.json")"
api -o "$work/share-dl.bin" "$BASE/s/$TOK/download"
[ "$(sha256sum "$work/blob.bin" | cut -d' ' -f1)" = "$(sha256sum "$work/share-dl.bin" | cut -d' ' -f1)" ] \
  && ok "分享下载 sha256 一致" || bad "分享下载不一致"
# v2：分享内浏览（目录分享）+ PATCH 改有效期
SHD=$(api -X POST -d '{"path":"/s3smoke/","expiresInHours":1}' "$BASE/api/share")
TOKD=$(echo "$SHD" | jget "d['share']['token']")
api "$BASE/s/$TOKD/list" | grep -q '测试大文件.bin' && ok "分享内浏览 /list（S3）" || bad "分享内浏览"
api -X PATCH -d "{\"token\":\"$TOKD\",\"expiresInHours\":24}" "$BASE/api/share" | grep -q '"expiresAt":"' \
  && ok "PATCH 改有效期（S3）" || bad "PATCH"
api -X DELETE "$BASE/api/share?token=$TOKD" >/dev/null
api -X DELETE "$BASE/api/share?token=$TOK" | grep -q '"ok":true' && ok "撤销分享" || bad "撤销分享"
[ "$(code -o /dev/null "$BASE/s/$TOK/meta")" = 404 ] && ok "撤销后公开 meta → 404" || bad "撤销后 meta"

# 软删目录（有子文件）——这条覆盖 SeaweedFS 的「非空目录 marker 删除」路径。
R=$(api -X POST -d '{"paths":["/s3smoke/"]}' "$BASE/api/delete")
echo "$R" | grep -q '"ok":true' && ok "软删目录到回收站" || bad "软删：$R"

api "$BASE/api/trash" > "$work/trash.json"
python3 -c 'import json,sys;d=json.load(open(sys.argv[1]));items=d.get("items",[]);sys.exit(0 if len(items)==1 and items[0].get("isDir") and items[0].get("original")=="/s3smoke" else 1)' "$work/trash.json" \
  && ok "回收站条目 isDir=true / original=/s3smoke" || bad "回收站条目不对：$(cat "$work/trash.json")"

TP=$(api "$BASE/api/trash" | jget "d['items'][0]['trashPath']")
R=$(api -X POST -d "{\"trashPaths\":[\"$TP\"]}" "$BASE/api/trash/restore")
echo "$R" | grep -q '"ok":true' && ok "回收站恢复" || bad "恢复：$R"

[ "$(code "$BASE/api/stat?path=%2Fs3smoke%2F")" = 200 ] && ok "恢复后目录可 stat" || bad "恢复后 stat"
[ "$(code "$BASE/api/stat?path=%2Fs3smoke%2F%E6%B5%8B%E8%AF%95%E5%A4%A7%E6%96%87%E4%BB%B6.bin")" = 200 ] \
  && ok "恢复后子文件可 stat" || bad "恢复后子文件 stat"

R=$(api -X POST -d '{"paths":["/s3smoke/"],"permanent":true}' "$BASE/api/delete")
echo "$R" | grep -q '"ok":true' && ok "永久删除目录（清理）" || bad "永久删除：$R"
[ "$(code "$BASE/api/stat?path=%2Fs3smoke%2F")" = 404 ] && ok "永久删除后 stat → 404" || bad "永久删除后仍可 stat"

echo "== S3 冒烟：PASS $PASS / FAIL $FAIL"
[ "$FAIL" -eq 0 ] || exit 1
