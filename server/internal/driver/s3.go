// S3 驱动：一份代码同时适配 SeaweedFS 的 S3 网关与腾讯云 COS 的 S3 兼容口。
//
// 差异只有 endpoint / region / path_style / bucket，全部来自 config。
// XML 解析用 encoding/xml，签名用同包 sigv4.go，body 一律 UNSIGNED-PAYLOAD。
//
// 内部 key 前缀（必须从 list 中过滤，见 HiddenAtRoot）：
//   - _trash/   回收站（S3 没有 rename，软删 = copy 到 _trash/<ts>/… + delete）
//   - _uploads/ 分片临时区（正常路径下分片落在本机磁盘，这里只是保留前缀防止误展示）
package driver

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

// S3Options 是 S3 驱动的构造参数。
type S3Options struct {
	Endpoint  string
	Region    string
	Bucket    string
	PathStyle bool
	AccessKey string
	SecretKey string
	// Client 可选，测试注入。
	Client *http.Client
	// Debug 可选：log.level=debug 时由 main 注入，用来打印每个 S3 请求
	// 的方法/URL/状态码/响应体前 2 KiB。nil 表示关闭（默认）。
	Debug func(format string, args ...any)
}

// S3 是 S3 兼容存储驱动。
type S3 struct {
	base      *url.URL
	bucket    string
	pathStyle bool
	sig       *SigV4
	client    *http.Client
	now       func() time.Time
	debug     func(format string, args ...any)
}

// NewS3 构造驱动（不建 bucket，建 bucket 见 EnsureBucket）。
func NewS3(o S3Options) (*S3, error) {
	if strings.TrimSpace(o.Endpoint) == "" {
		return nil, errors.New("s3: endpoint 为空")
	}
	if strings.TrimSpace(o.Bucket) == "" {
		return nil, errors.New("s3: bucket 为空")
	}
	base, err := mustParseURL(strings.TrimRight(o.Endpoint, "/"))
	if err != nil {
		return nil, err
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("%w: endpoint 必须是 http(s)://", ErrInvalid)
	}
	region := strings.TrimSpace(o.Region)
	if region == "" {
		region = "us-east-1"
	}
	client := o.Client
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   10 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
				IdleConnTimeout:       90 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
				MaxIdleConnsPerHost:   8,
			},
		}
	}
	return &S3{
		base:      base,
		bucket:    o.Bucket,
		pathStyle: o.PathStyle,
		sig: &SigV4{
			AccessKey: o.AccessKey,
			SecretKey: o.SecretKey,
			Region:    region,
			Service:   "s3",
		},
		client: client,
		now:    time.Now,
		debug:  o.Debug,
	}, nil
}

// Name 实现 Driver。
func (s *S3) Name() string { return "s3" }

// Root 实现 Driver。
func (s *S3) Root() string { return "s3://" + s.bucket }

// TrashRoot 实现 Driver。
func (s *S3) TrashRoot() string { return "/_trash/" }

// Close 实现 Driver。
func (s *S3) Close() error {
	if t, ok := s.client.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
	return nil
}

// EnsureBucket 在启动时自举 bucket：mf01 上的专用 SeaweedFS 不会预先有
// xdrive bucket，必须由驱动自己建。200/204 表示新建成功，409 表示已存在
// （BucketAlreadyOwnedByYou / BucketAlreadyExists），其余状态视为致命错误。
// 错误信息只带 endpoint/bucket/HTTP 状态，不带任何 key。
func (s *S3) EnsureBucket(ctx context.Context) error {
	req, err := s.newRequest(ctx, http.MethodPut, "", nil, nil, nil, 0)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return fmt.Errorf("s3: 连接 %s 失败: %v", s.base.Host, unwrapIO(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	case http.StatusConflict:
		// 已存在（SeaweedFS/COS 都走这个分支）。
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}
	apiErr := s.s3Error(resp)
	return fmt.Errorf("s3: 确保 bucket %q 失败（endpoint=%s）: %v", s.bucket, s.base.Host, apiErr)
}

// newRequest 构造已编码的请求（签名在 do 里做）。
func (s *S3) newRequest(ctx context.Context, method, key string, query url.Values, hdr map[string]string, body io.Reader, size int64) (*http.Request, error) {
	host := s.base.Host
	p := "/"
	if s.pathStyle {
		p = "/" + s.bucket
		if key != "" {
			p += "/" + key
		}
	} else {
		host = s.bucket + "." + s.base.Host
		if key != "" {
			p += key
		}
	}
	if prefix := strings.TrimSuffix(s.base.Path, "/"); prefix != "" {
		p = prefix + p
	}
	var raw strings.Builder
	raw.WriteString(s.base.Scheme)
	raw.WriteString("://")
	raw.WriteString(host)
	raw.WriteString(escapePath(p))
	if len(query) > 0 {
		raw.WriteString("?")
		raw.WriteString(canonicalQueryString(query))
	}
	req, err := http.NewRequestWithContext(ctx, method, raw.String(), body)
	if err != nil {
		return nil, fmt.Errorf("%w: 构造请求失败: %v", ErrIO, err)
	}
	if size >= 0 {
		req.ContentLength = size
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req.Header.Set("X-Amz-Content-Sha256", UnsignedPayload)
	return req, nil
}

func (s *S3) do(req *http.Request) (*http.Response, error) {
	if err := s.sig.Sign(req, UnsignedPayload); err != nil {
		return nil, fmt.Errorf("%w: 签名失败: %v", ErrIO, err)
	}
	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		if s.debug != nil {
			s.debug("s3 request method=%s url=%q err=%v dur=%s",
				req.Method, req.URL.RequestURI(), unwrapIO(err), time.Since(start).Round(time.Millisecond))
		}
		return nil, fmt.Errorf("%w: 请求 %s 失败: %v", ErrIO, req.Method, unwrapIO(err))
	}
	if s.debug != nil {
		method, uri, status := req.Method, req.URL.RequestURI(), resp.StatusCode
		resp.Body = &debugBody{rc: resp.Body, limit: 2048, onClose: func(snapshot string) {
			s.debug("s3 response method=%s url=%q status=%d dur=%s body=%q",
				method, uri, status, time.Since(start).Round(time.Millisecond), snapshot)
		}}
	}
	return resp, nil
}

// debugBody 在流式读取时顺带记下响应体前缀，Close 时输出一行日志。
// 只影响 log.level=debug 的路径，正常请求零开销（不包装）。
type debugBody struct {
	rc      io.ReadCloser
	buf     bytes.Buffer
	limit   int
	onClose func(string)
	once    sync.Once
}

func (d *debugBody) Read(p []byte) (int, error) {
	n, err := d.rc.Read(p)
	if n > 0 && d.buf.Len() < d.limit {
		remain := d.limit - d.buf.Len()
		if n < remain {
			d.buf.Write(p[:n])
		} else {
			d.buf.Write(p[:remain])
		}
	}
	return n, err
}

func (d *debugBody) Close() error {
	err := d.rc.Close()
	d.once.Do(func() {
		if d.onClose != nil {
			snapshot := strings.Join(strings.Fields(d.buf.String()), " ")
			if len(snapshot) > d.limit {
				snapshot = snapshot[:d.limit] + "…"
			}
			d.onClose(snapshot)
		}
	})
	return err
}

// unwrapIO 去掉多层包装，日志里只留根因（避免把整条链越写越长）。
func unwrapIO(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}

// s3APIError 保留 S3 原始状态码与 <Code>/<Message>，既便于日志诊断，
// 也让 Delete 能识别「目录非空」这种 SeaweedFS 特有的 500。
type s3APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *s3APIError) Error() string {
	detail := strings.TrimSpace(e.Message)
	if detail == "" {
		detail = strings.TrimSpace(e.Code)
	}
	if detail == "" {
		detail = http.StatusText(e.Status)
	}
	if e.Code != "" && !strings.Contains(detail, e.Code) {
		return fmt.Sprintf("S3 %d（%s）: %s", e.Status, e.Code, detail)
	}
	return fmt.Sprintf("S3 %d: %s", e.Status, detail)
}

// Unwrap 让调用方继续用 errors.Is(err, ErrNotFound/ErrExist/…) 判断。
func (e *s3APIError) Unwrap() error {
	switch e.Status {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict, http.StatusPreconditionFailed:
		return ErrExist
	case http.StatusBadRequest:
		switch e.Code {
		case "InvalidArgument", "InvalidRequest", "MalformedXML", "InvalidBucketName":
			return ErrInvalid
		}
	}
	return ErrIO
}

// s3Error 把 S3 错误响应转成带上下文的错误（不打印凭据；Message 截断到 200 字符）。
func (s *S3) s3Error(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	return s3ErrorFromBody(resp.StatusCode, body, resp.Header)
}

// s3ErrorFromBody 允许调用方先读完 body（例如 CopyObject 的 200 + <Error>）
// 再构造错误，避免「先丢弃 body 再解析」导致 Code/Message 丢失。
// Code/Message 优先取 XML 的 <Code>/<Message>，其次取 X-Amz-Error-* 头
// （部分网关只放在响应头里）。
func s3ErrorFromBody(status int, body []byte, hdr ...http.Header) error {
	var parsed struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	_ = xml.Unmarshal(body, &parsed)
	if parsed.Code == "" && len(hdr) > 0 {
		parsed.Code = hdr[0].Get("X-Amz-Error-Code")
	}
	if parsed.Message == "" && len(hdr) > 0 {
		parsed.Message = hdr[0].Get("X-Amz-Error-Message")
	}
	msg := strings.TrimSpace(parsed.Message)
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	if msg == "" {
		raw := strings.Join(strings.Fields(string(body)), " ")
		if len(raw) > 160 {
			raw = raw[:160]
		}
		msg = raw
	}
	return &s3APIError{Status: status, Code: parsed.Code, Message: msg}
}

// GetObject 结果辅助。
func (s *S3) headObject(ctx context.Context, key string) (size int64, mod time.Time, contentType string, err error) {
	req, rerr := s.newRequest(ctx, http.MethodHead, key, nil, nil, nil, -1)
	if rerr != nil {
		return 0, time.Time{}, "", rerr
	}
	resp, rerr := s.do(req)
	if rerr != nil {
		return 0, time.Time{}, "", rerr
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode == http.StatusNotFound {
		return 0, time.Time{}, "", fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if resp.StatusCode/100 != 2 {
		return 0, time.Time{}, "", fmt.Errorf("%w: HEAD 返回 %d", ErrIO, resp.StatusCode)
	}
	size = resp.ContentLength
	if size < 0 {
		size = 0
	}
	return size, parseHTTPTime(resp.Header.Get("Last-Modified")), resp.Header.Get("Content-Type"), nil
}

func parseHTTPTime(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	if t, err := http.ParseTime(v); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	return time.Time{}
}

// isDirMarkerContentType 判断对象是不是目录 marker。
// SeaweedFS 写应用为 application/x-directory；COS 只有前缀语义，不会命中。
func isDirMarkerContentType(ct string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "application/x-directory")
}

type s3ObjectXML struct {
	Key          string `xml:"Key"`
	Size         int64  `xml:"Size"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
}

type s3PrefixXML struct {
	Prefix string `xml:"Prefix"`
}

type s3ListXML struct {
	IsTruncated           bool          `xml:"IsTruncated"`
	NextContinuationToken string        `xml:"NextContinuationToken"`
	CommonPrefixes        []s3PrefixXML `xml:"CommonPrefixes"`
	Contents              []s3ObjectXML `xml:"Contents"`
}

func (s *S3) listPage(ctx context.Context, prefix, delimiter, token string) (*s3ListXML, error) {
	q := url.Values{}
	q.Set("list-type", "2")
	q.Set("max-keys", "1000")
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	if delimiter != "" {
		q.Set("delimiter", delimiter)
	}
	if token != "" {
		q.Set("continuation-token", token)
	}
	req, err := s.newRequest(ctx, http.MethodGet, "", q, nil, nil, -1)
	if err != nil {
		return nil, err
	}
	resp, err := s.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, s.s3Error(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: 读取 list 响应失败: %v", ErrIO, err)
	}
	var out s3ListXML
	if err := xml.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%w: 解析 list XML 失败: %v", ErrIO, err)
	}
	return &out, nil
}

// listAll 遍历 prefix 下所有 key（不带 delimiter）。
func (s *S3) listAll(ctx context.Context, prefix string, fn func(s3ObjectXML) error) error {
	token := ""
	for {
		res, err := s.listPage(ctx, prefix, "", token)
		if err != nil {
			return err
		}
		for _, obj := range res.Contents {
			if err := fn(obj); err != nil {
				return err
			}
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return nil
		}
		token = res.NextContinuationToken
	}
}

func s3Key(clean string) string { return strings.TrimPrefix(clean, "/") }

// List 实现 Driver。
//
// 目录来源有两个，必须都认（这是 SeaweedFS 与 AWS/COS 的关键差异）：
//   - CommonPrefixes：标准 S3（COS 等）在 delimiter=/ 时把子目录放在这里；
//   - Contents 里以 "/" 结尾的 key：SeaweedFS 会把目录 marker 当成普通对象返回，
//     即使它下面还有子对象。只认 CommonPrefixes 会导致根目录列表为空。
//
// 同一条目可能同时出现在两处，按路径去重。
func (s *S3) List(ctx context.Context, p string) ([]model.Entry, error) {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return nil, err
	}
	dir := pathutil.EnsureDir(clean)
	prefix := s3Key(dir)
	entries := make([]model.Entry, 0, 64)
	seenDirs := make(map[string]bool, 8)
	token := ""
	for {
		res, err := s.listPage(ctx, prefix, "/", token)
		if err != nil {
			return nil, err
		}
		for _, obj := range res.Contents {
			rel := strings.TrimPrefix(obj.Key, prefix)
			if rel == "" {
				continue // 目录 marker 自身
			}
			if strings.HasSuffix(rel, "/") {
				// SeaweedFS 风格：marker 就是目录。
				name := strings.TrimSuffix(rel, "/")
				if name == "" || strings.Contains(name, "/") {
					continue
				}
				if prefix == "" && HiddenAtRoot(name) {
					continue
				}
				full := "/" + obj.Key
				if seenDirs[full] {
					continue
				}
				seenDirs[full] = true
				entries = append(entries, model.New(full, true, 0, parseHTTPTime(obj.LastModified)))
				continue
			}
			if strings.Contains(rel, "/") {
				continue
			}
			if prefix == "" && HiddenAtRoot(rel) {
				continue
			}
			entries = append(entries, model.New(path.Join(clean, rel), false, obj.Size, parseHTTPTime(obj.LastModified)))
		}
		for _, cp := range res.CommonPrefixes {
			rel := strings.TrimSuffix(strings.TrimPrefix(cp.Prefix, prefix), "/")
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			if prefix == "" && HiddenAtRoot(rel) {
				continue
			}
			full := "/" + cp.Prefix
			if seenDirs[full] {
				continue
			}
			seenDirs[full] = true
			entries = append(entries, model.New(full, true, 0, time.Time{}))
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			break
		}
		token = res.NextContinuationToken
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if a == b {
			return entries[i].Name < entries[j].Name
		}
		return a < b
	})
	if len(entries) > MaxListEntries+1 {
		entries = entries[:MaxListEntries+1]
	}
	return entries, nil
}

// Stat 实现 Driver。
func (s *S3) Stat(ctx context.Context, p string) (*model.Entry, error) {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return nil, err
	}
	if clean == "/" {
		entry := model.New("/", true, 0, s.now())
		return &entry, nil
	}
	key := strings.TrimSuffix(s3Key(clean), "/")
	isDir := pathutil.IsDirPath(p)
	if !isDir {
		size, mod, contentType, herr := s.headObject(ctx, key)
		if herr == nil {
			if isDirMarkerContentType(contentType) {
				entry := model.New("/"+key+"/", true, 0, mod)
				return &entry, nil
			}
			entry := model.New(clean, false, size, mod)
			return &entry, nil
		}
		if !errors.Is(herr, ErrNotFound) {
			return nil, herr
		}
	}
	// 目录：先看 marker，再退化为列前缀。
	if size, mod, _, herr := s.headObject(ctx, key+"/"); herr == nil {
		entry := model.New("/"+key+"/", true, size, mod)
		return &entry, nil
	}
	res, lerr := s.listPage(ctx, key+"/", "", "")
	if lerr == nil && (len(res.Contents) > 0 || len(res.CommonPrefixes) > 0) {
		entry := model.New("/"+key+"/", true, 0, time.Time{})
		return &entry, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, clean)
}

// Mkdir 实现 Driver（零字节 marker + x-directory content-type）。
func (s *S3) Mkdir(ctx context.Context, p string) error {
	clean, err := pathutil.CleanDir(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return nil
	}
	if _, err := s.Stat(ctx, clean); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, clean)
	}
	if parent := pathutil.Dir(clean); parent != "/" {
		if _, err := s.Stat(ctx, parent); err != nil {
			if errors.Is(err, ErrNotFound) {
				return fmt.Errorf("%w: 父目录 %s 不存在", ErrNotFound, parent)
			}
			return err
		}
	}
	return s.putObject(ctx, s3Key(clean), bytes.NewReader(nil), 0, "application/x-directory")
}

// putObject 上传一个对象（Content-Length 精确，COS 不接受 chunked）。
func (s *S3) putObject(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	hdr := map[string]string{}
	if contentType != "" {
		hdr["Content-Type"] = contentType
	}
	req, err := s.newRequest(ctx, http.MethodPut, key, nil, hdr, r, size)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return s.s3Error(resp)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
	return nil
}

// Create 实现 Driver。
func (s *S3) Create(ctx context.Context, p string, r io.Reader, size int64) error {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return err
	}
	if pathutil.IsDirPath(p) {
		return fmt.Errorf("%w: 目标是目录", ErrInvalid)
	}
	if err := checkSize(size); err != nil {
		return err
	}
	return s.putObject(ctx, s3Key(clean), r, size, "")
}

// Open 实现 Driver（GetObject + Range）。
func (s *S3) Open(ctx context.Context, p string, off, n int64) (io.ReadCloser, error) {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	hdr := map[string]string{}
	switch {
	case n > 0:
		hdr["Range"] = fmt.Sprintf("bytes=%d-%d", off, off+n-1)
	case off > 0:
		hdr["Range"] = fmt.Sprintf("bytes=%d-", off)
	}
	req, err := s.newRequest(ctx, http.MethodGet, s3Key(clean), nil, hdr, nil, -1)
	if err != nil {
		return nil, err
	}
	resp, err := s.do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if n > 0 {
			return &limitedReadCloser{r: io.LimitReader(resp.Body, n), c: resp.Body}, nil
		}
		return resp.Body, nil
	case http.StatusOK:
		// 服务端忽略 Range：自己跳过前 off 字节。
		if off > 0 {
			if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
				resp.Body.Close()
				return nil, fmt.Errorf("%w: 跳过区间失败: %v", ErrIO, err)
			}
		}
		if n > 0 {
			return &limitedReadCloser{r: io.LimitReader(resp.Body, n), c: resp.Body}, nil
		}
		return resp.Body, nil
	case http.StatusRequestedRangeNotSatisfiable:
		resp.Body.Close()
		return nil, fmt.Errorf("%w: Range 越界", ErrInvalid)
	case http.StatusNotFound:
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, clean)
	}
	err = s.s3Error(resp)
	resp.Body.Close()
	return nil, err
}

func (s *S3) deleteObject(ctx context.Context, key string) error {
	req, err := s.newRequest(ctx, http.MethodDelete, key, nil, nil, nil, -1)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil // 幂等删除
	}
	if resp.StatusCode/100 != 2 {
		return s.s3Error(resp)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

// copyObject 服务端复制；SeaweedFS 的部分实现对 COPY 支持有限，失败时由
// 调用方退化为「Get + Put」流式复制。
func (s *S3) copyObject(ctx context.Context, fromKey, toKey string) error {
	src := "/" + s.bucket + "/" + uriEncode(fromKey, true)
	hdr := map[string]string{"X-Amz-Copy-Source": src}
	req, err := s.newRequest(ctx, http.MethodPut, toKey, nil, hdr, nil, -1)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return s3ErrorFromBody(resp.StatusCode, body)
	}
	// S3 允许 200 里带 <Error>（复制在服务端异步失败）。
	if bytes.Contains(body, []byte("<Error>")) {
		return fmt.Errorf("%w: copy %s 失败", ErrIO, fromKey)
	}
	return nil
}

func (s *S3) copyObjectStreaming(ctx context.Context, fromKey, toKey string) error {
	size, _, _, err := s.headObject(ctx, fromKey)
	if err != nil {
		return err
	}
	rc, err := s.Open(ctx, "/"+fromKey, 0, -1)
	if err != nil {
		return err
	}
	defer rc.Close()
	return s.putObject(ctx, toKey, rc, size, "")
}

func (s *S3) copyObjectWithFallback(ctx context.Context, fromKey, toKey string) error {
	if err := s.copyObject(ctx, fromKey, toKey); err == nil {
		return nil
	}
	return s.copyObjectStreaming(ctx, fromKey, toKey)
}

// copyEntry 在存储内部复制一个条目（文件或目录）。
func (s *S3) copyEntry(ctx context.Context, fromClean, toClean string) error {
	entry, err := s.Stat(ctx, fromClean)
	if err != nil {
		return err
	}
	fromKey := strings.TrimSuffix(s3Key(fromClean), "/")
	toKey := strings.TrimSuffix(s3Key(toClean), "/")
	if !entry.IsDir {
		return s.copyObjectWithFallback(ctx, fromKey, toKey)
	}
	if err := s.putObject(ctx, toKey+"/", bytes.NewReader(nil), 0, "application/x-directory"); err != nil {
		return err
	}
	fromPrefix := fromKey + "/"
	return s.listAll(ctx, fromPrefix, func(obj s3ObjectXML) error {
		rel := strings.TrimPrefix(obj.Key, fromPrefix)
		if rel == "" {
			return nil
		}
		if strings.HasSuffix(rel, "/") {
			return s.putObject(ctx, toKey+"/"+rel, bytes.NewReader(nil), 0, "application/x-directory")
		}
		return s.copyObjectWithFallback(ctx, obj.Key, toKey+"/"+rel)
	})
}

// Copy 实现 Driver。
func (s *S3) Copy(ctx context.Context, from, to string) error {
	fromClean, err := pathutil.Clean(from)
	if err != nil {
		return err
	}
	toClean, err := pathutil.Clean(to)
	if err != nil {
		return err
	}
	if fromClean == toClean {
		return fmt.Errorf("%w: 源与目标相同", ErrInvalid)
	}
	if isSubPath(toClean, fromClean) {
		return fmt.Errorf("%w: 不能复制到自身子目录", ErrInvalid)
	}
	if _, err := s.Stat(ctx, toClean); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	}
	return s.copyEntry(ctx, fromClean, toClean)
}

// Move 实现 Driver（S3 无 rename：copy + delete）。
func (s *S3) Move(ctx context.Context, from, to string) error {
	fromClean, err := pathutil.Clean(from)
	if err != nil {
		return err
	}
	toClean, err := pathutil.Clean(to)
	if err != nil {
		return err
	}
	if fromClean == toClean {
		return nil
	}
	if isSubPath(toClean, fromClean) {
		return fmt.Errorf("%w: 不能移动到自身子目录", ErrInvalid)
	}
	if _, err := s.Stat(ctx, toClean); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	}
	if err := s.copyEntry(ctx, fromClean, toClean); err != nil {
		return err
	}
	if err := s.Delete(ctx, fromClean); err != nil {
		// 复制成功但删除失败：尽量把目标回滚，避免出现两份。
		_ = s.Delete(ctx, toClean)
		return err
	}
	return nil
}

// Delete 实现 Driver。
//
// S3 没有真正的目录：目录是「前缀 + 可选 marker」。删除目录必须
//   1) 先把 prefix 下所有 key 收齐（不能边翻页边删：continuation token 会失效）；
//   2) 删所有子对象；
//   3) 最后删目录 marker。
// SeaweedFS 把 marker 映射成 filer 目录，删非空目录会 500（"fail to delete
// non-empty folder"），且删除子对象后 filer 可能有一瞬间延迟，所以 marker
// 删除带有限重试（只针对 500 + non-empty 文案）。COS 是纯前缀语义，这层
// 重试不会触发（404/204 直接返回）。
func (s *S3) Delete(ctx context.Context, p string) error {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return fmt.Errorf("%w: 不能删除根目录", ErrInvalid)
	}
	entry, err := s.Stat(ctx, clean)
	if err != nil {
		return err
	}
	key := strings.TrimSuffix(s3Key(clean), "/")
	if !entry.IsDir {
		return s.deleteObject(ctx, key)
	}
	return s.deleteTree(ctx, key)
}

// deleteTree 删掉 key/ 前缀下的全部对象与目录 marker。
func (s *S3) deleteTree(ctx context.Context, key string) error {
	prefix := key + "/"
	files := make([]string, 0, 32)
	dirs := make([]string, 0, 8)
	if err := s.listAll(ctx, prefix, func(obj s3ObjectXML) error {
		if obj.Key == prefix {
			return nil // 自身 marker 放到最后删
		}
		if strings.HasSuffix(obj.Key, "/") {
			dirs = append(dirs, obj.Key)
			return nil
		}
		files = append(files, obj.Key)
		return nil
	}); err != nil {
		return err
	}
	// 先删文件（目录由深到浅，最后删自身 marker）。
	for _, f := range files {
		if err := s.deleteObject(ctx, f); err != nil {
			return err
		}
	}
	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], "/") > strings.Count(dirs[j], "/")
	})
	for _, d := range dirs {
		if err := s.deleteDirMarker(ctx, d); err != nil {
			return err
		}
	}
	return s.deleteDirMarker(ctx, prefix)
}

// deleteDirMarker 删除目录 marker；SeaweedFS 的「非空目录」500 最多重试 3 次。
func (s *S3) deleteDirMarker(ctx context.Context, key string) error {
	var last error
	for attempt := 1; attempt <= 3; attempt++ {
		err := s.deleteObject(ctx, key)
		if err == nil {
			return nil
		}
		last = err
		if !isNonEmptyDirError(err) {
			return err
		}
		if attempt < 3 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return last
}

// isNonEmptyDirError 只认「500 + 非空」这一种可重试错误；
// 其它 4xx/5xx 原样返回，绝不吞错（COS 也不会走到这里）。
func isNonEmptyDirError(err error) bool {
	var apiErr *s3APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Status != http.StatusInternalServerError {
		return false
	}
	detail := strings.ToLower(apiErr.Message + " " + apiErr.Code)
	return strings.Contains(detail, "non-empty") ||
		strings.Contains(detail, "nonempty") ||
		strings.Contains(detail, "has children") ||
		strings.Contains(detail, "not empty")
}

// Trash 实现 Driver。
func (s *S3) Trash(ctx context.Context, p string) (string, error) {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return "", err
	}
	if clean == "/" {
		return "", fmt.Errorf("%w: 不能删除根目录", ErrInvalid)
	}
	entry, err := s.Stat(ctx, clean)
	if err != nil {
		return "", err
	}
	if internalRoot(clean) {
		return "", fmt.Errorf("%w: 不能软删内部目录", ErrInvalid)
	}
	ts := TrashTimestamp(s.now())
	trashPath := s.TrashRoot() + ts + "/" + strings.TrimPrefix(clean, "/")
	trashKey := strings.TrimSuffix(s3Key(trashPath), "/")
	if entry.IsDir {
		marker := trashKey + "/"
		if _, _, _, herr := s.headObject(ctx, marker); herr == nil {
			return "", fmt.Errorf("%w: 回收站同名条目已存在", ErrExist)
		}
		if err := s.putObject(ctx, marker, bytes.NewReader(nil), 0, "application/x-directory"); err != nil {
			return "", err
		}
		srcPrefix := strings.TrimSuffix(s3Key(clean), "/") + "/"
		if err := s.listAll(ctx, srcPrefix, func(obj s3ObjectXML) error {
			rel := strings.TrimPrefix(obj.Key, srcPrefix)
			if rel == "" {
				return nil
			}
			if strings.HasSuffix(rel, "/") {
				return s.putObject(ctx, marker+rel, bytes.NewReader(nil), 0, "application/x-directory")
			}
			return s.copyObjectWithFallback(ctx, obj.Key, marker+rel)
		}); err != nil {
			return "", err
		}
	} else {
		if err := s.copyObjectWithFallback(ctx, s3Key(clean), trashKey); err != nil {
			return "", err
		}
	}
	// sidecar 记录原路径。
	metaKey := s3Key(TrashSidecarPath(trashPath))
	meta := EncodeTrashMeta(clean, s.now())
	if err := s.putObject(ctx, metaKey, bytes.NewReader(meta), int64(len(meta)), "application/json"); err != nil {
		return "", err
	}
	if err := s.Delete(ctx, clean); err != nil {
		return "", err
	}
	return trashPath, nil
}

// Restore 实现 Driver。
func (s *S3) Restore(ctx context.Context, trashPath, to string) error {
	fromClean, err := pathutil.Clean(trashPath)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(fromClean, s.TrashRoot()) {
		return fmt.Errorf("%w: 不是回收站路径", ErrInvalid)
	}
	toClean, err := pathutil.Clean(to)
	if err != nil {
		return err
	}
	if internalRoot(toClean) {
		return fmt.Errorf("%w: 不能恢复到内部目录", ErrInvalid)
	}
	if _, err := s.Stat(ctx, toClean); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	}
	if err := s.copyEntry(ctx, fromClean, toClean); err != nil {
		return err
	}
	if err := s.Delete(ctx, fromClean); err != nil {
		return err
	}
	_ = s.deleteObject(ctx, s3Key(TrashSidecarPath(fromClean)))
	return nil
}

// TrashList 实现 Driver。
func (s *S3) TrashList(ctx context.Context) ([]TrashItem, error) {
	type sidecar struct {
		itemKey string
		sideKey string
		name    string
	}
	var sides []sidecar
	if err := s.listAll(ctx, strings.TrimPrefix(s.TrashRoot(), "/"), func(obj s3ObjectXML) error {
		base := path.Base(obj.Key)
		name, ok := ParseTrashSidecar(base)
		if !ok {
			return nil
		}
		dir := strings.TrimSuffix(obj.Key, base)
		sides = append(sides, sidecar{itemKey: dir + name, sideKey: obj.Key, name: name})
		return nil
	}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return []TrashItem{}, nil
		}
		return nil, err
	}
	items := make([]TrashItem, 0, len(sides))
	for _, sc := range sides {
		isDir := false
		size := int64(0)
		mod := time.Time{}
		// SeaweedFS 的 HEAD 对目录 key 可能不带尾斜杠也返回 200（content-type
		// application/x-directory），所以三个信号都要看：尾斜杠 / content-type / marker。
		if sz, m, ct, herr := s.headObject(ctx, sc.itemKey); herr == nil {
			size, mod = sz, m
			if isDirMarkerContentType(ct) {
				isDir = true
			}
		} else if sz, m, ct, herr := s.headObject(ctx, sc.itemKey+"/"); herr == nil {
			isDir, size, mod = true, sz, m
			_ = ct
		} else {
			continue // 条目已不存在：孤儿 sidecar
		}
		original := "/" + sc.name
		if data, rerr := s.getObjectBytes(ctx, sc.sideKey, 64<<10); rerr == nil {
			if got := DecodeTrashMeta(data); got != "" {
				original = got
			}
		}
		items = append(items, TrashItem{
			TrashPath: "/" + sc.itemKey + boolSuffix(isDir),
			Name:      sc.name,
			Size:      size,
			Mtime:     model.FormatTime(mod),
			IsDir:     isDir,
			Original:  original,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Mtime > items[j].Mtime })
	return items, nil
}

func boolSuffix(isDir bool) string {
	if isDir {
		return "/"
	}
	return ""
}

func (s *S3) getObjectBytes(ctx context.Context, key string, max int64) ([]byte, error) {
	req, err := s.newRequest(ctx, http.MethodGet, key, nil, nil, nil, -1)
	if err != nil {
		return nil, err
	}
	resp, err := s.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, s.s3Error(resp)
	}
	return io.ReadAll(io.LimitReader(resp.Body, max))
}

// Walk 实现 Driver（按 delimiter 递归，能同时拿到目录与前缀下的文件）。
//
// 与 List 同样的兼容点：SeaweedFS 把目录 marker 放在 Contents（key 结尾 "/"），
// 标准 S3 放在 CommonPrefixes；两处都要认并去重，否则深层目录会漏。
func (s *S3) Walk(ctx context.Context, p string, maxDepth int, fn func(model.Entry) error) error {
	clean, err := pathutil.Clean(p)
	if err != nil {
		return err
	}
	entry, err := s.Stat(ctx, clean)
	if err != nil {
		return err
	}
	if !entry.IsDir {
		return fn(*entry)
	}
	prefix := s3Key(pathutil.EnsureDir(clean))
	return s.walkPrefix(ctx, prefix, 1, maxDepth, fn)
}

func (s *S3) walkPrefix(ctx context.Context, prefix string, depth, maxDepth int, fn func(model.Entry) error) error {
	seenDirs := make(map[string]bool, 8)
	token := ""
	for {
		res, err := s.listPage(ctx, prefix, "/", token)
		if err != nil {
			return err
		}
		// 先处理 SeaweedFS 风格：Contents 里的目录 marker 也是目录。
		for _, obj := range res.Contents {
			rel := strings.TrimPrefix(obj.Key, prefix)
			if rel == "" {
				continue
			}
			if strings.HasSuffix(rel, "/") {
				name := strings.TrimSuffix(rel, "/")
				if name == "" || strings.Contains(name, "/") {
					continue
				}
				if prefix == "" && HiddenAtRoot(name) {
					continue
				}
				childPath := "/" + obj.Key
				if seenDirs[childPath] {
					continue
				}
				seenDirs[childPath] = true
				if err := fn(model.New(childPath, true, 0, parseHTTPTime(obj.LastModified))); err != nil {
					return err
				}
				if maxDepth < 0 || depth < maxDepth {
					if err := s.walkPrefix(ctx, obj.Key, depth+1, maxDepth, fn); err != nil {
						return err
					}
				}
				continue
			}
			if strings.Contains(rel, "/") {
				continue
			}
			if prefix == "" && HiddenAtRoot(rel) {
				continue
			}
			if err := fn(model.New("/"+obj.Key, false, obj.Size, parseHTTPTime(obj.LastModified))); err != nil {
				return err
			}
		}
		for _, cp := range res.CommonPrefixes {
			childPath := "/" + cp.Prefix
			rel := strings.TrimSuffix(strings.TrimPrefix(cp.Prefix, prefix), "/")
			if rel == "" || strings.Contains(rel, "/") {
				continue
			}
			if prefix == "" && HiddenAtRoot(rel) {
				continue
			}
			if seenDirs[childPath] {
				continue
			}
			seenDirs[childPath] = true
			if err := fn(model.New(childPath, true, 0, time.Time{})); err != nil {
				return err
			}
			if maxDepth < 0 || depth < maxDepth {
				if err := s.walkPrefix(ctx, cp.Prefix, depth+1, maxDepth, fn); err != nil {
					return err
				}
			}
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return nil
		}
		token = res.NextContinuationToken
	}
}
