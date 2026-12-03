#!/usr/bin/env node
/* 前端门禁（node，零依赖）。
 *
 * 在仓库根执行：node tools/check-web.js
 * 所有路径都基于 __dirname/.. 解析，不假设 cwd 是 web/。
 *
 * 检查项：
 *   1. web/js/*.js 与 web/sw.js 逐个 `node --check`（语法）
 *   2. 所有 JSON 可解析（manifest / locales / VENDOR.json）
 *   3. HTML 里 <script src> / <link href> 指向的本地文件存在
 *   4. 不允许 http(s):// 外链资源（<a> 文本与注释除外）
 *   5. web/css/app.css 不出现硬编码色值（#rrggbb / #rrggbbaa / rgb( / rgba(）
 *   6. manifest 声明的图标存在，且 PNG 实际尺寸与声明一致
 *   7. sw.js 的 VERSION 行格式（发布流水线下发要 sed 替换，必须顶格）
 *   8. index.html 有 <meta name="build-id">
 *   9. web/js/*.js 都被 index.html 引用（避免漏加载）
 *  10. web/js 里没有 console.log 噪声（warn / error 允许）
 *
 * 失败时打印「文件:行 原因」并以非 0 退出。
 */
"use strict";

const fs = require("fs");
const path = require("path");
const { spawnSync } = require("child_process");

const ROOT = path.resolve(__dirname, "..");
const WEB = path.join(ROOT, "web");

const failures = [];
const passes = [];

function rel(file) {
  return path.relative(ROOT, file).split(path.sep).join("/");
}

function fail(file, line, reason) {
  failures.push({ file: file ? rel(file) : "", line: line || 0, reason });
}

function pass(name) {
  passes.push(name);
}

function walk(dir, out) {
  const list = fs.existsSync(dir) ? fs.readdirSync(dir, { withFileTypes: true }) : [];
  for (const entry of list) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) walk(full, out);
    else out.push(full);
  }
  return out;
}

function lineOf(text, index) {
  return text.slice(0, index).split("\n").length;
}

function exists(file) {
  return fs.existsSync(file) && fs.statSync(file).isFile();
}

/* ------------------------------------------------------------------ 1. 语法 */

function checkJsSyntax() {
  const files = walk(WEB, []).filter((file) => {
    const r = rel(file);
    return /^web\/js\/.*\.js$/.test(r) || r === "web/sw.js";
  });
  if (!files.length) {
    fail(null, 0, "web/js 下没有找到任何 .js");
    return;
  }
  const nodeBin = process.execPath;
  for (const file of files) {
    const res = spawnSync(nodeBin, ["--check", file], { encoding: "utf8" });
    if (res.status !== 0) {
      const output = (res.stderr || res.stdout || "").trim();
      const m = /:(\d+)\s*\n/.exec(output);
      fail(file, m ? Number(m[1]) : 0, "语法检查未通过：" + output.split("\n").slice(0, 3).join(" "));
    } else {
      pass("node --check " + rel(file));
    }
  }
}

/* ------------------------------------------------------------------ 2. JSON */

function checkJson() {
  const files = walk(WEB, []).filter((file) => /\.(json|webmanifest)$/.test(file));
  for (const file of files) {
    let text;
    try {
      text = fs.readFileSync(file, "utf8");
    } catch (err) {
      fail(file, 0, "读不出来：" + err.message);
      continue;
    }
    try {
      JSON.parse(text);
      pass("JSON " + rel(file));
    } catch (err) {
      const m = /position (\d+)/.exec(err.message);
      const line = m ? lineOf(text, Number(m[1])) : 0;
      fail(file, line, "JSON 不合法：" + err.message);
    }
  }
}

/* ------------------------------------------------------------------ 3. HTML 本地资源 */

const RES_ATTR = /<(script|link|img|source)\b[^>]*?\b(src|href)\s*=\s*"([^"]*)"/gi;

function isLocalRef(ref) {
  if (!ref) return false;
  if (/^(https?:)?\/\//i.test(ref)) return false;
  if (/^(data:|blob:|mailto:|javascript:|#|\?)/i.test(ref)) return false;
  return true;
}

function checkHtmlRefs() {
  const files = walk(WEB, []).filter((file) => file.endsWith(".html"));
  for (const file of files) {
    const text = fs.readFileSync(file, "utf8");
    let m;
    RES_ATTR.lastIndex = 0;
    while ((m = RES_ATTR.exec(text))) {
      const ref = m[3];
      if (!isLocalRef(ref)) continue;
      const clean = ref.split("#")[0].split("?")[0];
      if (!clean) continue;
      const target = path.resolve(path.dirname(file), clean);
      if (!exists(target)) {
        fail(file, lineOf(text, m.index), "引用的本地资源不存在：" + clean);
      } else {
        pass("引用存在 " + rel(target));
      }
    }
  }
}

/* ------------------------------------------------------------------ 3b. 登录提示位置 */

// enable / blocked 模式会整体隐藏 #loginForm（只留按钮/提示）。
// 提示若放在表单里会跟着一起消失——2026-12-03 线上真的空白过一次。
function checkLoginNotice() {
  const file = path.join(WEB, "index.html");
  if (!fs.existsSync(file)) return;
  const text = fs.readFileSync(file, "utf8");
  const formAt = text.indexOf('id="loginForm"');
  const errAt = text.indexOf('id="loginError"');
  if (formAt < 0 || errAt < 0) {
    fail(file, 0, "找不到 #loginForm / #loginError（登录页结构变了？）");
    return;
  }
  if (errAt > formAt) {
    fail(
      file,
      lineOf(text, errAt),
      "loginError 不能放在 #loginForm 里：enable/blocked 模式会隐藏整个表单，提示会跟着消失"
    );
  } else {
    pass("登录提示在表单之外（enable/blocked 模式仍可见）");
  }
}

/* ------------------------------------------------------------------ 4. 外链 */

const SCAN_EXT = /\.(html|css|js|mjs|webmanifest)$/;
const HTML_COMMENT = /<!--[\s\S]*?-->/g;
const ANCHOR = /<a\b[^>]*>[\s\S]*?<\/a>/gi;
const BLOCK_COMMENT = /\/\*[\s\S]*?\*\//g;
const LINE_COMMENT = /(^|[^:"'\\])\/\/[^\n]*/g;

function scanExternal(file, raw) {
  let text = raw;
  if (/\.html$/.test(file)) {
    text = text.replace(HTML_COMMENT, "").replace(ANCHOR, "");
  } else {
    text = text.replace(BLOCK_COMMENT, "").replace(LINE_COMMENT, "$1");
  }
  const re = /https?:\/\//g;
  let m;
  while ((m = re.exec(text))) {
    fail(file, lineOf(text, m.index), "不允许外链资源（http/https），XUI 与图标必须本地化");
  }
}

function checkExternal() {
  const files = walk(WEB, []).filter((file) => {
    const r = rel(file);
    if (r.indexOf("web/vendor/") === 0) return false;   // 上游设计系统原样复制，由它自己的门禁管
    return SCAN_EXT.test(file);
  });
  for (const file of files) {
    scanExternal(file, fs.readFileSync(file, "utf8"));
  }
  pass("外链扫描 " + files.length + " 个文件");
}

/* ------------------------------------------------------------------ 5. 硬编码色值 */

function checkCssColors() {
  const file = path.join(WEB, "css", "app.css");
  if (!exists(file)) {
    fail(file, 0, "缺少 web/css/app.css");
    return;
  }
  const lines = fs.readFileSync(file, "utf8").split("\n");
  const patterns = [
    { re: /#[0-9a-fA-F]{6}(?![0-9a-fA-F])/g, label: "#rrggbb 硬编码色值" },
    { re: /#[0-9a-fA-F]{8}(?![0-9a-fA-F])/g, label: "#rrggbbaa 硬编码色值" },
    { re: /\brgba?\s*\(/g, label: "rgb()/rgba() 硬编码色值" }
  ];
  for (let i = 0; i < lines.length; i += 1) {
    for (const p of patterns) {
      if (p.re.test(lines[i])) {
        fail(file, i + 1, p.label + "：" + lines[i].trim());
      }
      p.re.lastIndex = 0;
    }
  }
  pass("app.css 色值纪律");
}

/* ------------------------------------------------------------------ 6. manifest / 图标 */

function pngSize(buffer) {
  if (buffer.length < 24) return null;
  if (buffer.readUInt32BE(0) !== 0x89504e47) return null;
  return { width: buffer.readUInt32BE(16), height: buffer.readUInt32BE(20) };
}

function checkManifest() {
  const file = path.join(WEB, "manifest.webmanifest");
  if (!exists(file)) {
    fail(file, 0, "缺少 manifest.webmanifest");
    return;
  }
  let manifest;
  try {
    manifest = JSON.parse(fs.readFileSync(file, "utf8"));
  } catch (err) {
    fail(file, 0, "manifest 不是合法 JSON");
    return;
  }
  const required = ["name", "short_name", "start_url", "scope", "display", "icons", "x_shell"];
  for (const key of required) {
    if (manifest[key] == null) fail(file, 0, "manifest 缺少字段 " + key);
  }
  if (!manifest.x_shell || !Array.isArray(manifest.x_shell.permissions)) {
    fail(file, 0, "manifest.x_shell.permissions 必须是数组");
  } else {
    // 只声明真正用到的权限：多声明一项，用户安装时就要多批一项（信任成本）。
    // 网盘不用系统通知，因此不含 notify；将来要用再加，并同步这里的白名单。
    const required = ["net.download", "fs.dir.request"];
    for (const perm of required) {
      if (manifest.x_shell.permissions.indexOf(perm) < 0) {
        fail(file, 0, "manifest.x_shell.permissions 缺少 " + perm);
      }
    }
    const allowed = required.concat(["notify", "svc.local", "fs.dir.external"]);
    for (const perm of manifest.x_shell.permissions) {
      if (allowed.indexOf(perm) < 0) {
        fail(file, 0, "manifest.x_shell.permissions 出现未预期权限 " + perm);
      }
    }
  }
  if (!Array.isArray(manifest.icons) || !manifest.icons.length) {
    fail(file, 0, "manifest.icons 为空");
    return;
  }
  for (const icon of manifest.icons) {
    const target = path.resolve(WEB, icon.src);
    if (!exists(target)) {
      fail(file, 0, "manifest 图标不存在：" + icon.src);
      continue;
    }
    const size = pngSize(fs.readFileSync(target));
    const declared = String(icon.sizes || "").split("x").map(Number);
    if (!size) {
      fail(file, 0, "manifest 图标不是 PNG：" + icon.src);
      continue;
    }
    if (declared[0] && (size.width !== declared[0] || size.height !== declared[1])) {
      fail(file, 0, "图标尺寸与 manifest 声明不一致：" + icon.src + " 实际 " +
        size.width + "x" + size.height + "，声明 " + icon.sizes);
    } else {
      pass("图标 " + icon.src + " " + size.width + "x" + size.height);
    }
  }
  if (!manifest.icons.some((i) => String(i.purpose || "").indexOf("maskable") >= 0)) {
    fail(file, 0, "缺少 maskable 图标（purpose: maskable）");
  }
}

/* ------------------------------------------------------------------ 7/8. SW + build-id */

function checkServiceWorker() {
  const file = path.join(WEB, "sw.js");
  if (!exists(file)) {
    fail(file, 0, "缺少 web/sw.js");
    return;
  }
  const lines = fs.readFileSync(file, "utf8").split("\n");
  const idx = lines.findIndex((line) => /^const VERSION = "[^"]*";/.test(line));
  if (idx < 0) {
    fail(file, 1, 'sw.js 必须有顶格、独立一行的 const VERSION = "dev";（发布流水线按行替换）');
  } else {
    pass("sw.js VERSION 行（第 " + (idx + 1) + " 行）");
  }
  if (!/xdrive-\$\{VERSION\}|"xdrive-" \+ VERSION|`xdrive-\$\{VERSION\}`/.test(
    fs.readFileSync(file, "utf8")
  )) {
    fail(file, 0, "sw.js 的缓存名必须由 VERSION 派生（xdrive-<VERSION>）");
  }
}

function checkBuildId() {
  const file = path.join(WEB, "index.html");
  if (!exists(file)) {
    fail(file, 0, "缺少 web/index.html");
    return;
  }
  const text = fs.readFileSync(file, "utf8");
  if (!/<meta\s+name="build-id"\s+content="[^"]*"/.test(text)) {
    fail(file, 0, 'index.html 的 <head> 里缺少 <meta name="build-id" content="dev">');
  } else {
    pass("index.html build-id 占位");
  }
}

/* ------------------------------------------------------------------ 9/10. 脚本清单 / console.log */

function checkScriptInventory() {
  const file = path.join(WEB, "index.html");
  if (!exists(file)) return;
  const html = fs.readFileSync(file, "utf8");
  const scripts = new Set();
  const re = /<script\b[^>]*\bsrc\s*=\s*"([^"]+)"/gi;
  let m;
  while ((m = re.exec(html))) scripts.add(m[1].replace(/^\.\//, ""));
  const jsFiles = walk(path.join(WEB, "js"), []).filter((f) => f.endsWith(".js"));
  for (const jsFile of jsFiles) {
    const ref = "js/" + path.basename(jsFile);
    if (!scripts.has(ref)) fail(jsFile, 0, "没有被 index.html 引用（加载顺序里漏了？）");
  }
  pass("index.html 脚本清单（" + jsFiles.length + " 个业务脚本）");
}

function checkConsoleNoise() {
  const files = walk(path.join(WEB, "js"), []).filter((f) => f.endsWith(".js"));
  for (const file of files) {
    const text = fs.readFileSync(file, "utf8");
    const lines = text.split("\n");
    for (let i = 0; i < lines.length; i += 1) {
      if (/console\.log\s*\(/.test(lines[i])) {
        fail(file, i + 1, "不要留 console.log 噪声（warn / error 允许）");
      }
    }
  }
  pass("console.log 噪声检查");
}

/* ------------------------------------------------------------------ run */

function main() {
  if (!fs.existsSync(WEB)) {
    fail(null, 0, "找不到 web/ 目录（应在仓库根执行）");
  } else {
    checkJsSyntax();
    checkJson();
    checkHtmlRefs();
    checkLoginNotice();
    checkExternal();
    checkCssColors();
    checkManifest();
    checkServiceWorker();
    checkBuildId();
    checkScriptInventory();
    checkConsoleNoise();
  }

  if (failures.length) {
    console.error("✗ check-web 失败：" + failures.length + " 个问题\n");
    for (const f of failures) {
      const where = f.file ? f.file + (f.line ? ":" + f.line : "") : "(仓库)";
      console.error("  " + where + "  " + f.reason);
    }
    console.error("\n通过 " + passes.length + " 项，失败 " + failures.length + " 项");
    process.exit(1);
  }

  console.log("✓ check-web 通过（" + passes.length + " 项）");
  console.log("  · 语法：web/js/*.js + web/sw.js 全部 node --check 通过");
  console.log("  · JSON / HTML 引用 / 外链 / app.css 色值 / manifest 图标 / sw VERSION / build-id / 脚本清单");
}

main();
