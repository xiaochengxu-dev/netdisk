# deploy/ · 云匣 XDrive 落地说明

三条线各自的位置，**不要混淆**：

| 路径 | 归谁 | 说明 |
|---|---|---|
| `deploy/xiaozhai/90-netdisk.conf` | 静态站 vhost（唯一真源） | 由流水线 `rsync` 到 mf01 `~/zhai-demo/nginx/conf.d/`，随发布生效 |
| `deploy/xiaozhai/xdrive.service` | 服务端 systemd 单元 | 由流水线装到 /etc/systemd/system/ 并 `daemon-reload` |
| `deploy/xiaozhai/install-mf01.sh` | 一次性安装/升级脚本 | 目录、生产 config（含随机密钥）、unit、vhost，幂等 |
| `deploy/xdrive/config.dev.json` | 本机开发配置 | local 驱动，数据根 `../.devdata`（已被 .gitignore 排除） |
| `deploy/xdrive/config.example.json` | 生产模板 | 三段 driver 示例，**占位值，无真凭据** |

## 首次安装（在 mf01 上）

```bash
# 1) 装运行环境（目录 + 生产 config + unit + vhost）
mkdir -p ~/xdrive && cd ~/xdrive
# 把仓库 deploy/xiaozhai/ 两个文件放到 ~/xdrive/ 旁边执行（或 git clone 后直接跑）
bash ~/xdrive/install-mf01.sh
# 初始密码会写到 ~/xdrive/INITIAL-PASSWORD.txt（600）

# 2) 发布代码（任选其一）
#    a. push 到 GitHub → webhook 流水线（推荐）
#    b. 本机 powershell -NoProfile -ExecutionPolicy Bypass -File tools/deploy.ps1
```

## 切存储驱动（只改 config + restart，不动代码）

```bash
sudo systemctl stop xdrive
vim ~/.config/xdrive/config.json      # 600
#   local →  {"driver":"local", "local":{"root":"/home/boyce/xdrive/data"}}
#   SeaweedFS → {"driver":"s3", "s3":{"endpoint":"http://127.0.0.1:18333","region":"us-east-1",
#                                    "bucket":"xdrive","path_style":true,"access_key":"…","secret_key":"…"}}
#   COS →       {"driver":"s3", "s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","region":"ap-guangzhou",
#                                    "bucket":"<bucket>-<appid>","path_style":false,"access_key":"…","secret_key":"…"}}
sudo systemctl start xdrive
curl -s 127.0.0.1:13002/api/healthz      # 看 driver 字段
```

凭据两条路（二选一，**都不进仓库**）：
- `~/.config/xdrive/config.json`（600）
- `~/.config/xdrive/env`（600，systemd `EnvironmentFile`）：
  ```
  XDRIVE_S3_ACCESS_KEY=...
  XDRIVE_S3_SECRET_KEY=...
  ```

## 线上现状（2026-12-02 部署后）

| 项 | 值 |
|---|---|
| 静态站 | `~/zhai-demo/nginx/html/netdisk/`（build-id 注入；发布时 `tools/precompress-web.js` 生成 `*.gz`，nginx `gzip_static` 直接吐） |
| 服务 | `xdrive.service`（`127.0.0.1:13002`，User=boyce，ProtectSystem=strict） |
| 存储 | **SeaweedFS**：容器 `xdrive-seaweedfs`（`localhost:5000/aioj/seaweedfs:3.62`），数据 `~/xdrive/seaweedfs-data`，S3 网关 `127.0.0.1:18333`（只绑回环） |
| 凭据 | `~/xdrive/seaweedfs-s3.json`（600，容器只读挂载）+ `~/.config/xdrive/config.json` 的 `s3.access_key/secret_key` |
| 初始密码 | `~/xdrive/INITIAL-PASSWORD.txt`（600） |
| 验收 | `XDRIVE_SMOKE_PASSWORD="$(cat ~/xdrive/INITIAL-PASSWORD.txt)" bash tools/smoke-s3.sh http://127.0.0.1:13002` → 20/20 |

切回本地磁盘或换 COS：改 `~/.config/xdrive/config.json` 的 `driver`/`s3` 两段（旧配置已备份为 `config.json.bak-local-*`），
`sudo systemctl restart xdrive`，再跑一次上面的冒烟。**COS 的 key 不要从 `D:\xiaochengxu.dev\qcloud\cred\` 里自动读**，手工填。

> `D:\xiaochengxu.dev\qcloud\cred\*-cred.ps1` 是 Windows 凭据管理器的唯一入口；
> **本仓任何脚本都不读取它**，需要时由你手工取值填到上面两处。

## 自带 SeaweedFS（可选，127.0.0.1:18333）

mf01 上已有 `aioj-seaweedfs`（aioj 的开发实例，别动它）。网盘要独立实例：

```bash
docker run -d --name xdrive-seaweedfs --restart unless-stopped \
  -v /home/boyce/xdrive/seaweedfs-data:/data \
  -p 127.0.0.1:19333:9333 -p 127.0.0.1:18080:8080 -p 127.0.0.1:18333:8333 \
  localhost:5000/aioj/seaweedfs:3.62 \
  server -dir=/data -s3 -s3.port=8333 -s3.config=/etc/seaweedfs/s3.json
# s3.json 里写 accessKey/secretKey（自己生成，写进 config.json，别提交）
```

## 备份与恢复（重要：数据只在这块盘上）

`backup-mf01.sh` 用 `rsync --link-dest` 做**硬链接增量快照**：每天一个目录，没变的文件是硬链接（不占空间），
变了的才复制；保留 7 份日备 + 4 份周备。备份内容：

| 路径 | 为什么 |
|---|---|
| `~/xdrive/seaweedfs-data/` | S3 里的全部文件（含 `_trash/`） |
| `~/xdrive/state/` | 分享记录 `shares.json` |
| `~/.config/xdrive/config.json` | 服务配置（密码哈希/会话密钥，600） |

```bash
# 手动跑一次 / 只看会做什么
bash ~/xdrive/backup-mf01.sh
bash ~/xdrive/backup-mf01.sh --dry-run

# 定时器（安装脚本会自动 enable）：UTC 19:30 = 北京 03:30，停机错过会补跑
systemctl list-timers xdrive-backup.timer --no-pager
sudo journalctl -u xdrive-backup -n 30 --no-pager

# 恢复到临时目录核对
bash ~/xdrive/backup-mf01.sh --restore daily/2026-12-02
```

**真正恢复时**（会覆盖线上数据，务必先停容器）：

```bash
sudo systemctl stop xdrive
docker stop xdrive-seaweedfs
mv ~/xdrive/seaweedfs-data ~/xdrive/seaweedfs-data.bad-$(date +%s)
rsync -a ~/xdrive/backups/daily/<日期>/data/ ~/xdrive/seaweedfs-data/
docker start xdrive-seaweedfs
sudo systemctl start xdrive
curl -s 127.0.0.1:13002/api/healthz
```

> 备份与源在同一块盘：能防误删/误覆盖/坏版本，**防不了整盘故障**。
> 要防整盘故障，请把 `~/xdrive/backups` 再同步到异地（另一台机器 / COS / 外接盘）。

> **为什么 `du` 显示源 15G、备份只有 5M？** SeaweedFS 的 `.dat` volume 用 `fallocate` 预分配，
> 文件「分配块」远大于「已写字节」；rsync 默认只复制**已写字节**（稀疏洞不写盘）。所以备份是完整的，
> 只是不保留预分配。恢复后容器启动会重新预分配，不影响数据。
> 核对完整性用「文件数 + 抽样 sha256」，别用 `du` 比大小。

## 线上巡检

```bash
bash ~/xdrive/check-mf01.sh          # 只读检查，退出码 0=全过
```

检查：服务 active / 本机 healthz / 公网首页+manifest+/api/+/s/ 反代 / config 与 shares.json 权限 /
磁盘使用率 / 最近快照是否过期 / webhook 队列积压。

## 回滚

```bash
# 静态站
ls -1t ~/webhook/state/backups/netdisk-web-*.tar.gz | head -1
rm -rf /tmp/rb && mkdir -p /tmp/rb && tar -xzf <上面的包> -C /tmp/rb
rsync -a --delete /tmp/rb/ ~/zhai-demo/nginx/html/netdisk/
# 二进制
ls -1t ~/webhook/state/backups/netdisk-bin-* | head -2
install -m 755 <上一个> ~/xdrive/xdrive && sudo systemctl restart xdrive
```

---

## 本机缓存加速器（`xdrive-locald`）

> 纯本地只读缓存：不联网、无凭据、只绑 `127.0.0.1`，由 XShell v0.4 的 `svc.*` 动态端口托管。
> 接口契约见 [docs/LOCALCACHE.md](../docs/LOCALCACHE.md)，壳侧边界见 [docs/XSHELL-LOCAL-APP.md](../docs/XSHELL-LOCAL-APP.md)。
> 它和服务端 `xdrive`（systemd + `127.0.0.1:13002`）是**两个互不影响的独立命令**，发布流水线不构建它。

**构建（本机，两个产物到 `build/`）**

```powershell
powershell -File tools/build-locald.ps1
#   build/xdrive-locald.exe            Windows/amd64 —— XShell 托管的就是它
#   build/xdrive-locald-linux-amd64    Linux/amd64   —— 备用（本机缓存一般用不到）

# 只构建 Windows 产物
go -C server build -o ..\build\xdrive-locald.exe .\cmd\xdrive-locald
```

纯 stdlib、`CGO_ENABLED=0`，产物约 6 MB（`-s -w` 裁剪后）；不占服务器、不需要 nginx/systemd。

**在 XShell 里绑定**

1. manifest 申请 `svc.local` 权限（用户批准后才能安装/启动本地扩展）。
2. 设置页「本地缓存」选 exe，`args` 模板如下（`{port}` 由壳 `bind 127.0.0.1:0` 动态分配后替换，不要写死端口）：

```json
{
  "id": "xdrive-locald",
  "args": ["-p", "{port}", "-data", "%LOCALAPPDATA%\\XDrive\\cache", "-max-bytes", "2147483648", "-max-file", "268435456"],
  "health": "/health"
}
```

- `{port}` 必须是 `-p` 的**独立参数**；locald 端口必填、0 不允许、只绑 `127.0.0.1`。
- `health` 填 `/health`（壳实际探测 `https://svc.localhost/xdrive-locald/health`，返回 `{"ok":true,…}`）。
- `-data` 是否展开 `%LOCALAPPDATA%` 取决于壳；不确定就写绝对路径（例如 `C:\\Users\\<你>\\AppData\\Local\\XDrive\\cache`）。
- 无鉴权、不加 CORS：安全边界是「只有本 App 的窗口能经 `svc.localhost/<id>` 拿到它」。

**缓存目录**

- 目录**只由 `-data` 决定**：壳/应用传什么就是什么；locald 不读 `%LOCALAPPDATA%`、不猜默认目录（避免不同壳版本落到不同地方）。
- 建议 `%LOCALAPPDATA%\XDrive\cache`；启动时创建（类 Unix 0700），退出时保留，下次继续用。
- 布局：`<sha256(网盘路径)>.bin`（原始字节）+ `<sha256(网盘路径)>.json`（`path/size/mtime/etag/createdAt/lastUsed`，0600；Windows 上 0600/0700 是尽力而为，隔离实际靠用户目录 ACL）。
- 上限：`-max-bytes`（默认 2 GiB，超了按 `lastUsed` 升序 LRU 淘汰，删除只按自家 `<64hex>` 命名）、`-max-file`（默认 256 MiB，超了 PUT 返回 413 且不落盘）。
- 排查：`GET /status`（entries/bytes/maxBytes/dir）；清空：`POST /purge`（只删本服务创建的缓存文件，目录里别的文件不动）。
