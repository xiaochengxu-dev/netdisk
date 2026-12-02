package localcache

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
)

// winEnvRe 匹配 %NAME%（Windows 习惯写法）。
var winEnvRe = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

// unixEnvRe 匹配 $NAME 与 ${NAME}（类 Unix 习惯写法）。
var unixEnvRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// ExpandPath 展开 -data 里的环境变量。
//
// 为什么要自己做：XShell 把 args 原样传给进程（用户在原生确认框里看到的就是那一行），
// 壳不负责展开 %LOCALAPPDATA%；而不同壳版本/不同机器上 %LOCALAPPDATA% 都不一样，
// 应用侧（网页）也不可能知道。所以在**进程入口**展开最可靠。
//
// 规则：
//   - Windows 认 %NAME%，同时兼容 $NAME / ${NAME}；
//   - 非 Windows 认 $NAME / ${NAME}，同时兼容 %NAME%；
//   - 未定义的变量替换为空串（与 shell 行为一致），不报错；
//   - 展开后不做绝对路径判断（由调用方决定），但去除首尾空白。
func ExpandPath(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("-data 为空")
	}

	expand := func(name string) string {
		return os.Getenv(name)
	}

	if runtime.GOOS == "windows" {
		value = winEnvRe.ReplaceAllStringFunc(value, func(m string) string {
			return expand(m[1 : len(m)-1])
		})
	}
	value = unixEnvRe.ReplaceAllStringFunc(value, func(m string) string {
		if strings.HasPrefix(m, "${") {
			return expand(m[2 : len(m)-1])
		}
		return expand(m[1:])
	})
	if runtime.GOOS != "windows" {
		value = winEnvRe.ReplaceAllStringFunc(value, func(m string) string {
			return expand(m[1 : len(m)-1])
		})
	}
	return value, nil
}
