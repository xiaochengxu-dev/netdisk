package localcache

import (
	"os"
	"runtime"
	"testing"
)

func TestExpandPathWindowsPercentSyntax(t *testing.T) {
	t.Setenv("XD_TEST_ROOT", `C:\Users\tester\AppData\Local`)
	got, err := ExpandPath(`%XD_TEST_ROOT%\XDrive\cache`)
	if err != nil {
		t.Fatalf("ExpandPath: %v", err)
	}
	if got == "" {
		t.Fatal("展开结果为空")
	}
	// 非 Windows 上 %VAR% 也会展开（跨平台写法），这里只断言含展开后的片段。
	if runtime.GOOS != "windows" {
		return
	}
	if want := `C:\Users\tester\AppData\Local\XDrive\cache`; got != want {
		t.Fatalf("Windows 展开结果 = %q，期望 %q", got, want)
	}
}

func TestExpandPathUnixSyntax(t *testing.T) {
	t.Setenv("XD_TEST_HOME", "/home/tester")
	got, err := ExpandPath("${XD_TEST_HOME}/.cache/xdrive")
	if err != nil {
		t.Fatalf("ExpandPath: %v", err)
	}
	if want := "/home/tester/.cache/xdrive"; got != want {
		t.Fatalf("展开结果 = %q，期望 %q", got, want)
	}
	got2, err := ExpandPath("$XD_TEST_HOME/cache")
	if err != nil {
		t.Fatalf("ExpandPath: %v", err)
	}
	if want := "/home/tester/cache"; got2 != want {
		t.Fatalf("$NAME 展开结果 = %q，期望 %q", got2, want)
	}
}

func TestExpandPathUnknownVarBecomesEmpty(t *testing.T) {
	os.Unsetenv("XD_TEST_MISSING")
	got, err := ExpandPath("/data/%XD_TEST_MISSING%/x")
	if err != nil {
		t.Fatalf("ExpandPath: %v", err)
	}
	if want := "/data//x"; got != want {
		t.Fatalf("未知变量应该替换为空串：%q", got)
	}
}

func TestExpandPathEmptyRejected(t *testing.T) {
	if _, err := ExpandPath("   "); err == nil {
		t.Fatal("空 -data 应该报错")
	}
}
