#!/usr/bin/env node
/* 预压缩静态资源：给 web/ 下的文本文件生成同目录 .gz（node 零依赖）。
 *
 * 为什么需要：
 *   nginx 的 gzip on 是「每个请求现压」，mf01 是共享小机器，压 240 KB JS 要几毫秒 CPU；
 *   发布时压一次（level 9）落成 .gz，线上 nginx 用 gzip_static 直接吐，零 CPU 且压缩比更高。
 *
 * 口径：
 *   - 只压文本资源（html/css/js/json/webmanifest/svg/map），不碰图片/字体/已压缩格式；
 *   - 小于 512 B 的不压（gzip 头比省下的字节还多）；
 *   - 幂等：源文件没变（mtime 不新）就跳过；源文件删了，孤儿 .gz 一并清掉；
 *   - 生成物（*.gz）不进 git（.gitignore 已排除），由发布流水线每次重新生成。
 *
 * 用法（仓库根）：
 *   node tools/precompress-web.js           # 生成/更新
 *   node tools/precompress-web.js --check   # 只检查是否已是最新（CI 用，不写盘）
 */
"use strict";

const fs = require("fs");
const path = require("path");
const zlib = require("zlib");

const ROOT = path.resolve(__dirname, "..");
const WEB = path.join(ROOT, "web");
const CHECK_ONLY = process.argv.indexOf("--check") >= 0;
const MIN_BYTES = 512;
const EXT = new Set([".html", ".css", ".js", ".mjs", ".json", ".webmanifest", ".svg", ".map"]);

function walk(dir, out) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) walk(full, out);
    else out.push(full);
  }
  return out;
}

function rel(file) {
  return path.relative(ROOT, file).split(path.sep).join("/");
}

function main() {
  if (!fs.existsSync(WEB)) {
    console.error("precompress: 找不到 web/（应在仓库根执行）");
    process.exit(1);
  }

  const files = walk(WEB, []).filter((file) => {
    if (file.endsWith(".gz")) return false;
    if (!EXT.has(path.extname(file).toLowerCase())) return false;
    try {
      return fs.statSync(file).size >= MIN_BYTES;
    } catch (err) {
      return false;
    }
  });

  const wanted = new Set();
  const written = [];
  const fresh = [];
  let sourceBytes = 0;
  let gzipBytes = 0;

  for (const file of files) {
    const gzPath = file + ".gz";
    wanted.add(gzPath);
    const src = fs.statSync(file);
    sourceBytes += src.size;
    let skip = false;
    try {
      const gz = fs.statSync(gzPath);
      skip = gz.mtimeMs >= src.mtimeMs && gz.size > 0;
      if (skip) gzipBytes += gz.size;
    } catch (err) {
      skip = false;
    }
    if (skip) {
      fresh.push(file);
      continue;
    }
    if (CHECK_ONLY) {
      console.error("precompress: 缺少/过期 " + rel(gzPath));
      process.exitCode = 1;
      continue;
    }
    const body = fs.readFileSync(file);
    const gzBody = zlib.gzipSync(body, { level: 9 });
    fs.writeFileSync(gzPath, gzBody);
    gzipBytes += gzBody.length;
    written.push(file);
  }

  /* 源文件已删除的孤儿 .gz：不清掉会被 rsync 发到线上，占位且可能被误读 */
  const orphans = walk(WEB, []).filter((file) => file.endsWith(".gz") && !wanted.has(file));
  for (const file of orphans) {
    if (CHECK_ONLY) {
      console.error("precompress: 孤儿 " + rel(file));
      process.exitCode = 1;
      continue;
    }
    fs.unlinkSync(file);
  }

  const saved = sourceBytes > 0 ? Math.round((1 - gzipBytes / sourceBytes) * 100) : 0;
  const kb = (n) => (n / 1024).toFixed(1) + " KB";
  console.log(
    "precompress: 目标 " + files.length + " 个，" +
    (CHECK_ONLY ? "过期 " + written.length + " 个" : "重压 " + written.length + " 个") +
    "，已是最新 " + fresh.length + " 个；" + kb(sourceBytes) + " → " + kb(gzipBytes) + "（- " + saved + "%）" +
    (orphans.length ? "；清理孤儿 " + orphans.length + " 个" : "")
  );
}

main();
