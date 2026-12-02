// Package pathutil 负责网盘路径的规范化与安全校验，以及 RFC 5987 的
// Content-Disposition 生成。
//
// 三条红线（AGENTS.md §0.3）：
//  1. 出入参路径必须 Clean；
//  2. 不许 `..` 逃出根；
//  3. ZIP 条目名与 Content-Disposition 都要防注入。
//
// 显式拒绝 Windows 非法字符与保留名：服务端可能跑在 Linux（mf01），但客户端
// 几乎都是 Windows，落一个 `a:b.txt` 或 `CON` 之后回传就会失败。宁可早失败。
package pathutil

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

const (
	// MaxPathBytes 单条路径的字节上限（契约：超过 1024 字节拒绝）。
	MaxPathBytes = 1024
	// MaxNameBytes 单个文件/目录名的字节上限（契约：rename 的 name ≤ 255）。
	MaxNameBytes = 255
)

var (
	// ErrEscape 表示路径上溯越过根目录（HTTP 403）。
	ErrEscape = errors.New("路径逃逸出根目录")
	// ErrInvalid 表示路径/名字非法（HTTP 400）。
	ErrInvalid = errors.New("路径非法")
)

// illegalChars 是 Windows 文件名非法字符；也挡住 NTFS 数据流（冒号）。
const illegalChars = `<>:"|?*`

// reservedNames 是 Windows 保留设备名（不含扩展名比较，`CON.txt` 同样保留）。
var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CLOCK$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// Clean 把任意入参规整为绝对、无尾斜杠（除根以外）的路径。
//
// 规则：
//   - 空串 → "/"；
//   - 必须以 "/" 开头（契约里路径一律绝对）；
//   - 拒绝 NUL、控制字符、反斜杠、超长；
//   - 拒绝 `..` 上溯越过根（不是把 `/a/../../etc` 折成 `/etc`，而是直接 403）；
//   - 逐段做名字校验（Windows 非法字符、保留名、尾点/尾空格）。
func Clean(p string) (string, error) {
	if p == "" {
		return "/", nil
	}
	if len(p) > MaxPathBytes {
		return "", fmt.Errorf("%w: 路径超过 %d 字节", ErrInvalid, MaxPathBytes)
	}
	if p[0] != '/' {
		return "", fmt.Errorf("%w: 路径必须以 / 开头", ErrInvalid)
	}
	for i := 0; i < len(p); i++ {
		b := p[i]
		if b == 0 {
			return "", fmt.Errorf("%w: 路径含 NUL 字节", ErrInvalid)
		}
		if b < 0x20 || b == 0x7f {
			return "", fmt.Errorf("%w: 路径含控制字符", ErrInvalid)
		}
		if b == '\\' {
			return "", fmt.Errorf("%w: 路径不能含反斜杠", ErrInvalid)
		}
	}
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for _, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(out) == 0 {
				return "", fmt.Errorf("%w: 不能上溯到根之上", ErrEscape)
			}
			out = out[:len(out)-1]
			continue
		}
		if err := validateSegment(seg); err != nil {
			return "", err
		}
		out = append(out, seg)
	}
	if len(out) == 0 {
		return "/", nil
	}
	return "/" + strings.Join(out, "/"), nil
}

// CleanDir 在 Clean 之上补尾斜杠（根仍是 "/"）。
func CleanDir(p string) (string, error) {
	clean, err := Clean(p)
	if err != nil {
		return "", err
	}
	return EnsureDir(clean), nil
}

// EnsureDir 给目录路径补尾斜杠。
func EnsureDir(p string) string {
	if p == "" {
		return "/"
	}
	if p == "/" {
		return "/"
	}
	if strings.HasSuffix(p, "/") {
		return p
	}
	return p + "/"
}

// IsDirPath 判断入参是否以尾斜杠表示目录。
func IsDirPath(p string) bool {
	return strings.HasSuffix(p, "/")
}

// Dir 返回父目录（带尾斜杠；根的父目录仍是 "/"）。
func Dir(p string) string {
	if p == "" || p == "/" {
		return "/"
	}
	d := path.Dir(strings.TrimSuffix(p, "/"))
	if d == "." {
		return "/"
	}
	return EnsureDir(d)
}

// Base 返回最后一段名字（根返回空串）。
func Base(p string) string {
	trimmed := strings.TrimSuffix(p, "/")
	if trimmed == "" {
		return ""
	}
	if trimmed == "/" {
		return ""
	}
	return path.Base(trimmed)
}

// Join 把名字拼到目录后面，返回不带尾斜杠的路径。
// 目录必须是干净的绝对路径；名字按 ValidateName 校验。
func Join(dir, name string) (string, error) {
	cd, err := CleanDir(dir)
	if err != nil {
		return "", err
	}
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if cd == "/" {
		return "/" + name, nil
	}
	return cd + name, nil
}

// ValidateName 校验单个文件/目录名（不含分隔符）。
func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: 名字不能为空", ErrInvalid)
	}
	if len(name) > MaxNameBytes {
		return fmt.Errorf("%w: 名字超过 %d 字节", ErrInvalid, MaxNameBytes)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("%w: 名字不能是 . 或 ..", ErrInvalid)
	}
	if strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("%w: 名字不能含 / 或 \\", ErrInvalid)
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return fmt.Errorf("%w: 名字含控制字符", ErrInvalid)
		}
	}
	if strings.ContainsAny(name, illegalChars) {
		return fmt.Errorf("%w: 名字不能含 <>:\"|?*", ErrInvalid)
	}
	if strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") {
		return fmt.Errorf("%w: 名字不能以空格或点结尾", ErrInvalid)
	}
	stem := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		stem = name[:i]
	}
	if reservedNames[strings.ToUpper(stem)] {
		return fmt.Errorf("%w: %s 是 Windows 保留设备名", ErrInvalid, name)
	}
	return nil
}

// validateSegment 校验路径中的一段；与 ValidateName 同规，但额外允许
// `_trash`/`.trash` 这类内部目录（它们只是普通名字，不会被误判）。
func validateSegment(seg string) error {
	return ValidateName(seg)
}

// ContentDisposition 生成附件下载头。
//
// 纯 ASCII 名字用 quoted-string；含非 ASCII 时额外带 filename*（RFC 5987），
// 同时保留一个 ASCII 兜底名字给老客户端。
func ContentDisposition(name string) string {
	name = sanitizeName(name)
	if name == "" {
		name = "download"
	}
	if isASCII(name) {
		return `attachment; filename="` + escapeQuoted(name) + `"`
	}
	fallback := asciiFallback(name)
	return `attachment; filename="` + escapeQuoted(fallback) + `"; filename*=UTF-8''` + percentEncode(name)
}

func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if len(name) > MaxNameBytes {
		name = name[:MaxNameBytes]
	}
	return name
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// escapeQuoted 处理 quoted-string 里必须转义的字符（\ 与 "）。
func escapeQuoted(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func asciiFallback(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			b.WriteByte('_')
			continue
		}
		b.WriteByte(c)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "download"
	}
	return out
}

// percentEncode 按 RFC 5987 的 attr-char 规则编码（空格编成 %20）。
func percentEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if attrChar(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

func attrChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
