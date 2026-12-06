package driver

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// BucketInfo 是「列账号下的桶」的一项：名字 + 地域（COS 的 ListBuckets 响应带 Location）。
type BucketInfo struct {
	Name     string `json:"name"`
	Location string `json:"location"`
}

type s3BucketsXML struct {
	Buckets []struct {
		Name     string `xml:"Name"`
		Location string `xml:"Location"`
	} `xml:"Buckets>Bucket"`
}

// ListBuckets 用服务端点列出账号下的桶。用于应用「存储设置」里选桶（地域随之自动推导）。
// 子账号可能没有 ListBuckets 权限 → 返回错误，调用方回退到"手填桶名 + 手选地域"。
func (s *S3) ListBuckets(ctx context.Context) ([]BucketInfo, error) {
	u := strings.TrimRight(s.base.String(), "/") + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: 构造请求失败: %v", ErrIO, err)
	}
	req.Header.Set("X-Amz-Content-Sha256", UnsignedPayload)
	if err := s.sig.Sign(req, UnsignedPayload); err != nil {
		return nil, fmt.Errorf("%w: 签名失败: %v", ErrIO, err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: 列桶请求失败: %v", ErrIO, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("s3: 列桶失败（%s）: HTTP %d", s.base.Host, resp.StatusCode)
	}
	var out s3BucketsXML
	if err := xml.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("s3: 解析列桶响应失败: %v", err)
	}
	res := make([]BucketInfo, 0, len(out.Buckets))
	for _, b := range out.Buckets {
		name := strings.TrimSpace(b.Name)
		if name == "" {
			continue
		}
		res = append(res, BucketInfo{Name: name, Location: strings.TrimSpace(b.Location)})
	}
	return res, nil
}