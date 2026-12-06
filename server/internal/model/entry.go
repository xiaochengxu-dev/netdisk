// Package model 定义对外 JSON 与内部共用的 Entry 结构，以及扩展名 → kind/mime 映射。
//
// kind 决定前端选哪个预览器、ZIP 里用 deflate 还是 store，所以这张表是契约的一部分：
// 新增扩展名只加表项，不要在 handler 里散落判断。
package model

import (
	"path"
	"strings"
	"time"
)

// kind 取值（与 docs/API.md 的 Entry.kind 一致）。
const (
	KindFolder   = "folder"
	KindImage    = "image"
	KindVideo    = "video"
	KindAudio    = "audio"
	KindPDF      = "pdf"
	KindText     = "text"
	KindMarkdown = "markdown"
	KindArchive  = "archive"
	KindOffice   = "office"
	KindOther    = "other"
)

// Entry 是对外暴露的条目结构（docs/API.md「Entry 结构」）。
type Entry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
	Ext   string `json:"ext"`
	Mime  string `json:"mime"`
	Kind  string `json:"kind"`
}

// New 由路径、类型、大小、修改时间构造 Entry。
// 目录 Path 补尾斜杠、size 恒为 0；文件 Ext 取最后一段扩展名（小写、不含点）。
func New(p string, isDir bool, size int64, mod time.Time) Entry {
	p = normalizePath(p, isDir)
	name := ""
	if p != "/" {
		name = path.Base(p)
	}
	if isDir {
		return Entry{
			Name:  name,
			Path:  p,
			IsDir: true,
			Size:  0,
			Mtime: FormatTime(mod),
			Ext:   "",
			Mime:  "inode/directory",
			Kind:  KindFolder,
		}
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	return Entry{
		Name:  name,
		Path:  p,
		IsDir: false,
		Size:  size,
		Mtime: FormatTime(mod),
		Ext:   ext,
		Mime:  MimeOf(ext),
		Kind:  KindOf(ext),
	}
}

// Root 返回根目录的 Entry（用于 stat / 上传 begin 的目标校验）。
func Root() Entry {
	return Entry{Name: "", Path: "/", IsDir: true, Size: 0, Mtime: FormatTime(time.Time{}), Ext: "", Mime: "inode/directory", Kind: KindFolder}
}

// FormatTime 输出 RFC3339、UTC、秒精度（契约要求）。
//
// 零值 = 「不知道修改时间」（典型：S3/COS 的虚拟目录没有 Last-Modified），
// 输出空串而不是 1970-01-01——前端见到空串显示「—」，不会把人骗到 1970 年。
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func normalizePath(p string, isDir bool) string {
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if isDir {
		if p != "/" && !strings.HasSuffix(p, "/") {
			p += "/"
		}
		return p
	}
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		p = "/"
	}
	return p
}

// kindTable 扩展名（小写、不含点）→ kind。
var kindTable = map[string]string{
	// 图片
	"jpg": KindImage, "jpeg": KindImage, "png": KindImage, "gif": KindImage,
	"webp": KindImage, "bmp": KindImage, "ico": KindImage, "svg": KindImage,
	"avif": KindImage, "heic": KindImage, "heif": KindImage, "tif": KindImage,
	"tiff": KindImage,

	// 视频（ts 在网盘场景里按视频分片处理，而不是 TypeScript 源码）
	"mp4": KindVideo, "m4v": KindVideo, "mkv": KindVideo, "webm": KindVideo,
	"mov": KindVideo, "avi": KindVideo, "ts": KindVideo, "flv": KindVideo,
	"wmv": KindVideo, "mpg": KindVideo, "mpeg": KindVideo, "3gp": KindVideo,

	// 音频
	"mp3": KindAudio, "flac": KindAudio, "wav": KindAudio, "aac": KindAudio,
	"ogg": KindAudio, "oga": KindAudio, "m4a": KindAudio, "opus": KindAudio,
	"wma": KindAudio, "ape": KindAudio,

	// 文档
	"pdf": KindPDF,

	// 文本
	"txt": KindText, "log": KindText, "csv": KindText, "tsv": KindText,
	"json": KindText, "xml": KindText, "yaml": KindText, "yml": KindText,
	"toml": KindText, "ini": KindText, "conf": KindText, "cfg": KindText,
	"sh": KindText, "bat": KindText, "ps1": KindText, "sql": KindText,
	"html": KindText, "htm": KindText, "css": KindText, "js": KindText,
	"go": KindText, "py": KindText, "java": KindText, "c": KindText,
	"h": KindText, "cpp": KindText, "hpp": KindText, "rs": KindText,
	"rb": KindText, "php": KindText, "lua": KindText,

	// Markdown
	"md": KindMarkdown, "markdown": KindMarkdown, "mdown": KindMarkdown, "mkd": KindMarkdown,

	// 压缩包
	"zip": KindArchive, "7z": KindArchive, "rar": KindArchive, "tar": KindArchive,
	"gz": KindArchive, "tgz": KindArchive, "bz2": KindArchive, "xz": KindArchive,
	"zst": KindArchive, "iso": KindArchive, "dmg": KindArchive,

	// Office
	"doc": KindOffice, "docx": KindOffice, "xls": KindOffice, "xlsx": KindOffice,
	"ppt": KindOffice, "pptx": KindOffice, "odt": KindOffice, "ods": KindOffice,
	"odp": KindOffice, "wps": KindOffice, "et": KindOffice, "dps": KindOffice,
	"rtf": KindOffice,
}

// mimeTable 扩展名 → MIME。未收录的统一 application/octet-stream。
var mimeTable = map[string]string{
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif",
	"webp": "image/webp", "bmp": "image/bmp", "ico": "image/x-icon",
	"svg": "image/svg+xml", "avif": "image/avif", "heic": "image/heic",
	"heif": "image/heif", "tif": "image/tiff", "tiff": "image/tiff",

	"mp4": "video/mp4", "m4v": "video/x-m4v", "mkv": "video/x-matroska",
	"webm": "video/webm", "mov": "video/quicktime", "avi": "video/x-msvideo",
	"ts": "video/mp2t", "flv": "video/x-flv", "wmv": "video/x-ms-wmv",
	"mpg": "video/mpeg", "mpeg": "video/mpeg", "3gp": "video/3gpp",

	"mp3": "audio/mpeg", "flac": "audio/flac", "wav": "audio/wav",
	"aac": "audio/aac", "ogg": "audio/ogg", "oga": "audio/ogg",
	"m4a": "audio/mp4", "opus": "audio/opus", "wma": "audio/x-ms-wma",
	"ape": "audio/x-ape",

	"pdf": "application/pdf",

	"txt": "text/plain; charset=utf-8", "log": "text/plain; charset=utf-8",
	"csv": "text/csv; charset=utf-8", "tsv": "text/tab-separated-values; charset=utf-8",
	"json": "application/json; charset=utf-8", "xml": "application/xml; charset=utf-8",
	"yaml": "text/yaml; charset=utf-8", "yml": "text/yaml; charset=utf-8",
	"toml": "text/plain; charset=utf-8", "ini": "text/plain; charset=utf-8",
	"conf": "text/plain; charset=utf-8", "cfg": "text/plain; charset=utf-8",
	"sh": "text/x-shellscript; charset=utf-8", "bat": "text/plain; charset=utf-8",
	"ps1": "text/plain; charset=utf-8", "sql": "text/plain; charset=utf-8",
	"html": "text/html; charset=utf-8", "htm": "text/html; charset=utf-8",
	"css": "text/css; charset=utf-8", "js": "text/javascript; charset=utf-8",
	"go": "text/plain; charset=utf-8", "py": "text/plain; charset=utf-8",
	"java": "text/plain; charset=utf-8", "c": "text/plain; charset=utf-8",
	"h": "text/plain; charset=utf-8", "cpp": "text/plain; charset=utf-8",
	"hpp": "text/plain; charset=utf-8", "rs": "text/plain; charset=utf-8",
	"rb": "text/plain; charset=utf-8", "php": "text/plain; charset=utf-8",
	"lua": "text/plain; charset=utf-8",

	"md": "text/markdown; charset=utf-8", "markdown": "text/markdown; charset=utf-8",
	"mdown": "text/markdown; charset=utf-8", "mkd": "text/markdown; charset=utf-8",

	"zip": "application/zip", "7z": "application/x-7z-compressed",
	"rar": "application/vnd.rar", "tar": "application/x-tar",
	"gz": "application/gzip", "tgz": "application/gzip",
	"bz2": "application/x-bzip2", "xz": "application/x-xz",
	"zst": "application/zstd", "iso": "application/x-iso9660-image",
	"dmg": "application/x-apple-diskimage",

	"doc": "application/msword",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xls": "application/vnd.ms-excel",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"ppt": "application/vnd.ms-powerpoint",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"odt": "application/vnd.oasis.opendocument.text",
	"ods": "application/vnd.oasis.opendocument.spreadsheet",
	"odp": "application/vnd.oasis.opendocument.presentation",
	"wps": "application/vnd.ms-works", "et": "application/vnd.ms-excel",
	"dps": "application/vnd.ms-powerpoint", "rtf": "application/rtf",
}

// KindOf 返回扩展名对应的 kind，未收录为 other。
func KindOf(ext string) string {
	if k, ok := kindTable[strings.ToLower(strings.TrimPrefix(ext, "."))]; ok {
		return k
	}
	return KindOther
}

// MimeOf 返回扩展名对应的 MIME，未收录为 application/octet-stream。
func MimeOf(ext string) string {
	if m, ok := mimeTable[strings.ToLower(strings.TrimPrefix(ext, "."))]; ok {
		return m
	}
	return "application/octet-stream"
}

// IsTextualKind 判断 kind 是否按文本处理（/api/text 与 ZIP deflate 共用）。
func IsTextualKind(kind string) bool {
	return kind == KindText || kind == KindMarkdown || kind == KindOther
}

// ZipStoreKind 判断 ZIP 打包时是否直接 store（已压缩的媒体/文档）。
func ZipStoreKind(kind string) bool {
	switch kind {
	case KindImage, KindVideo, KindAudio, KindPDF:
		return true
	}
	return false
}
