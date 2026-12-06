package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

		"xdrive/internal/config"
	"xdrive/internal/driver"
)

// storageView 是 GET /api/storage 的返回：**没有任何密钥**，只说明来源类型。
type storageView struct {
	Driver       string `json:"driver"`
	Endpoint     string `json:"endpoint"`
	Region       string `json:"region"`
	Bucket       string `json:"bucket"`
	PathStyle    bool   `json:"pathStyle"`
	CredMode     string `json:"credMode"` // shell | config | cred_target | none
	ConfigPath   string `json:"configPath"`
	ConfigWritable bool `json:"configWritable"`
}

func (s *Server) credMode() string {
	if strings.TrimSpace(os.Getenv("XSHELL_SECRET_PURPOSES")) != "" {
		return "shell"
	}
	if s.cfg.S3.AccessKey != "" && s.cfg.S3.SecretKey != "" {
		return "config"
	}
	if s.cfg.S3.CredTarget != "" {
		return "cred_target"
	}
	return "none"
}

func (s *Server) storagePath() string {
	if s.cfg.SourcePath != "" {
		return s.cfg.SourcePath
	}
	return filepath.Join(s.cfg.Local.Root, "config.json")
}

func (s *Server) handleStorageGet(w http.ResponseWriter, r *http.Request) {
	path := s.storagePath()
	_, err := os.Stat(filepath.Dir(path))
	writable := err == nil
	writeJSON(w, http.StatusOK, storageView{
		Driver:       s.cfg.Driver,
		Endpoint:     s.cfg.S3.Endpoint,
		Region:       s.cfg.S3.Region,
		Bucket:       s.cfg.S3.Bucket,
		PathStyle:    s.cfg.S3.PathStyle,
		CredMode:     s.credMode(),
		ConfigPath:   path,
		ConfigWritable: writable,
	})
}

// handleStoragePut：只改「存哪儿」（driver/endpoint/region/bucket/path_style），
// 不碰凭据（凭据由壳的凭据档案注入）。原子写 config.json，保留文件里其它字段。
func (s *Server) handleStoragePut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Driver    string `json:"driver"`
		Endpoint  string `json:"endpoint"`
		Region    string `json:"region"`
		Bucket    string `json:"bucket"`
		PathStyle *bool  `json:"pathStyle"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, "EINVAL", "请求体不是合法 JSON", http.StatusBadRequest)
		return
	}
	next := *s.cfg
	next.Driver = strings.TrimSpace(body.Driver)
	switch next.Driver {
	case "local", "cos", "s3", "seaweedfs":
	case "":
		next.Driver = "local"
	default:
		writeError(w, "EINVAL", "driver 只支持 local / cos / s3", http.StatusBadRequest)
		return
	}
	if next.Driver != "local" {
		next.S3.Bucket = strings.TrimSpace(body.Bucket)
		next.S3.Region = strings.TrimSpace(body.Region)
		next.S3.Endpoint = strings.TrimRight(strings.TrimSpace(body.Endpoint), "/")
		if body.PathStyle != nil {
			next.S3.PathStyle = *body.PathStyle
		}
		if next.S3.Bucket == "" {
			writeError(w, "EINVAL", "桶名必填", http.StatusBadRequest)
			return
		}
		if next.S3.Region == "" {
			writeError(w, "EINVAL", "地域必填（一般是桶的 Location）", http.StatusBadRequest)
			return
		}
		if next.S3.Endpoint == "" {
			next.S3.Endpoint = "https://cos." + next.S3.Region + ".myqcloud.com"
		}
	}
	if err := writeStorageConfig(s.storagePath(), &next); err != nil {
		writeError(w, "EIO", err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "restartRequired": true,
		"driver": next.Driver, "bucket": next.S3.Bucket, "region": next.S3.Region,
	})
}

// GET /api/storage/buckets：列桶（名字 + 地域），失败返回可读原因，页面回退手填。
func (s *Server) handleStorageBuckets(w http.ResponseWriter, r *http.Request) {
	type lister interface {
		ListBuckets(ctx context.Context) ([]driver.BucketInfo, error)
	}
	l, ok := s.drv.(lister)
	if !ok {
		writeError(w, "ENOTSUP", "当前驱动不支持列桶（先切到 COS/S3）", http.StatusNotImplemented)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	list, err := l.ListBuckets(ctx)
	if err != nil {
		writeError(w, "EUPSTREAM", err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"buckets": list})
}

// writeStorageConfig：原子写（临时文件 + rename），旧文件备份成 .bak，保留其它字段。
func writeStorageConfig(path string, cfg *config.Config) error {
	merged := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &merged)
		_ = os.WriteFile(path+".bak", b, 0o600)
	}
	merged["driver"] = cfg.Driver
	s3, _ := merged["s3"].(map[string]any)
	if s3 == nil {
		s3 = map[string]any{}
	}
	s3["endpoint"] = cfg.S3.Endpoint
	s3["region"] = cfg.S3.Region
	s3["bucket"] = cfg.S3.Bucket
	s3["path_style"] = cfg.S3.PathStyle
	merged["s3"] = s3
	body, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return errors.New("序列化配置失败：" + err.Error())
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return errors.New("创建配置目录失败：" + err.Error())
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return errors.New("写临时配置失败：" + err.Error())
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return errors.New("替换配置失败：" + err.Error())
	}
	return nil
}