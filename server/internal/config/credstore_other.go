//go:build !windows

package config

import "errors"

// readGenericCredential：系统凭据读取目前只有 Windows 实现。
func readGenericCredential(string) (string, string, error) {
	return "", "", errors.New("系统凭据读取只在 Windows 上可用；请在配置里直接给 access_key / secret_key")
}
