#!/usr/bin/env node
/* 契约 mock：内存文件树 + 静态站（node，零依赖）。
 *
 *   node tools/mock-api.mjs --port 8791 --web 8787
 *   node tools/mock-api.mjs --port 8791 --web 8787 --proxy http://127.0.0.1:13002
 *
 * 实现 docs/API.md 的全部端点：登录/列表/搜索/文本/变更/回收站/分片上传/
 * 下载（含 Range）/ZIP（流式）。--proxy 时 /api/* 直接反代到真实后端，静态站照旧。
 */
"use strict";

import http from "node:http";
import https from "node:https";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import crypto from "node:crypto";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const WEB_DIR = path.join(ROOT, "web");

const argv = process.argv.slice(2);
function arg(name, fallback) {
  const i = argv.indexOf("--" + name);
  if (i >= 0 && argv[i + 1] && !argv[i + 1].startsWith("--")) return argv[i + 1];
  return fallback;
}
function flag(name) {
  return argv.includes("--" + name);
}

const API_PORT = Number(arg("port", 8791));
const WEB_PORT = Number(arg("web", flag("web") ? 8787 : 0));
const HOST = arg("host", "127.0.0.1");
const PROXY = arg("proxy", "");
const LOCALCACHE_UPSTREAM = arg("localcache", "http://127.0.0.1:18760");
const PASSWORD = arg("password", process.env.XD_MOCK_PASSWORD || "xdrive");
const QUIET = flag("quiet");
/* 演示/录屏用：给分片与打包加一点延迟，方便看进度条 */
const SLOW = flag("slow");
const SLOW_MS = Number(arg("slow-ms", 220));
/* 性能验证用：在 /大列表/ 下预置 N 个文件（例：--big-list 10000） */
const BIG_LIST = Number(arg("big-list", 0));
/* 加载态/过渡验证用：目录列表与回收站人为延迟 N ms（默认 0 = 不延迟） */
const LIST_DELAY = Number(arg("list-delay", 0));

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

const CHUNK_LIMIT = 8 * 1024 * 1024;
const MAX_ZIP_TOP = 2000;
const MAX_ZIP_ITEMS = 20000;
const MAX_FILE = 32 * 1024 * 1024 * 1024;

/* ==========================================================================
 * 0. 小工具
 * ========================================================================== */

const STATUS_BY_CODE = {
  EAUTH: 401, EFORBIDDEN: 403, ENOTFOUND: 404, EEXIST: 409,
  EINVAL: 400, ELIMIT: 413, ERATE: 429, EIO: 500
};

const MESSAGES = {
  EAUTH: "未登录", EFORBIDDEN: "没有权限", ENOTFOUND: "路径不存在",
  EEXIST: "目标已存在", EINVAL: "参数非法", ELIMIT: "超出限制",
  ERATE: "尝试太频繁", EIO: "存储错误"
};

function apiError(code, message) {
  const err = new Error(message || MESSAGES[code] || code);
  err.code = code;
  return err;
}

function nowSeconds() {
  return Math.floor(Date.now() / 1000);
}

function rfc3339(ms) {
  return new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
}

function crc32(buffer) {
  let crc = -1;
  for (let i = 0; i < buffer.length; i += 1) {
    crc = (crc >>> 8) ^ CRC_TABLE[(crc ^ buffer[i]) & 0xff];
  }
  return (crc ^ -1) >>> 0;
}
const CRC_TABLE = (() => {
  const table = new Int32Array(256);
  for (let n = 0; n < 256; n += 1) {
    let c = n;
    for (let k = 0; k < 8; k += 1) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    table[n] = c;
  }
  return table;
})();

/* ==========================================================================
 * 1. 图标 / 素材生成（内存里造，不落仓库）
 * ========================================================================== */

function pngChunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const typeBuf = Buffer.from(type, "ascii");
  const body = Buffer.concat([typeBuf, data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body), 0);
  return Buffer.concat([len, body, crc]);
}

function makePng(width, height, pixel) {
  const raw = Buffer.alloc((width * 3 + 1) * height);
  for (let y = 0; y < height; y += 1) {
    raw[y * (width * 3 + 1)] = 0;
    for (let x = 0; x < width; x += 1) {
      const [r, g, b] = pixel(x, y, width, height);
      const at = y * (width * 3 + 1) + 1 + x * 3;
      raw[at] = r;
      raw[at + 1] = g;
      raw[at + 2] = b;
    }
  }
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8;
  ihdr[9] = 2;
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    pngChunk("IHDR", ihdr),
    pngChunk("IDAT", zlib.deflateSync(raw, { level: 9 })),
    pngChunk("IEND", Buffer.alloc(0))
  ]);
}

function makeWav(seconds) {
  const rate = 22050;
  const samples = Math.floor(rate * seconds);
  const data = Buffer.alloc(samples * 2);
  for (let i = 0; i < samples; i += 1) {
    const t = i / rate;
    const env = Math.min(1, t * 8) * Math.max(0, 1 - t / seconds);
    const v = Math.sin(2 * Math.PI * 440 * t) * 0.32 * env + Math.sin(2 * Math.PI * 660 * t) * 0.12 * env;
    data.writeInt16LE(Math.round(v * 32767), i * 2);
  }
  const header = Buffer.alloc(44);
  header.write("RIFF", 0, "ascii");
  header.writeUInt32LE(36 + data.length, 4);
  header.write("WAVE", 8, "ascii");
  header.write("fmt ", 12, "ascii");
  header.writeUInt32LE(16, 16);
  header.writeUInt16LE(1, 20);
  header.writeUInt16LE(1, 22);
  header.writeUInt32LE(rate, 24);
  header.writeUInt32LE(rate * 2, 28);
  header.writeUInt16LE(2, 32);
  header.writeUInt16LE(16, 34);
  header.write("data", 36, "ascii");
  header.writeUInt32LE(data.length, 40);
  return Buffer.concat([header, data]);
}

/** 最小可用的 PDF：一页中文说明（字体用内置 Helvetica，避免嵌入）。 */
function makePdf(lines) {
  const text = lines
    .map((line, i) => `BT /F1 16 Tf 56 ${760 - i * 26} Td (${line.replace(/[()\\]/g, "\\$&")}) Tj ET`)
    .join("\n");
  const objects = [
    "<< /Type /Catalog /Pages 2 0 R >>",
    "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
    "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
    `<< /Length ${Buffer.byteLength(text, "latin1")} >>\nstream\n${text}\nendstream`,
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"
  ];
  let pdf = "%PDF-1.4\n";
  const offsets = [0];
  objects.forEach((body, idx) => {
    offsets.push(Buffer.byteLength(pdf, "latin1"));
    pdf += `${idx + 1} 0 obj\n${body}\nendobj\n`;
  });
  const xrefAt = Buffer.byteLength(pdf, "latin1");
  pdf += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  for (let i = 1; i <= objects.length; i += 1) {
    pdf += String(offsets[i]).padStart(10, "0") + " 00000 n \n";
  }
  pdf += `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R >>\nstartxref\n${xrefAt}\n%%EOF\n`;
  return Buffer.from(pdf, "latin1");
}

/* ==========================================================================
 * 2. 内存文件树
 * ========================================================================== */

const tree = new Map(); // '/docs/' → {type:'dir'} ; '/docs/a.txt' → {type:'file', content, mtime}
const uploads = new Map();

function dirKey(p) {
  const k = normKey(p);
  if (k === "/") return "/";
  return k.endsWith("/") ? k : k + "/";
}

function normKey(raw) {
  const text = String(raw == null ? "" : raw);
  if (!text.startsWith("/")) throw apiError("EINVAL", "路径必须以 / 开头");
  if (text.indexOf("\0") >= 0) throw apiError("EINVAL", "路径包含非法字符");
  if (text.length > 1024) throw apiError("EINVAL", "路径过长");
  const isDir = text.length > 1 && text.endsWith("/");
  const segs = text.split("/").filter(Boolean);
  const out = [];
  for (const seg of segs) {
    if (seg === ".") continue;
    if (seg === "..") throw apiError("EFORBIDDEN", "路径不允许走出根目录");
    out.push(seg);
  }
  if (!out.length) return "/";
  return "/" + out.join("/") + (isDir ? "/" : "");
}

function parentKey(key) {
  if (key === "/") return "/";
  const segs = key.split("/").filter(Boolean);
  segs.pop();
  if (!segs.length) return "/";
  return "/" + segs.join("/") + "/";
}

function baseName(key) {
  const segs = key.split("/").filter(Boolean);
  return segs.length ? segs[segs.length - 1] : "";
}

function getNode(key) {
  return tree.get(key) || null;
}

function requireDir(key) {
  const node = tree.get(dirKey(key));
  if (!node || node.type !== "dir") throw apiError("ENOTFOUND", "目录不存在");
  return dirKey(key);
}

function requireFile(key) {
  const node = tree.get(key);
  if (!node || node.type !== "file") throw apiError("ENOTFOUND", "文件不存在");
  return node;
}

function ensureParentDir(key) {
  const parent = parentKey(key);
  requireDir(parent);
}

function mkdirp(key) {
  if (!tree.has("/")) tree.set("/", { type: "dir", mtime: Date.now() });
  const segs = key.split("/").filter(Boolean);
  let acc = "/";
  for (const seg of segs) {
    acc += seg + "/";
    if (!tree.has(acc)) tree.set(acc, { type: "dir", mtime: Date.now() });
  }
}

function putFile(key, content, mtime) {
  ensureParentDir(key);
  tree.set(key, { type: "file", content, mtime: mtime || Date.now(), size: content.length });
}

function childrenOf(dirPath) {
  const prefix = dirPath === "/" ? "/" : dirPath;
  const out = [];
  for (const [key] of tree) {
    if (key === prefix || !key.startsWith(prefix)) continue;
    if (prefix === "/" && (key.startsWith("/.trash/") || key === "/.trash/")) continue;
    const rest = key.slice(prefix.length);
    if (!rest) continue;
    const firstSeg = rest.split("/")[0];
    const childKey = prefix + firstSeg + (rest.includes("/") ? "/" : "");
    if (out.indexOf(childKey) < 0) out.push(childKey);
  }
  return out.sort();
}

function walkFiles(key, out, depth) {
  const node = tree.get(key);
  if (!node) return out;
  if (node.type === "file") {
    out.push(key);
    return out;
  }
  if (depth > 32) return out;
  for (const child of childrenOf(dirKey(key))) {
    walkFiles(child, out, depth + 1);
  }
  return out;
}

/* ==========================================================================
 * 3. Entry 元数据
 * ========================================================================== */

const MIME = {
  txt: "text/plain; charset=utf-8", md: "text/markdown; charset=utf-8", markdown: "text/markdown; charset=utf-8",
  json: "application/json; charset=utf-8", csv: "text/csv; charset=utf-8", log: "text/plain; charset=utf-8",
  js: "text/javascript; charset=utf-8", css: "text/css; charset=utf-8", html: "text/html; charset=utf-8",
  svg: "image/svg+xml", png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif",
  webp: "image/webp", bmp: "image/bmp", ico: "image/x-icon",
  mp4: "video/mp4", webm: "video/webm", mov: "video/quicktime", mkv: "video/x-matroska",
  mp3: "audio/mpeg", wav: "audio/wav", flac: "audio/flac", ogg: "audio/ogg", m4a: "audio/mp4",
  pdf: "application/pdf", doc: "application/msword",
  docx: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
  xls: "application/vnd.ms-excel",
  xlsx: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  ppt: "application/vnd.ms-powerpoint",
  pptx: "application/vnd.openxmlformats-officedocument.presentationml.presentation",
  zip: "application/zip", rar: "application/vnd.rar", "7z": "application/x-7z-compressed",
  gz: "application/gzip", tar: "application/x-tar", bin: "application/octet-stream"
};

const KIND_BY_EXT = {
  image: ["png", "jpg", "jpeg", "gif", "webp", "bmp", "svg", "ico", "avif", "heic"],
  video: ["mp4", "webm", "mov", "mkv", "avi", "m4v"],
  audio: ["mp3", "wav", "flac", "aac", "ogg", "opus", "m4a"],
  pdf: ["pdf"],
  markdown: ["md", "markdown"],
  text: ["txt", "log", "csv", "tsv", "json", "xml", "yml", "yaml", "ini", "conf", "toml", "env",
    "sh", "js", "mjs", "ts", "jsx", "tsx", "css", "scss", "html", "htm", "py", "go", "rs",
    "java", "c", "h", "cpp", "hpp", "sql", "ps1", "bat", "cmd", "vue"],
  archive: ["zip", "rar", "7z", "tar", "gz", "bz2", "xz", "iso"],
  office: ["doc", "docx", "xls", "xlsx", "ppt", "pptx"]
};

const KIND_INDEX = (() => {
  const map = {};
  for (const [kind, exts] of Object.entries(KIND_BY_EXT)) {
    for (const ext of exts) map[ext] = kind;
  }
  return map;
})();

function extOf(name) {
  const base = String(name);
  const idx = base.lastIndexOf(".");
  if (idx <= 0 || idx === base.length - 1) return "";
  return base.slice(idx + 1).toLowerCase();
}

function entryOf(key) {
  const node = tree.get(key);
  if (!node) return null;
  const name = baseName(key);
  if (node.type === "dir") {
    return { name, path: dirKey(key), isDir: true, size: 0, mtime: rfc3339(node.mtime || Date.now()), ext: "", mime: "", kind: "folder" };
  }
  const ext = extOf(name);
  return {
    name,
    path: key,
    isDir: false,
    size: node.content ? node.content.length : node.size || 0,
    mtime: rfc3339(node.mtime || Date.now()),
    ext,
    mime: MIME[ext] || "application/octet-stream",
    kind: KIND_INDEX[ext] || "other"
  };
}

/* ==========================================================================
 * 4. 种子数据（中文名 / 嵌套目录 / 图片 / 音频 / PDF / 大文件）
 * ========================================================================== */

function seed() {
  tree.clear();
  mkdirp("/");
  mkdirp("/图片/");
  mkdirp("/文档/2026/");
  mkdirp("/下载/");
  mkdirp("/大文件/");
  mkdirp("/音频/");

  putFile("/欢迎使用云匣.md", Buffer.from(
    "# 欢迎使用云匣 XDrive\n\n" +
    "这是你自己的网盘，浏览起来像 Windows 资源管理器：\n\n" +
    "- 双击文件夹进入，`Backspace` 回上一级\n" +
    "- 拖文件或文件夹进窗口就会上传，目录结构原样保留\n" +
    "- 选中后按 `Ctrl+C` / `Ctrl+X` / `Ctrl+V` 复制、剪切、粘贴\n" +
    "- `Ctrl+A` 全选，空白处按住拖出选框也能多选\n" +
    "- 选中多项按右键可以「下载」，服务端会打包成一个 ZIP\n\n" +
    "## 预览\n\n" +
    "图片、视频、音频、PDF、文本和 Markdown 都能直接看；\n" +
    "Markdown 只做最小安全渲染（标题 / 列表 / 代码块 / 链接），所有内容先转义。\n\n" +
    "## 小提示\n\n" +
    "这个目录是 mock 服务的内存数据，重启后回到初始状态。\n",
    "utf8"), Date.now() - 1000 * 60 * 12);

  putFile("/随手记.txt", Buffer.from(
    "2026-12-02\n" +
    "1. 把下载目录里的东西整理一下\n" +
    "2. 季度报告补上第三页的图表\n" +
    "3. 备份镜像记得传完删本地\n",
    "utf8"), Date.now() - 1000 * 60 * 60 * 5);

  putFile("/图片/山间清晨.png", makePng(720, 460, (x, y, w, h) => {
    const t = y / h;
    /* 远山三层 + 太阳 + 天空渐变：一张看起来像照片的占位图 */
    const sun = Math.exp(-(((x - w * 0.74) ** 2 + (y - h * 0.24) ** 2) / 9000));
    const ridge1 = h * 0.52 + Math.sin(x / 120) * 26 + Math.sin(x / 41) * 8;
    const ridge2 = h * 0.66 + Math.sin(x / 90 + 1.4) * 30 + Math.sin(x / 33) * 9;
    const ridge3 = h * 0.82 + Math.sin(x / 64 + 2.2) * 18;
    let r = 150 + 70 * (1 - t) + 90 * sun;
    let g = 195 + 40 * (1 - t) + 70 * sun;
    let b = 225 - 30 * t + 10 * sun;
    if (y > ridge1) { r = 118 + 18 * Math.sin(x / 55); g = 150 + 22 * Math.sin(x / 47); b = 138; }
    if (y > ridge2) { r = 78 + 14 * Math.sin(x / 38); g = 122 + 18 * Math.sin(x / 61); b = 104; }
    if (y > ridge3) { r = 46 + 10 * Math.sin(x / 29); g = 84 + 12 * Math.sin(x / 44); b = 70; }
    return [Math.max(0, Math.min(255, Math.round(r))), Math.max(0, Math.min(255, Math.round(g))), Math.max(0, Math.min(255, Math.round(b)))];
  }), Date.now() - 1000 * 60 * 60 * 26);

  putFile("/图片/海边日落.png", makePng(640, 400, (x, y, w, h) => {
    const horizon = h * 0.58;
    const sunY = horizon - h * 0.03;
    const sun = Math.exp(-(((x - w * 0.62) ** 2 + (y - sunY) ** 2) / 5200));
    if (y < horizon) {
      const sky = 1 - y / horizon;
      const r = 28 + 210 * sky + 120 * sun;
      const g = 34 + 120 * sky + 90 * sun;
      const b = 78 + 80 * sky + 40 * sun;
      return [Math.min(255, Math.round(r)), Math.min(255, Math.round(g)), Math.min(255, Math.round(b))];
    }
    const depth = (y - horizon) / (h - horizon);
    const stripe = Math.sin(y / 4.2) * 0.06 + Math.sin(x / 30 + y / 7) * 0.03;
    const glow = Math.exp(-(((x - w * 0.62) ** 2) / 16000)) * (1 - depth) * 0.8;
    const r = 70 + 55 * glow + 20 * stripe;
    const g = 62 + 38 * glow + 16 * stripe;
    const b = 92 + 24 * glow;
    return [Math.min(255, Math.round(r)), Math.min(255, Math.round(g)), Math.min(255, Math.round(b))];
  }), Date.now() - 1000 * 60 * 60 * 50);

  putFile("/图片/图标示例.svg", Buffer.from(
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64" width="64" height="64">' +
    '<rect width="64" height="64" rx="14" fill="#1E6CE0"/>' +
    '<rect x="12" y="19" width="40" height="11" rx="4" fill="none" stroke="#fff" stroke-width="4"/>' +
    '<path d="M15 30v18a4 4 0 0 0 4 4h26a4 4 0 0 0 4-4V30" fill="none" stroke="#fff" stroke-width="4"/>' +
    '<rect x="26" y="36" width="12" height="9" rx="2" fill="#fff"/></svg>', "utf8"),
    Date.now() - 1000 * 60 * 60 * 70);

  putFile("/文档/项目计划.md", Buffer.from(
    "# 云匣 XDrive · 12 月计划\n\n" +
    "## 目标\n\n" +
    "1. 前端换成资源管理器交互（列表 / 网格、框选、拖拽）\n" +
    "2. 分片上传在弱网下能续传\n" +
    "3. 回收站支持恢复与彻底删除\n\n" +
    "## 风险\n\n" +
    "- 万级文件的首屏渲染：必须窗口化，DOM 行数控制在可视区 + overscan\n" +
    "- XShell 里页面下载会被拦截，批量下载要走 `net.download`\n\n" +
    "## 验收\n\n" +
    "- [x] 门禁绿灯\n- [ ] 10000 条滚动不掉帧\n- [ ] 三种存储驱动切换只需改 config\n",
    "utf8"), Date.now() - 1000 * 60 * 60 * 8);

  putFile("/文档/会议记录.txt", Buffer.from(
    "2026-12-01 周会\n" +
    "参会：我、阿岚、老陈\n\n" +
    "1. 存储驱动：SeaweedFS 与 COS 共用同一套 S3 代码，只改 config\n" +
    "2. 上传：8 MiB 一片，同一文件的片顺序上传，失败从 status.received 续\n" +
    "3. 下载：批量走 POST /api/zip，一个请求一个流，前端用 ReadableStream 画进度\n" +
    "4. 下周把回收站的恢复路径补上 sidecar 的 original 回填\n",
    "utf8"), Date.now() - 1000 * 60 * 60 * 30);

  putFile("/文档/2026/季度报告.pdf", makePdf([
    "XDrive quarterly report (mock)",
    "Q4 2026 - storage & sync",
    "1. Local driver stable on mf01",
    "2. SeaweedFS endpoint 127.0.0.1:8333 path-style",
    "3. COS virtual-host style, Content-Length exact",
    "Note: this PDF is generated by tools/mock-api.mjs"
  ]), Date.now() - 1000 * 60 * 60 * 72);

  putFile("/文档/2026/预算.csv", Buffer.from(
    "项目,预算(元),已用(元)\n服务器,1200,980\n域名与证书,300,300\n备份存储,600,240\n",
    "utf8"), Date.now() - 1000 * 60 * 60 * 96);

  putFile("/下载/示例数据.json", Buffer.from(
    JSON.stringify({ app: "xdrive", version: "0.1.0", drivers: ["local", "seaweedfs", "cos"] }, null, 2),
    "utf8"), Date.now() - 1000 * 60 * 60 * 4);

  putFile("/音频/提示音.wav", makeWav(1.6), Date.now() - 1000 * 60 * 60 * 120);

  const big = Buffer.alloc(24 * 1024 * 1024);
  for (let i = 0; i < big.length; i += 4096) big.write(`XD-${i}`, i, "ascii");
  putFile("/大文件/备份镜像.bin", big, Date.now() - 1000 * 60 * 60 * 150);

  mkdirp("/.trash/");

  if (BIG_LIST > 0) {
    mkdirp("/大列表/");
    const total = Math.min(BIG_LIST, 100000);
    for (let i = 1; i <= total; i += 1) {
      const name = "文件" + String(i).padStart(5, "0") + ".txt";
      putFile("/大列表/" + name, Buffer.from("第 " + i + " 个文件（性能验证用）\n", "utf8"),
        Date.now() - i * 1000);
    }
    console.log(`已预置大列表：/大列表/ ${total} 项`);
  }
}

/* ==========================================================================
 * 5. HTTP 基础设施
 * ========================================================================== */

const sessions = new Map();
const loginAttempts = new Map();

function parseCookies(header) {
  const out = {};
  String(header || "").split(";").forEach((part) => {
    const idx = part.indexOf("=");
    if (idx < 0) return;
    out[part.slice(0, idx).trim()] = decodeURIComponent(part.slice(idx + 1).trim());
  });
  return out;
}

function sessionOf(req) {
  const cookies = parseCookies(req.headers.cookie);
  const token = cookies.xd_sid;
  if (!token) return null;
  const exp = sessions.get(token);
  if (!exp) return null;
  if (exp < Date.now()) {
    sessions.delete(token);
    return null;
  }
  return { token, user: "owner" };
}

function sendJson(res, status, obj, extraHeaders) {
  const body = Buffer.from(JSON.stringify(obj), "utf8");
  const headers = Object.assign({
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": body.length,
    "Cache-Control": "no-store"
  }, extraHeaders || {});
  res.writeHead(status, headers);
  res.end(body);
}

function sendError(res, err) {
  const code = (err && err.code) || "EIO";
  const status = STATUS_BY_CODE[code] || 500;
  sendJson(res, status, { error: { code, message: err && err.message ? err.message : MESSAGES[code] } });
}

function readBody(req, limit) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let total = 0;
    req.on("data", (chunk) => {
      total += chunk.length;
      if (total > limit) {
        reject(apiError("ELIMIT", "请求体过大"));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

async function readJson(req) {
  const body = await readBody(req, 2 * 1024 * 1024);
  if (!body.length) return {};
  try {
    return JSON.parse(body.toString("utf8"));
  } catch (err) {
    throw apiError("EINVAL", "请求体不是合法 JSON");
  }
}

function contentDisposition(name) {
  const ascii = String(name).replace(/[^\x20-\x7e]/g, "_").replace(/["\\]/g, "_");
  return `attachment; filename="${ascii}"; filename*=UTF-8''${encodeURIComponent(name)}`;
}

/* ==========================================================================
 * 6. API 实现
 * ========================================================================== */

const routes = {
  "POST /api/login": async (req, res) => {
    const ip = req.socket.remoteAddress || "?";
    const attempt = loginAttempts.get(ip) || { count: 0, reset: Date.now() + 5 * 60 * 1000 };
    if (Date.now() > attempt.reset) {
      attempt.count = 0;
      attempt.reset = Date.now() + 5 * 60 * 1000;
    }
    loginAttempts.set(ip, attempt);
    if (attempt.count >= 5) throw apiError("ERATE", "尝试次数过多，请 5 分钟后再试");

    const body = await readJson(req);
    if (!body.password) throw apiError("EINVAL", "密码不能为空");
    if (body.password !== PASSWORD) {
      attempt.count += 1;
      throw apiError("EAUTH", "密码错误");
    }
    attempt.count = 0;
    const token = crypto.randomBytes(16).toString("hex");
    const expires = Date.now() + 30 * 24 * 3600 * 1000;
    sessions.set(token, expires);
    sendJson(res, 200, { ok: true, user: "owner", expires: Math.floor(expires / 1000) }, {
      "Set-Cookie": `xd_sid=${token}; Path=/; HttpOnly; SameSite=Lax; Max-Age=2592000`
    });
  },

  "POST /api/logout": async (req, res, ctx) => {
    if (ctx.session) sessions.delete(ctx.session.token);
    sendJson(res, 200, { ok: true }, { "Set-Cookie": "xd_sid=; Path=/; Max-Age=0" });
  },

  "GET /api/me": async (req, res) => {
    sendJson(res, 200, { user: "owner", driver: "local", root: "/", shell: false, version: "0.1.0-mock" });
  },

  "GET /api/healthz": async (req, res) => {
    sendJson(res, 200, {
      ok: true, driver: "local", version: "0.1.0-mock", buildId: "mock",
      uptimeS: Math.floor(process.uptime())
    });
  },

  "GET /api/list": async (req, res, ctx) => {
    const dir = requireDir(ctx.query.get("path") || "/");
    const children = childrenOf(dir);
    const entries = children.map(entryOf).filter(Boolean);
    const truncated = entries.length > 10000;
    /* 验证前端加载态/过渡用：--list-delay 600 把目录切换拖慢到肉眼可见 */
    if (LIST_DELAY) await sleep(LIST_DELAY);
    sendJson(res, 200, { path: dir, entries: truncated ? entries.slice(0, 10000) : entries, truncated });
  },

  "GET /api/stat": async (req, res, ctx) => {
    const key = normKey(ctx.query.get("path"));
    let entry = entryOf(key);
    if (!entry && !key.endsWith("/") && tree.has(key + "/")) entry = entryOf(key + "/");
    if (!entry) throw apiError("ENOTFOUND", "路径不存在");
    sendJson(res, 200, { entry });
  },

  "GET /api/search": async (req, res, ctx) => {
    const q = String(ctx.query.get("q") || "");
    if (!q) throw apiError("EINVAL", "q 不能为空");
    if (q.length > 128) throw apiError("EINVAL", "q 太长");
    const limit = Math.min(1000, Number(ctx.query.get("limit")) || 200);
    const maxDepth = Math.min(32, Number(ctx.query.get("maxDepth")) || 8);
    const scope = requireDir(ctx.query.get("path") || "/");
    const needle = q.toLowerCase();
    const out = [];
    let truncated = false;

    function walk(key, depth) {
      if (out.length >= limit) {
        truncated = true;
        return;
      }
      if (depth > maxDepth) return;
      for (const child of childrenOf(dirKey(key))) {
        if (out.length >= limit) {
          truncated = true;
          return;
        }
        const name = baseName(child);
        if (name.toLowerCase().indexOf(needle) >= 0) out.push(entryOf(child));
        const node = tree.get(child);
        if (node && node.type === "dir") walk(child, depth + 1);
      }
    }
    walk(scope, 0);
    sendJson(res, 200, { entries: out.filter(Boolean), truncated });
  },

  "GET /api/text": async (req, res, ctx) => {
    const key = normKey(ctx.query.get("path"));
    const entry = entryOf(key);
    if (!entry) throw apiError("ENOTFOUND", "文件不存在");
    if (!["text", "markdown", "other"].includes(entry.kind)) throw apiError("EINVAL", "不是文本文件");
    const node = requireFile(key);
    const max = Math.min(8 * 1024 * 1024, Number(ctx.query.get("max")) || 1024 * 1024);
    const head = node.content.subarray(0, Math.min(8192, node.content.length));
    if (head.includes(0)) throw apiError("EINVAL", "疑似二进制文件");
    const slice = node.content.subarray(0, max);
    sendJson(res, 200, {
      path: key,
      text: slice.toString("utf8"),
      encoding: "utf-8",
      truncated: node.content.length > max,
      bytes: node.content.length
    });
  },

  "POST /api/mkdir": async (req, res) => {
    const body = await readJson(req);
    const key = dirKey(normKey(body.path));
    if (key === "/") throw apiError("EEXIST", "根目录已存在");
    if (tree.has(key)) throw apiError("EEXIST", "同名目录已存在");
    ensureParentDir(key);
    tree.set(key, { type: "dir", mtime: Date.now() });
    sendJson(res, 200, { ok: true, entry: entryOf(key) });
  },

  "POST /api/rename": async (req, res) => {
    const body = await readJson(req);
    const from = normKey(body.path);
    const name = String(body.name || "").trim();
    if (!name) throw apiError("EINVAL", "名称不能为空");
    if (name === "." || name === "..") throw apiError("EINVAL", "名称非法");
    if (name.indexOf("/") >= 0) throw apiError("EINVAL", "名称不能包含 /");
    if (name.length > 255) throw apiError("EINVAL", "名称过长");
    const isDir = from.endsWith("/");
    const sourceKey = isDir ? dirKey(from) : from;
    const node = tree.get(sourceKey);
    if (!node) throw apiError("ENOTFOUND", "源路径不存在");
    const toKey = parentKey(sourceKey) + name + (isDir ? "/" : "");
    if (toKey === sourceKey) {
      sendJson(res, 200, { ok: true, entry: entryOf(sourceKey) });
      return;
    }
    if (tree.has(toKey)) throw apiError("EEXIST", "同名项目已存在");
    renameKey(sourceKey, toKey);
    sendJson(res, 200, { ok: true, entry: entryOf(toKey) });
  },

  "POST /api/move": async (req, res) => {
    const body = await readJson(req);
    const dest = requireDir(body.dest || "/");
    const paths = Array.isArray(body.paths) ? body.paths : [];
    const moved = [];
    const failed = [];
    for (const raw of paths) {
      try {
        const from = normKey(raw);
        const sourceKey = from.endsWith("/") ? dirKey(from) : from;
        const node = tree.get(sourceKey);
        if (!node) throw apiError("ENOTFOUND", "源路径不存在");
        const target = dest + baseName(sourceKey) + (node.type === "dir" ? "/" : "");
        if (target === sourceKey) {
          moved.push({ from: raw, to: target });
          continue;
        }
        if (node.type === "dir" && (dest + "").startsWith(sourceKey)) {
          throw apiError("EINVAL", "不能把目录移动到它自己的子目录");
        }
        if (tree.has(target) && !body.overwrite) throw apiError("EEXIST", "目标已存在");
        if (tree.has(target) && body.overwrite) removeKey(target);
        renameKey(sourceKey, target);
        moved.push({ from: raw, to: target });
      } catch (err) {
        failed.push({ path: raw, code: err.code || "EIO", message: err.message });
      }
    }
    sendJson(res, 200, { ok: failed.length === 0, moved, failed });
  },

  "POST /api/copy": async (req, res) => {
    const body = await readJson(req);
    const dest = requireDir(body.dest || "/");
    const paths = Array.isArray(body.paths) ? body.paths : [];
    const copied = [];
    const failed = [];
    let budget = 2000;
    for (const raw of paths) {
      try {
        budget -= 1;
        if (budget < 0) throw apiError("ELIMIT", "单次复制上限 2000 项");
        const from = normKey(raw);
        const sourceKey = from.endsWith("/") ? dirKey(from) : from;
        const node = tree.get(sourceKey);
        if (!node) throw apiError("ENOTFOUND", "源路径不存在");
        const target = dest + baseName(sourceKey) + (node.type === "dir" ? "/" : "");
        if (target === sourceKey) throw apiError("EINVAL", "不能复制到自身");
        if (tree.has(target) && !body.overwrite) throw apiError("EEXIST", "目标已存在");
        if (tree.has(target) && body.overwrite) removeKey(target);
        copyKey(sourceKey, target);
        copied.push({ from: raw, to: target });
      } catch (err) {
        failed.push({ path: raw, code: err.code || "EIO", message: err.message });
      }
    }
    sendJson(res, 200, { ok: failed.length === 0, copied, failed });
  },

  "POST /api/delete": async (req, res) => {
    const body = await readJson(req);
    const paths = Array.isArray(body.paths) ? body.paths : [];
    const permanent = !!body.permanent;
    const trashed = [];
    const failed = [];
    const ts = new Date().toISOString().replace(/[-:]/g, "").replace(/\.\d{3}Z$/, "Z");
    const trashRoot = `/.trash/${ts}/`;
    for (const raw of paths) {
      try {
        const from = normKey(raw);
        if (from === "/") throw apiError("EINVAL", "不能删除根目录");
        const sourceKey = from.endsWith("/") ? dirKey(from) : from;
        const node = tree.get(sourceKey);
        if (!node) throw apiError("ENOTFOUND", "路径不存在");
        if (permanent) {
          removeKey(sourceKey);
          trashed.push({ path: raw, trashPath: "" });
          continue;
        }
        mkdirp(trashRoot);
        const meta = tree.get(trashRoot + ".meta.json");
        const metaData = meta ? JSON.parse(meta.content.toString("utf8")) : {};
        const name = baseName(sourceKey);
        metaData[name] = {
          original: sourceKey,
          isDir: node.type === "dir",
          size: node.content ? node.content.length : 0,
          deletedAt: new Date().toISOString()
        };
        tree.set(trashRoot + ".meta.json", {
          type: "file", content: Buffer.from(JSON.stringify(metaData), "utf8"), mtime: Date.now()
        });
        const target = trashRoot + name + (node.type === "dir" ? "/" : "");
        if (tree.has(target)) removeKey(target);
        renameKey(sourceKey, target);
        trashed.push({ path: raw, trashPath: target });
      } catch (err) {
        failed.push({ path: raw, code: err.code || "EIO", message: err.message });
      }
    }
    sendJson(res, 200, { ok: failed.length === 0, trashed, failed });
  },

  "GET /api/trash": async (req, res) => {
    if (LIST_DELAY) await sleep(LIST_DELAY);
    const items = [];
    for (const key of [...tree.keys()]) {
      if (!key.startsWith("/.trash/")) continue;
      const rest = key.slice("/.trash/".length);
      if (!rest) continue;
      const segs = rest.split("/").filter(Boolean);
      /* 只取「时间戳目录的直接子项」；.meta.json 与更深层的内容不算独立条目 */
      if (segs.length !== 2) continue;
      const ts = segs[0];
      const name = segs[1];
      if (name === ".meta.json") continue;
      const node = tree.get(key);
      if (!node) continue;
      const meta = tree.get(`/.trash/${ts}/.meta.json`);
      let original = "/" + name;
      if (meta) {
        try {
          const data = JSON.parse(meta.content.toString("utf8"));
          if (data[name] && data[name].original) original = data[name].original;
        } catch (err) { /* 忽略坏 meta */ }
      }
      items.push({
        trashPath: node.type === "dir" ? dirKey(key) : key,
        name,
        size: node.content ? node.content.length : 0,
        mtime: rfc3339(node.mtime || Date.now()),
        isDir: node.type === "dir",
        original
      });
    }
    items.sort((a, b) => (a.mtime < b.mtime ? 1 : -1));
    sendJson(res, 200, { items });
  },

  "POST /api/trash/restore": async (req, res) => {
    const body = await readJson(req);
    const paths = Array.isArray(body.trashPaths) ? body.trashPaths : [];
    const restored = [];
    const failed = [];
    for (const raw of paths) {
      try {
        const from = normKey(raw);
        if (!from.startsWith("/.trash/")) throw apiError("EINVAL", "不是回收站路径");
        const sourceKey = from.endsWith("/") ? dirKey(from) : from;
        const node = tree.get(sourceKey);
        if (!node) throw apiError("ENOTFOUND", "回收站里没有这一项");
        const segs = from.split("/").filter(Boolean);
        const ts = segs[1];
        const name = baseName(sourceKey);
        const meta = tree.get(`/.trash/${ts}/.meta.json`);
        let original = "/" + name;
        if (meta) {
          try {
            const data = JSON.parse(meta.content.toString("utf8"));
            if (data[name] && data[name].original) original = data[name].original;
          } catch (err) { /* 忽略 */ }
        }
        let target = node.type === "dir" ? dirKey(original) : original;
        mkdirp(node.type === "dir" ? parentKey(target) : parentKey(target));
        if (tree.has(target)) {
          const dir = parentKey(target);
          const ext = node.type === "dir" ? "" : "." + extOf(name);
          const stem = node.type === "dir" ? name : name.slice(0, name.length - ext.length);
          let n = 1;
          do {
            target = dir + stem + " (恢复 " + n + ")" + ext + (node.type === "dir" ? "/" : "");
            n += 1;
          } while (tree.has(target) && n < 1000);
        }
        renameKey(sourceKey, target);
        restored.push({ from: raw, to: target });
      } catch (err) {
        failed.push({ path: raw, code: err.code || "EIO", message: err.message });
      }
    }
    sendJson(res, 200, { ok: failed.length === 0, restored, failed });
  },

  "POST /api/trash/purge": async (req, res) => {
    const body = await readJson(req);
    if (body.all) {
      for (const key of [...tree.keys()]) {
        if (key.startsWith("/.trash/")) tree.delete(key);
      }
      mkdirp("/.trash/");
      sendJson(res, 200, { ok: true, purged: "all" });
      return;
    }
    const paths = Array.isArray(body.trashPaths) ? body.trashPaths : [];
    for (const raw of paths) {
      const key = normKey(raw);
      if (!key.startsWith("/.trash/")) throw apiError("EINVAL", "不是回收站路径");
      removeKey(key.endsWith("/") ? dirKey(key) : key);
    }
    sendJson(res, 200, { ok: true, purged: paths.length });
  },

  "POST /api/upload/begin": async (req, res) => {
    const body = await readJson(req);
    const dir = requireDir(body.path || "/");
    const name = String(body.name || "").trim();
    if (!name || name.indexOf("/") >= 0) throw apiError("EINVAL", "文件名非法");
    const size = Number(body.size);
    if (!isFinite(size) || size < 0) throw apiError("EINVAL", "size 非法");
    if (size > MAX_FILE) throw apiError("ELIMIT", "单文件上限 32 GiB");
    const target = dir + name;
    if (tree.has(target) && !body.overwrite) throw apiError("EEXIST", "同名文件已存在");

    /* 同名同尺寸的未完成上传：当作续传 */
    for (const [id, up] of uploads) {
      if (up.dir === dir && up.name === name && up.size === size) {
        sendJson(res, 200, { uploadId: id, chunkSize: CHUNK_LIMIT, received: up.received });
        return;
      }
    }
    const id = "u_" + crypto.randomBytes(8).toString("hex");
    uploads.set(id, {
      dir, name, size, received: 0, chunks: [],
      mtime: body.mtime ? Date.parse(body.mtime) : Date.now(),
      overwrite: !!body.overwrite
    });
    sendJson(res, 200, { uploadId: id, chunkSize: CHUNK_LIMIT, received: 0 });
  },

  "PUT /api/upload/part": async (req, res, ctx) => {
    const id = ctx.query.get("uploadId");
    const up = uploads.get(id);
    if (!up) throw apiError("ENOTFOUND", "上传会话不存在");
    const offset = Number(ctx.query.get("offset"));
    if (!isFinite(offset) || offset !== up.received) {
      throw apiError("EEXIST", "offset 与已收字节不一致，请从 status.received 续传");
    }
    const body = await readBody(req, CHUNK_LIMIT + 1024);
    if (body.length > CHUNK_LIMIT) throw apiError("ELIMIT", "单个分片不能超过 8 MiB");
    if (SLOW) await sleep(SLOW_MS);
    up.chunks.push(body);
    up.received += body.length;
    sendJson(res, 200, { uploadId: id, received: up.received });
  },

  "GET /api/upload/status": async (req, res, ctx) => {
    const id = ctx.query.get("uploadId");
    const up = uploads.get(id);
    if (!up) throw apiError("ENOTFOUND", "上传会话不存在");
    sendJson(res, 200, { uploadId: id, received: up.received, size: up.size });
  },

  "POST /api/upload/finish": async (req, res) => {
    const body = await readJson(req);
    const up = uploads.get(body.uploadId);
    if (!up) throw apiError("ENOTFOUND", "上传会话不存在");
    if (up.received < up.size) throw apiError("EINVAL", "还有分片没传完");
    const target = up.dir + up.name;
    if (tree.has(target) && !up.overwrite) {
      uploads.delete(body.uploadId);
      throw apiError("EEXIST", "同名文件已存在");
    }
    const content = Buffer.concat(up.chunks);
    putFile(target, content, up.mtime);
    uploads.delete(body.uploadId);
    sendJson(res, 200, { ok: true, entry: entryOf(target) });
  },

  "DELETE /api/upload": async (req, res, ctx) => {
    const id = ctx.query.get("uploadId");
    uploads.delete(id);
    sendJson(res, 200, { ok: true });
  },

  "GET /api/download": async (req, res, ctx) => {
    const key = normKey(ctx.query.get("path"));
    const entry = entryOf(key);
    if (!entry || entry.isDir) throw apiError("ENOTFOUND", "文件不存在");
    const node = requireFile(key);
    const content = node.content;
    const total = content.length;
    const etag = `"${total}-${node.mtime || 0}"`;
    const ifRange = req.headers["if-range"];
    let rangeHeader = req.headers.range;
    /* If-Range 不匹配（或没带）时的语义：不匹配就回 200 全量 */
    if (ifRange && ifRange !== etag) rangeHeader = null;

    let start = 0;
    let end = total - 1;
    let status = 200;
    if (rangeHeader) {
      const m = /^bytes=(\d*)-(\d*)$/.exec(String(rangeHeader).trim());
      if (m) {
        if (m[1] === "" && m[2] !== "") {
          const suffix = Number(m[2]);
          start = Math.max(0, total - suffix);
          end = total - 1;
        } else {
          start = Number(m[1]);
          end = m[2] === "" ? total - 1 : Math.min(Number(m[2]), total - 1);
        }
        if (start > end || start >= total) {
          res.writeHead(416, { "Content-Range": `bytes */${total}` });
          res.end();
          return;
        }
        status = 206;
      }
    }

    const body = content.subarray(start, end + 1);
    const headers = {
      "Content-Type": entry.mime || "application/octet-stream",
      "Content-Length": body.length,
      "Accept-Ranges": "bytes",
      "Cache-Control": "no-store",
      "Content-Disposition": contentDisposition(entry.name),
      ETag: etag,
      "Last-Modified": new Date(node.mtime || Date.now()).toUTCString()
    };
    if (status === 206) headers["Content-Range"] = `bytes ${start}-${end}/${total}`;
    res.writeHead(status, headers);
    if (req.method === "HEAD") {
      res.end();
      return;
    }
    res.end(body);
  },

  "POST /api/zip": async (req, res) => {
    const body = await readJson(req);
    const paths = Array.isArray(body.paths) ? body.paths : [];
    if (!paths.length) throw apiError("EINVAL", "paths 不能为空");
    if (paths.length > MAX_ZIP_TOP) throw apiError("ELIMIT", "单次最多打包 2000 个顶层项");

    const plan = [];
    for (const raw of paths) {
      const key0 = normKey(raw);
      const key = key0.endsWith("/") ? dirKey(key0) : key0;
      const node = tree.get(key);
      if (!node) throw apiError("ENOTFOUND", "路径不存在：" + raw);
      const top = baseName(key);
      if (node.type === "file") {
        plan.push({ name: top, key });
      } else {
        for (const fileKey of walkFiles(key, [], 0)) {
          const rel = fileKey.slice(key.length);
          plan.push({ name: top + "/" + rel, key: fileKey });
        }
      }
      if (plan.length > MAX_ZIP_ITEMS) throw apiError("ELIMIT", "递归后超过 20000 条");
    }

    const zipName = String(body.name || "xdrive-" + nowSeconds()).replace(/[\\/:*?"<>|]/g, "_") + ".zip";
    res.writeHead(200, {
      "Content-Type": "application/zip",
      "Content-Disposition": contentDisposition(zipName),
      "Cache-Control": "no-store",
      "Transfer-Encoding": "chunked"
    });

    const central = [];
    let offset = 0;
    for (const item of plan) {
      const node = tree.get(item.key);
      if (!node || node.type !== "file") continue;
      const data = node.content;
      const ext = extOf(item.name);
      const deflate = ["text", "markdown", "office", "other", "archive"].includes(KIND_INDEX[ext] || "other");
      const compressed = deflate ? zlib.deflateRawSync(data, { level: 6 }) : null;
      const useDeflate = compressed && compressed.length < data.length;
      const payload = useDeflate ? compressed : data;
      const method = useDeflate ? 8 : 0;
      const crc = crc32(data);
      const nameBuf = Buffer.from(item.name, "utf8");

      const local = Buffer.alloc(30);
      local.writeUInt32LE(0x04034b50, 0);
      local.writeUInt16LE(20, 4);
      local.writeUInt16LE(0x0800, 6);
      local.writeUInt16LE(method, 8);
      local.writeUInt16LE(0, 10);
      local.writeUInt16LE(0x21, 12);
      local.writeUInt32LE(crc, 14);
      local.writeUInt32LE(payload.length, 18);
      local.writeUInt32LE(data.length, 22);
      local.writeUInt16LE(nameBuf.length, 26);
      local.writeUInt16LE(0, 28);

      res.write(Buffer.concat([local, nameBuf, payload]));
      central.push({
        name: nameBuf, method, crc,
        compSize: payload.length, size: data.length, offset
      });
      offset += local.length + nameBuf.length + payload.length;
    }

    let centralSize = 0;
    for (const item of central) {
      const header = Buffer.alloc(46);
      header.writeUInt32LE(0x02014b50, 0);
      header.writeUInt16LE(20, 4);
      header.writeUInt16LE(20, 6);
      header.writeUInt16LE(0x0800, 8);
      header.writeUInt16LE(item.method, 10);
      header.writeUInt16LE(0, 12);
      header.writeUInt16LE(0x21, 14);
      header.writeUInt32LE(item.crc, 16);
      header.writeUInt32LE(item.compSize, 20);
      header.writeUInt32LE(item.size, 24);
      header.writeUInt16LE(item.name.length, 28);
      header.writeUInt16LE(0, 30);
      header.writeUInt16LE(0, 32);
      header.writeUInt16LE(0, 34);
      header.writeUInt16LE(0, 36);
      header.writeUInt32LE(0, 38);
      header.writeUInt32LE(item.offset, 42);
      res.write(Buffer.concat([header, item.name]));
      centralSize += header.length + item.name.length;
    }

    const eocd = Buffer.alloc(22);
    eocd.writeUInt32LE(0x06054b50, 0);
    eocd.writeUInt16LE(0, 4);
    eocd.writeUInt16LE(0, 6);
    eocd.writeUInt16LE(central.length, 8);
    eocd.writeUInt16LE(central.length, 10);
    eocd.writeUInt32LE(centralSize, 12);
    eocd.writeUInt32LE(offset, 16);
    eocd.writeUInt16LE(0, 20);
    res.end(eocd);
  }
};

/* ---------------- 树操作 ---------------- */

function renameKey(from, to) {
  const node = tree.get(from);
  if (!node) return;
  const isDir = node.type === "dir";
  const keys = [...tree.keys()].filter((key) => key === from || (isDir && key.startsWith(from)));
  for (const key of keys.sort()) {
    const next = to + key.slice(from.length);
    const value = tree.get(key);
    tree.delete(key);
    tree.set(next, value);
  }
}

function copyKey(from, to) {
  const node = tree.get(from);
  if (!node) return;
  if (node.type === "dir") {
    tree.set(to, { type: "dir", mtime: Date.now() });
    for (const child of childrenOf(dirKey(from))) {
      copyKey(child, to + child.slice(from.length));
    }
    return;
  }
  tree.set(to, { type: "file", content: Buffer.from(node.content), mtime: node.mtime, size: node.size });
}

function removeKey(from) {
  const node = tree.get(from);
  if (!node) return;
  if (node.type === "dir") {
    const prefix = dirKey(from);
    for (const key of [...tree.keys()]) {
      if (key === from || key.startsWith(prefix)) tree.delete(key);
    }
    return;
  }
  tree.delete(from);
}

/* ==========================================================================
 * 7. API server
 * ========================================================================== */

function proxyRequest(req, res) {
  proxyTo(PROXY, req, res, "");
}

/** 通用反代：把 /localcache/* 剥前缀后转给本机 locald（开发/验收用，生产走壳的 svc.localhost）。 */
function proxyTo(base, req, res, stripPrefix) {
  let rest = req.url;
  if (stripPrefix && rest.startsWith(stripPrefix)) rest = rest.slice(stripPrefix.length);
  if (!rest.startsWith("/")) rest = "/" + rest;
  let target;
  try {
    target = new URL(rest, base);
  } catch (err) {
    sendJson(res, 500, { error: { code: "EIO", message: "代理地址不合法" } });
    return;
  }
  const lib = target.protocol === "https:" ? https : http;
  const headers = Object.assign({}, req.headers, { host: target.host });
  delete headers["content-length"];
  const upstream = lib.request({
    protocol: target.protocol,
    hostname: target.hostname,
    port: target.port || (target.protocol === "https:" ? 443 : 80),
    path: target.pathname + target.search,
    method: req.method,
    headers
  }, (pres) => {
    res.writeHead(pres.statusCode || 502, pres.headers);
    pres.pipe(res);
  });
  upstream.on("error", (err) => {
    sendJson(res, 502, { error: { code: "EIO", message: "上游不可达：" + err.message } });
  });
  req.pipe(upstream);
}

const server = http.createServer(async (req, res) => {
  const startedAt = Date.now();
  const url = new URL(req.url, "http://localhost");
  const pathname = decodeURIComponent(url.pathname);

  res.on("finish", () => {
    if (QUIET) return;
    const ms = Date.now() - startedAt;
    console.log(`[api] ${req.method} ${pathname}${url.search ? "?" + url.searchParams.toString() : ""} ` +
      `→ ${res.statusCode} (${ms}ms)`);
  });

  if (PROXY && (pathname.startsWith("/api/") || pathname === "/s" || pathname.startsWith("/s/"))) {
    proxyRequest(req, res);
    return;
  }

  /* 本机缓存加速器的开发通道：/localcache/* → 本地 locald（默认 127.0.0.1:18760）。
   * 生产里不用这条：页面直接 fetch https://svc.localhost/localcache/...（壳托管）。 */
  if (pathname === "/localcache" || pathname.startsWith("/localcache/")) {
    proxyTo(LOCALCACHE_UPSTREAM, req, res, "/localcache");
    return;
  }

  /* 跨源调试（`?api=http://127.0.0.1:8791`）：放行带凭据的 CORS */
  if (req.headers.origin) {
    res.setHeader("Access-Control-Allow-Origin", req.headers.origin);
    res.setHeader("Access-Control-Allow-Credentials", "true");
    res.setHeader("Access-Control-Allow-Headers", "Content-Type, X-XD-Request");
    res.setHeader("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS");
    res.setHeader("Vary", "Origin");
    if (req.method === "OPTIONS") {
      res.writeHead(204);
      res.end();
      return;
    }
  }

  if (!pathname.startsWith("/api/")) {
    sendJson(res, 404, { error: { code: "ENOTFOUND", message: "只处理 /api/*" } });
    return;
  }

  const key = req.method + " " + pathname;
  const handler = routes[key];
  if (!handler) {
    sendJson(res, 404, { error: { code: "ENOTFOUND", message: "没有这个接口" } });
    return;
  }

  const needAuth = pathname !== "/api/login" && pathname !== "/api/healthz";
  const session = sessionOf(req);
  if (needAuth && !session) {
    sendError(res, apiError("EAUTH", "未登录"));
    return;
  }
  if (needAuth && ["POST", "PUT", "DELETE"].includes(req.method) && req.headers["x-xd-request"] !== "1") {
    sendError(res, apiError("EFORBIDDEN", "缺少 X-XD-Request 头"));
    return;
  }

  try {
    await handler(req, res, { query: url.searchParams, session });
  } catch (err) {
    if (!res.headersSent) {
      sendError(res, err);
    } else {
      res.end();
    }
    if (!err || !err.code) console.error("[api] 未处理异常：", err);
  }
});

/* ==========================================================================
 * 8. 静态站
 * ========================================================================== */

const STATIC_MIME = {
  ".html": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".webmanifest": "application/manifest+json; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".ico": "image/x-icon",
  ".txt": "text/plain; charset=utf-8",
  ".md": "text/markdown; charset=utf-8",
  ".woff2": "font/woff2"
};

function serveStatic(req, res) {
  const url = new URL(req.url, "http://localhost");
  let pathname = decodeURIComponent(url.pathname);

  /* 静态站上的同源本机缓存通道（开发用）：/localcache/* → locald */
  if (pathname === "/localcache" || pathname.startsWith("/localcache/")) {
    proxyTo(LOCALCACHE_UPSTREAM, req, res, "/localcache");
    return;
  }

  if (pathname.endsWith("/")) pathname += "index.html";

  const file = path.normalize(path.join(WEB_DIR, pathname));
  if (!file.startsWith(WEB_DIR)) {
    res.writeHead(403); res.end("forbidden");
    return;
  }
  fs.stat(file, (err, stat) => {
    if (err || !stat.isFile()) {
      const hasExt = /\.[a-z0-9]+$/i.test(pathname) && !/\.html?$/i.test(pathname);
      if (hasExt) {
        res.writeHead(404, { "Content-Type": "text/plain; charset=utf-8" });
        res.end("404 Not Found: " + pathname);
        return;
      }
      const fallback = path.join(WEB_DIR, "index.html");
      fs.stat(fallback, (err2, stat2) => {
        if (err2 || !stat2.isFile()) {
          res.writeHead(404, { "Content-Type": "text/plain; charset=utf-8" });
          res.end("404 Not Found");
          return;
        }
        sendFile(req, res, fallback, stat2);
      });
      return;
    }
    sendFile(req, res, file, stat);
  });
}

function sendFile(req, res, file, stat) {
  const ext = path.extname(file).toLowerCase();
  const type = STATIC_MIME[ext] || "application/octet-stream";
  const isHtml = ext === ".html" || ext === ".webmanifest";
  const etag = `"${stat.size}-${Math.floor(stat.mtimeMs)}"`;
  if (req.headers["if-none-match"] === etag) {
    res.writeHead(304, { ETag: etag });
    res.end();
    return;
  }
  res.writeHead(200, {
    "Content-Type": type,
    "Content-Length": stat.size,
    "Cache-Control": isHtml ? "no-cache" : "no-cache",
    ETag: etag
  });
  if (req.method === "HEAD") {
    res.end();
    return;
  }
  fs.createReadStream(file).pipe(res);
}

/* ==========================================================================
 * 9. 启动
 * ========================================================================== */

seed();

server.listen(API_PORT, HOST, () => {
  console.log(`云匣 mock API  → http://${HOST}:${API_PORT}/api  （密码：${PASSWORD}）`);
});

if (WEB_PORT && WEB_PORT !== API_PORT) {
  const webServer = http.createServer((req, res) => {
    if (req.url.startsWith("/api/") || req.url === "/api") {
      if (PROXY) proxyRequest(req, res);
      else forwardToSelf(req, res);
      return;
    }
    serveStatic(req, res);
  });
  /* /api 反代到同一份 mock（或 --proxy 指定的上游） */
  webServer.listen(WEB_PORT, HOST, () => {
    console.log(`静态站         → http://${HOST}:${WEB_PORT}/`);
    console.log(`自检台         → http://${HOST}:${WEB_PORT}/test/selftest.html`);
    if (PROXY) console.log(`/api/* 反代    → ${PROXY}`);
    else console.log(`/api/* 反代    → http://${HOST}:${API_PORT}/api`);
  });
} else {
  console.log(`静态站与 API 同端口：http://${HOST}:${API_PORT}/`);
}

/** 同进程内的 /api 反代：先发到 127.0.0.1:<API_PORT>，保证缓存头与错误语义一致。 */
function forwardToSelf(req, res) {
  const headers = Object.assign({}, req.headers, { host: `${HOST}:${API_PORT}` });
  const upstream = http.request({
    hostname: HOST === "0.0.0.0" ? "127.0.0.1" : HOST,
    port: API_PORT,
    path: req.url,
    method: req.method,
    headers
  }, (pres) => {
    res.writeHead(pres.statusCode || 502, pres.headers);
    pres.pipe(res);
  });
  upstream.on("error", (err) => {
    sendJson(res, 502, { error: { code: "EIO", message: "本机 API 不可达：" + err.message } });
  });
  req.pipe(upstream);
}

let shuttingDown = false;
function shutdown() {
  if (shuttingDown) return;
  shuttingDown = true;
  console.log("\nmock 正在退出…");
  server.close(() => process.exit(0));
  setTimeout(() => process.exit(0), 600).unref();
}
process.on("SIGINT", shutdown);
process.on("SIGTERM", shutdown);
