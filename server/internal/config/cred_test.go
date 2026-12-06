package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubCred 临时替换系统凭据读取（生产实现只在 Windows 上可用）。
func stubCred(t *testing.T, user, pass string, err error) {
	t.Helper()
	prev := readCredential
	readCredential = func(target string) (string, string, error) {
		return user, pass, err
	}
	t.Cleanup(func() { readCredential = prev })
}

// stubCredMap 按目标名返回不同凭据（模拟库里分成两条的存法）。
func stubCredMap(t *testing.T, m map[string][2]string) {
	t.Helper()
	prev := readCredential
	readCredential = func(target string) (string, string, error) {
		if v, ok := m[target]; ok {
			return v[0], v[1], nil
		}
		return "", "", errors.New("Element not found")
	}
	t.Cleanup(func() { readCredential = prev })
}

func writePluginConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("写 config.json 失败：%v", err)
	}
}

// 插件形态：-data 目录里的 config.json 会被读到（不用改 manifest）。
func TestDataDirConfigJsonIsPickedUp(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver": "cos",
		"s3": {"endpoint":"https://cos.ap-guangzhou.myqcloud.com","region":"ap-guangzhou",
		       "bucket":"b-1250000000","path_style":false,
		       "access_key":"AK-X","secret_key":"SK-X"}
	}`)

	cfg, err := LoadOrBootstrap("", data, state)
	if err != nil {
		t.Fatalf("LoadOrBootstrap 失败：%v", err)
	}
	if cfg.Driver != "cos" || cfg.S3.AccessKey != "AK-X" || cfg.S3.SecretKey != "SK-X" {
		t.Fatalf("没读到数据目录里的 config.json：%+v", cfg.S3)
	}
}

// cred_target：AK/SK 不落文件，从系统凭据补进内存配置。
func TestCredTargetFillsCredentials(t *testing.T) {
	stubCred(t, "AK1", "SK1", nil)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver": "cos",
		"s3": {"endpoint":"https://cos.ap-guangzhou.myqcloud.com","region":"ap-guangzhou",
		       "bucket":"b-1250000000","path_style":false,"cred_target":"cos-cred"}
	}`)

	cfg, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("带 cred_target 时应通过：%v", err)
	}
	if cfg.S3.AccessKey != "AK1" || cfg.S3.SecretKey != "SK1" {
		t.Fatalf("凭据没被填进来：%q / %q", cfg.S3.AccessKey, cfg.S3.SecretKey)
	}
}

// 密码位里放 JSON 的存法也要认。
func TestCredTargetJsonPassword(t *testing.T) {
	stubCred(t, "", `{"SecretId":"AK2","SecretKey":"SK2"}`, nil)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver":"cos",
		"s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","bucket":"b-1","cred_target":"cos-cred"}
	}`)
	cfg, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("JSON 密码形态应通过：%v", err)
	}
	if cfg.S3.AccessKey != "AK2" || cfg.S3.SecretKey != "SK2" {
		t.Fatalf("JSON 凭据没解析出来：%q / %q", cfg.S3.AccessKey, cfg.S3.SecretKey)
	}
}

// 读不到凭据必须报错（不能静默变成空密钥）。
func TestCredTargetFailureIsLoud(t *testing.T) {
	stubCred(t, "", "", errors.New("Element not found"))
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver":"cos",
		"s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","bucket":"b-1","cred_target":"nope"}
	}`)
	_, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err == nil {
		t.Fatal("读不到凭据时应该报错")
	}
	if !strings.Contains(err.Error(), "凭据") {
		t.Fatalf("错误信息应说明凭据读取失败：%v", err)
	}
}

// cred_target 与内联 AK/SK 混用视为配置打架。
func TestCredTargetMixedWithInlineIsRejected(t *testing.T) {
	stubCred(t, "AK1", "SK1", nil)
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver":"cos",
		"s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","bucket":"b-1",
		      "cred_target":"cos-cred","access_key":"AK-X"}
	}`)
	_, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err == nil || !strings.Contains(err.Error(), "不能和") {
		t.Fatalf("混用应报错：%v", err)
	}
}

// 分开存：SecretId / SecretKey 各一条凭据（本机既有存法）。
func TestCredSplitTargets(t *testing.T) {
	stubCredMap(t, map[string][2]string{
		"cos/secret-id":  {"", "AK9"},
		"cos/secret-key": {"", "SK9"},
	})
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver":"cos",
		"s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","bucket":"b-1",
		      "cred_target":"cos/secret-id","cred_secret_target":"cos/secret-key"}
	}`)
	cfg, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("分开存的两条凭据应通过：%v", err)
	}
	if cfg.S3.AccessKey != "AK9" || cfg.S3.SecretKey != "SK9" {
		t.Fatalf("分开存的凭据没填对：%q / %q", cfg.S3.AccessKey, cfg.S3.SecretKey)
	}
}

// 值只在用户名位时也要认（不同工具写入位置不同）。
func TestCredValueInUsernameSlot(t *testing.T) {
	stubCredMap(t, map[string][2]string{
		"cos/secret-id":  {"AK7", ""},
		"cos/secret-key": {"SK7", ""},
	})
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	writePluginConfig(t, data, `{
		"driver":"cos",
		"s3":{"endpoint":"https://cos.ap-guangzhou.myqcloud.com","bucket":"b-1",
		      "cred_target":"cos/secret-id","cred_secret_target":"cos/secret-key"}
	}`)
	cfg, err := LoadOrBootstrap("", data, filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("值在用户名位时应通过：%v", err)
	}
	if cfg.S3.AccessKey != "AK7" || cfg.S3.SecretKey != "SK7" {
		t.Fatalf("用户名位的值没取到：%q / %q", cfg.S3.AccessKey, cfg.S3.SecretKey)
	}
}

func TestSplitCredentialCases(t *testing.T) {
	cases := []struct {
		name, user, pass, wantAK, wantSK string
	}{
		{"用户名/密码", "AK", "SK", "AK", "SK"},
		{"JSON 帕斯卡", "", `{"SecretId":"A","SecretKey":"S"}`, "A", "S"},
		{"JSON 蛇形", "", `{"secret_id":"A","secret_key":"S"}`, "A", "S"},
		{"JSON 不完整", "", `{"SecretId":"A"}`, "", `{"SecretId":"A"}`},
		{"两侧空格", " AK ", " SK ", "AK", "SK"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ak, sk := splitCredential(c.user, c.pass)
			if ak != c.wantAK || sk != c.wantSK {
				t.Fatalf("splitCredential(%q,%q) = (%q,%q)，期望 (%q,%q)",
					c.user, c.pass, ak, sk, c.wantAK, c.wantSK)
			}
		})
	}
}
