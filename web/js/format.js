/* 文案格式化：字节单位、相对时间、扩展名 → 类型名、速度、条目数。
 * 纯函数，自检台可直接调用。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  var UNITS = ["B", "KB", "MB", "GB", "TB", "PB"];

  /** 1024 进制，保留一位有效小数：0 B / 999 B / 1.0 KB / 12.4 MB / 3.0 GB。 */
  function size(bytes) {
    var n = Number(bytes);
    if (!isFinite(n) || n <= 0) return "0 B";
    var unit = 0;
    while (n >= 1024 && unit < UNITS.length - 1) {
      n /= 1024;
      unit += 1;
    }
    if (unit === 0) return Math.round(n) + " B";
    var text = n >= 100 ? String(Math.round(n)) : n.toFixed(1);
    if (text.indexOf(".0") === text.length - 2) text = text.slice(0, -2);
    return text + " " + UNITS[unit];
  }

  /** 属性面板用：1,234,567 字节（1.2 MB）。 */
  function sizeDetail(bytes) {
    var n = Number(bytes) || 0;
    return addThousands(n) + " 字节（" + size(n) + "）";
  }

  function addThousands(n) {
    return String(Math.round(n)).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  function speed(bytesPerSec) {
    var n = Number(bytesPerSec) || 0;
    if (n <= 0) return "0 B/s";
    return size(n) + "/s";
  }

  function duration(seconds) {
    var s = Math.max(0, Math.round(Number(seconds) || 0));
    if (s < 60) return s + " 秒";
    if (s < 3600) return Math.floor(s / 60) + " 分 " + (s % 60) + " 秒";
    return Math.floor(s / 3600) + " 时 " + Math.floor((s % 3600) / 60) + " 分";
  }

  function pad2(n) {
    return (n < 10 ? "0" : "") + n;
  }

  function parseDate(iso) {
    if (iso instanceof Date) return iso;
    if (typeof iso === "number") return new Date(iso);
    var text = String(iso || "");
    if (!text) return null;
    var d = new Date(text);
    if (isNaN(d.getTime())) d = new Date(text.replace(" ", "T"));
    return isNaN(d.getTime()) ? null : d;
  }

  function dateTime(iso) {
    var d = parseDate(iso);
    // 零值（1970-01-01T00:00:00Z）= 服务端不知道修改时间（典型：S3/COS 虚拟目录），
    // 显示「—」而不是把人骗到 1970 年。旧版插件还会返回这个占位值，这里兜住。
    if (!d || d.getTime() === 0) return "—";
    return d.getFullYear() + "-" + pad2(d.getMonth() + 1) + "-" + pad2(d.getDate()) +
      " " + pad2(d.getHours()) + ":" + pad2(d.getMinutes());
  }

  function clock(d) {
    return pad2(d.getHours()) + ":" + pad2(d.getMinutes());
  }

  function dayKey(d) {
    return d.getFullYear() + "-" + pad2(d.getMonth() + 1) + "-" + pad2(d.getDate());
  }

  /** 相对时间：刚刚 / 5 分钟前 / 3 小时前 / 昨天 14:05 / 3 天前 / 2025-01-08。 */
  function relative(iso, now) {
    var d = parseDate(iso);
    if (!d || d.getTime() === 0) return "—";
    var ref = now ? new Date(now) : new Date();
    var diff = ref.getTime() - d.getTime();
    if (diff < 0) diff = 0;
    var min = Math.floor(diff / 60000);
    if (min < 1) return "刚刚";
    if (min < 60) return min + " 分钟前";
    var hours = Math.floor(min / 60);
    if (hours < 24 && dayKey(d) === dayKey(ref)) return hours + " 小时前";
    var yesterday = new Date(ref.getTime() - 86400000);
    if (dayKey(d) === dayKey(yesterday)) return "昨天 " + clock(d);
    var days = Math.floor(hours / 24);
    if (days < 7) return days + " 天前";
    return d.getFullYear() + "-" + pad2(d.getMonth() + 1) + "-" + pad2(d.getDate());
  }

  var EXT_TYPES = {
    txt: "文本文档", md: "Markdown 文档", markdown: "Markdown 文档", log: "日志文件",
    json: "JSON 文件", xml: "XML 文件", csv: "CSV 表格", tsv: "TSV 表格",
    js: "JavaScript 脚本", mjs: "JavaScript 脚本", ts: "TypeScript 脚本", jsx: "React 组件",
    tsx: "React 组件", css: "样式表", scss: "样式表", less: "样式表",
    html: "HTML 网页", htm: "HTML 网页", yml: "YAML 文件", yaml: "YAML 文件",
    ini: "配置文件", conf: "配置文件", toml: "配置文件", env: "配置文件", sh: "Shell 脚本",
    ps1: "PowerShell 脚本", bat: "批处理文件", cmd: "批处理文件", py: "Python 脚本",
    go: "Go 源码", rs: "Rust 源码", java: "Java 源码", c: "C 源码", h: "C 头文件",
    cpp: "C++ 源码", hpp: "C++ 头文件", sql: "SQL 脚本", vue: "Vue 组件",
    png: "PNG 图片", jpg: "JPEG 图片", jpeg: "JPEG 图片", gif: "GIF 图片", webp: "WebP 图片",
    bmp: "BMP 图片", svg: "SVG 矢量图", ico: "图标文件", avif: "AVIF 图片", heic: "HEIC 图片",
    mp4: "MP4 视频", webm: "WebM 视频", mov: "QuickTime 视频", mkv: "Matroska 视频",
    avi: "AVI 视频", m4v: "MP4 视频",
    mp3: "MP3 音频", wav: "WAV 音频", flac: "FLAC 无损音频", aac: "AAC 音频",
    ogg: "OGG 音频", opus: "Opus 音频", m4a: "M4A 音频",
    pdf: "PDF 文档", doc: "Word 文档", docx: "Word 文档", xls: "Excel 表格",
    xlsx: "Excel 表格", ppt: "PowerPoint 演示", pptx: "PowerPoint 演示",
    zip: "ZIP 压缩包", rar: "RAR 压缩包", "7z": "7z 压缩包", tar: "tar 归档",
    gz: "gzip 压缩包", bz2: "bzip2 压缩包", xz: "xz 压缩包", iso: "光盘镜像",
    exe: "可执行文件", msi: "安装程序", apk: "Android 安装包", dmg: "macOS 镜像",
    ttf: "字体文件", otf: "字体文件", woff: "Web 字体", woff2: "Web 字体"
  };

  var KIND_LABELS = {
    folder: "文件夹",
    image: "图片",
    video: "视频",
    audio: "音频",
    pdf: "PDF 文档",
    text: "文本文件",
    markdown: "Markdown 文档",
    archive: "压缩包",
    office: "Office 文档",
    other: "文件"
  };

  /** 类型列文案：优先扩展名映射，再退回 kind 名。 */
  function typeName(entry) {
    if (!entry) return "—";
    if (entry.isDir || entry.kind === "folder") return "文件夹";
    var e = String(entry.ext || XD.util.ext(entry.name || "")).toLowerCase();
    if (e && EXT_TYPES[e]) return EXT_TYPES[e];
    var kind = KIND_LABELS[entry.kind];
    if (kind) return kind;
    return e ? e.toUpperCase() + " 文件" : "文件";
  }

  function kindLabel(kind) {
    return KIND_LABELS[kind] || "文件";
  }

  function kindOf(entry) {
    if (!entry) return "other";
    if (entry.isDir || entry.kind === "folder") return "folder";
    return entry.kind || "other";
  }

  function count(n) {
    return addThousands(Number(n) || 0) + " 项";
  }

  /** 中间省略：很长的文件名在窄列里保持首尾可辨。 */
  function ellipsis(text, max) {
    var s = String(text == null ? "" : text);
    var limit = max || 48;
    if (s.length <= limit) return s;
    var head = Math.ceil((limit - 1) / 2);
    var tail = Math.floor((limit - 1) / 2);
    return s.slice(0, head) + "…" + s.slice(s.length - tail);
  }

  function progress(loaded, total) {
    var l = Number(loaded) || 0;
    var t = Number(total) || 0;
    if (t <= 0) return 0;
    return XD.util.clamp(Math.floor((l / t) * 100), 0, 100);
  }

  XD.format = {
    size: size,
    sizeDetail: sizeDetail,
    speed: speed,
    duration: duration,
    dateTime: dateTime,
    relative: relative,
    typeName: typeName,
    kindLabel: kindLabel,
    kindOf: kindOf,
    count: count,
    ellipsis: ellipsis,
    progress: progress,
    addThousands: addThousands
  };
})(window);
