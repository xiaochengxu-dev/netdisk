package pathutil

import (
	"errors"
	"strings"
	"testing"
)

// TestClean 覆盖路径规范化的正常与攻击性输入。
func TestClean(t *testing.T) {
	ok := map[string]string{
		"":              "/",
		"/":             "/",
		"/a":            "/a",
		"/a/":           "/a",
		"/a/./b//c/":    "/a/b/c",
		"/a/b/../c":     "/a/c",
		"/中文/文件.txt":    "/中文/文件.txt",
		"/a/con-s ole.4": "/a/con-s ole.4",
	}
	for in, want := range ok {
		got, err := Clean(in)
		if err != nil {
			t.Fatalf("Clean(%q) 报错: %v", in, err)
		}
		if got != want {
			t.Fatalf("Clean(%q)=%q want=%q", in, got, want)
		}
	}

	// `..` 逃逸：必须拒绝，而不是悄悄折成 /etc
	if _, err := Clean("/a/../../etc"); !errors.Is(err, ErrEscape) {
		t.Fatalf("/a/../../etc 应 ErrEscape，得到 %v", err)
	}
	if _, err := Clean("/../etc"); !errors.Is(err, ErrEscape) {
		t.Fatalf("/../etc 应 ErrEscape，得到 %v", err)
	}
	// NUL 与控制字符
	if _, err := Clean("/a/" + string(rune(0))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("NUL 应 ErrInvalid，得到 %v", err)
	}
	if _, err := Clean("/a/" + string(rune(1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("控制字符应 ErrInvalid，得到 %v", err)
	}
	// 超过 1024 字节
	long := "/" + strings.Repeat("x", MaxPathBytes)
	if _, err := Clean(long); !errors.Is(err, ErrInvalid) {
		t.Fatalf("超长路径应 ErrInvalid，得到 %v", err)
	}
	// 反斜杠（Windows 分隔符注入）
	if _, err := Clean(`/a\b`); !errors.Is(err, ErrInvalid) {
		t.Fatalf("反斜杠应 ErrInvalid，得到 %v", err)
	}
	// 非绝对路径
	if _, err := Clean("relative/file"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("相对路径应 ErrInvalid，得到 %v", err)
	}
	// Windows 非法字符
	for _, bad := range []string{"/a/b:c", "/a/b<c", "/a/b>c", "/a/b|c", "/a/b?c", "/a/b*c", "/a/b\"c"} {
		if _, err := Clean(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q 应 ErrInvalid，得到 %v", bad, err)
		}
	}
	// Windows 保留名
	for _, bad := range []string{"/CON", "/a/con.txt", "/a/PRN.tar.gz", "/a/aux", "/a/com1", "/a/LPT9.log", "/a/NUL"} {
		if _, err := Clean(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q 应 ErrInvalid（保留名），得到 %v", bad, err)
		}
	}
	// 只是包含保留名词根的名字应放行
	for _, good := range []string{"/console.txt", "/a/CONSOLE", "/a/company.md", "/a/lpt10.txt"} {
		if _, err := Clean(good); err != nil {
			t.Fatalf("%q 不应报错: %v", good, err)
		}
	}
	// 尾点/尾空格（Windows 会静默截断，必须拒绝）
	for _, bad := range []string{"/a/trailing.", "/a/trailing "} {
		if _, err := Clean(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%q 应 ErrInvalid，得到 %v", bad, err)
		}
	}
}

// TestDirBaseJoin 覆盖目录拼接辅助函数。
func TestDirBaseJoin(t *testing.T) {
	if got := CleanDir2(t, "/docs"); got != "/docs/" {
		t.Fatalf("CleanDir(/docs)=%q", got)
	}
	if got := Dir("/a/b/c.txt"); got != "/a/b/" {
		t.Fatalf("Dir=%q", got)
	}
	if got := Dir("/a.txt"); got != "/" {
		t.Fatalf("Dir(/a.txt)=%q", got)
	}
	if got := Dir("/"); got != "/" {
		t.Fatalf("Dir(/)=%q", got)
	}
	if got := Base("/docs/报告.pdf"); got != "报告.pdf" {
		t.Fatalf("Base=%q", got)
	}
	if got := Base("/"); got != "" {
		t.Fatalf("Base(/)=%q", got)
	}
	if got := EnsureDir("/"); got != "/" {
		t.Fatalf("EnsureDir(/)=%q", got)
	}
	if got := EnsureDir("/a"); got != "/a/" {
		t.Fatalf("EnsureDir(/a)=%q", got)
	}
	if got, err := Join("/docs/", "a.txt"); err != nil || got != "/docs/a.txt" {
		t.Fatalf("Join=%q err=%v", got, err)
	}
	if got, err := Join("/", "a.txt"); err != nil || got != "/a.txt" {
		t.Fatalf("Join root=%q err=%v", got, err)
	}
	if _, err := Join("/docs/", "../escape"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Join 名字含 .. 应 ErrInvalid，得到 %v", err)
	}
	if _, err := Join("/docs/", "a/b"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Join 名字含 / 应 ErrInvalid，得到 %v", err)
	}
}

func CleanDir2(t *testing.T, p string) string {
	t.Helper()
	out, err := CleanDir(p)
	if err != nil {
		t.Fatalf("CleanDir(%q): %v", p, err)
	}
	return out
}

// TestValidateName 覆盖单名校验。
func TestValidateName(t *testing.T) {
	bad := []string{"", ".", "..", "a/b", `a\b`, "a:b", "a?b", "a*b", "a\"b",
		"CON", "con.txt", "PRN", "aux", "COM1", "LPT9.tar.gz", "name.", "name ", "x" + string(rune(0))}
	for _, name := range bad {
		if err := ValidateName(name); !errors.Is(err, ErrInvalid) {
			t.Fatalf("ValidateName(%q) 应拒绝，得到 %v", name, err)
		}
	}
	good := []string{"a.txt", "报告 2026.pdf", ".hidden", "a b", "console.txt", "COM10.txt", "草稿-1.md"}
	for _, name := range good {
		if err := ValidateName(name); err != nil {
			t.Fatalf("ValidateName(%q) 应通过: %v", name, err)
		}
	}
	if err := ValidateName(strings.Repeat("a", MaxNameBytes+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("超长名字应拒绝，得到 %v", err)
	}
}

// TestContentDisposition 覆盖 RFC 5987 编码与头注入防护。
func TestContentDisposition(t *testing.T) {
	if got := ContentDisposition("report.pdf"); got != `attachment; filename="report.pdf"` {
		t.Fatalf("ASCII 名字=%q", got)
	}
	got := ContentDisposition("报告 2026.pdf")
	if !strings.Contains(got, `filename*=UTF-8''`) {
		t.Fatalf("非 ASCII 必须带 filename*: %q", got)
	}
	if !strings.Contains(got, "%E6%8A%A5%E5%91%8A%202026.pdf") {
		t.Fatalf("filename* 编码不对: %q", got)
	}
	// 头注入：带 CRLF/引号的名字不能产生新头
	inject := ContentDisposition("a\r\nSet-Cookie: pwn=1\".pdf")
	if strings.ContainsAny(inject, "\r\n") {
		t.Fatalf("Content-Disposition 含换行: %q", inject)
	}
	// 空名字要有兜底
	if got := ContentDisposition(""); !strings.Contains(got, "download") {
		t.Fatalf("空名字兜底=%q", got)
	}
}
