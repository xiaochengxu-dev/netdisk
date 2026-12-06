package config

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// ApplyXShellSecrets：XShell（v0.8+）在启动声明了 `x_shell.svc[].secrets` 的插件时，
// 会把机密写成 stdin 的一行 JSON（值不进 argv / 环境变量 / 日志）：
//
//	{"purpose":"storage","values":{"XDRIVE_S3_ACCESS_KEY":"…","XDRIVE_S3_SECRET_KEY":"…"}}
//
// 这里读一次、用完即弃；没收到 `XSHELL_SECRET_PURPOSES` 就什么都不做（向后兼容）。
func ApplyXShellSecrets(c *Config) error {
	if strings.TrimSpace(os.Getenv("XSHELL_SECRET_PURPOSES")) == "" {
		return nil
	}
	dec := json.NewDecoder(os.Stdin)
	for {
		var line struct {
			Purpose string            `json:"purpose"`
			Values  map[string]string `json:"values"`
		}
		err := dec.Decode(&line)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取壳注入的凭据失败：%v", err)
		}
		for k, v := range line.Values {
			switch strings.TrimSpace(k) {
			case "XDRIVE_S3_ACCESS_KEY":
				c.S3.AccessKey = strings.TrimSpace(v)
			case "XDRIVE_S3_SECRET_KEY":
				c.S3.SecretKey = strings.TrimSpace(v)
			}
		}
	}
}