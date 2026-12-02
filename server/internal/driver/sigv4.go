package driver

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// SigV4 是 AWS Signature Version 4 签名器（纯 stdlib）。
//
// 只实现 xdrive 需要的那部分：header-based 签名 + UNSIGNED-PAYLOAD。
// SeaweedFS 与腾讯云 COS 的 S3 兼容口都接受 UNSIGNED-PAYLOAD；
// 千万别写成 STREAMING-AWS4-HMAC-SHA256-PAYLOAD（那要自己分块签名）。
//
// 参考：AWS SigV4 官方测试向量（tests 覆盖 get-vanilla 与 IAM 文档示例）。
type SigV4 struct {
	AccessKey string
	SecretKey string
	Region    string
	Service   string
	// Now 可注入固定时间（测试用）。
	Now func() time.Time
}

const (
	amzDateFormat = "20060102T150405Z"
	dayFormat     = "20060102"
	// EmptyPayloadHash 是空 body 的 sha256（AWS 文档里的标准值）。
	EmptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// UnsignedPayload 表示不校验 body 的签名占位符。
	UnsignedPayload = "UNSIGNED-PAYLOAD"
)

// Sign 给 req 打上 X-Amz-Date 与 Authorization。
// payloadHash 为空时使用 UNSIGNED-PAYLOAD；调用方若需要把某 header 纳入签名，
// 必须在调用前写入 Header（本函数只签名已存在的 x-amz-*/content-type/content-md5）。
func (s *SigV4) Sign(req *http.Request, payloadHash string) error {
	if req == nil || req.URL == nil {
		return errors.New("sigv4: 请求为空")
	}
	if s.AccessKey == "" || s.SecretKey == "" {
		return errors.New("sigv4: 缺少 access_key / secret_key")
	}
	if payloadHash == "" {
		payloadHash = UnsignedPayload
	}
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	amzDate := now.Format(amzDateFormat)
	day := now.Format(dayFormat)

	// 统一 query 编码，保证签出来的规范请求与实际发出的字节一致。
	req.URL.RawQuery = canonicalQueryString(req.URL.Query())

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	req.Header.Set("X-Amz-Date", amzDate)

	headers := req.Header.Clone()
	headers.Set("Host", host)
	signed := signableHeaders(headers)
	canonical := BuildCanonicalRequest(
		req.Method,
		req.URL.EscapedPath(),
		req.URL.RawQuery,
		headers,
		signed,
		payloadHash,
	)
	scope := day + "/" + s.Region + "/" + s.Service + "/aws4_request"
	sts := s.StringToSign(amzDate, scope, canonical)
	sig := s.Signature(day, sts)

	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+
		", SignedHeaders="+strings.Join(signed, ";")+", Signature="+sig)
	return nil
}

// BuildCanonicalRequest 拼规范请求（导出给单测对官方向量）。
func BuildCanonicalRequest(method, canonicalURI, canonicalQuery string, headers http.Header, signedHeaders []string, payloadHash string) string {
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	if payloadHash == "" {
		payloadHash = UnsignedPayload
	}
	var b strings.Builder
	b.WriteString(method)
	b.WriteByte('\n')
	b.WriteString(canonicalURI)
	b.WriteByte('\n')
	b.WriteString(canonicalQuery)
	b.WriteByte('\n')
	for _, name := range signedHeaders {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(canonicalHeaderValue(headers, name))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(strings.Join(signedHeaders, ";"))
	b.WriteByte('\n')
	b.WriteString(payloadHash)
	return b.String()
}

// StringToSign 返回待签字符串。
func (s *SigV4) StringToSign(amzDate, scope, canonicalRequest string) string {
	return "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
}

// Signature 用派生签名密钥对 sts 求 HMAC。
func (s *SigV4) Signature(day, sts string) string {
	key := s.signingKey(day)
	return hex.EncodeToString(hmacSHA256(key, []byte(sts)))
}

func (s *SigV4) signingKey(day string) []byte {
	k := hmacSHA256([]byte("AWS4"+s.SecretKey), []byte(day))
	k = hmacSHA256(k, []byte(s.Region))
	k = hmacSHA256(k, []byte(s.Service))
	return hmacSHA256(k, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// signableHeaders 返回要签的 header 名（小写、排序、必含 host）。
// 只签 x-amz-* / content-type / content-md5，避免把 User-Agent 之类
// 由 net/http 动态补的 header 拽进签名。
func signableHeaders(h http.Header) []string {
	names := []string{"host"}
	for k := range h {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "authorization" {
			continue
		}
		if lk == "content-type" || lk == "content-md5" || strings.HasPrefix(lk, "x-amz-") {
			names = append(names, lk)
		}
	}
	sort.Strings(names)
	out := names[:0]
	for i, n := range names {
		if i > 0 && names[i-1] == n {
			continue
		}
		out = append(out, n)
	}
	return out
}

func canonicalHeaderValue(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) == 0 {
		return ""
	}
	joined := strings.Join(values, ",")
	return strings.Join(strings.Fields(joined), " ")
}

// canonicalQueryString 按 AWS 规则排序并重新编码 query。
func canonicalQueryString(values url.Values) string {
	if len(values) == 0 {
		return ""
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	first := true
	for _, k := range keys {
		vals := append([]string(nil), values[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			if !first {
				b.WriteByte('&')
			}
			first = false
			b.WriteString(uriEncode(k, true))
			b.WriteByte('=')
			b.WriteString(uriEncode(v, true))
		}
	}
	return b.String()
}

// uriEncode 按 RFC 3986 编码（AWS 规范：除 A-Z a-z 0-9 - _ . ~ 外全部百分号编码）。
func uriEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		case c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

// escapePath 对 S3 key 逐段编码，保留分隔用的 "/"。
func escapePath(p string) string {
	if p == "" {
		return "/"
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = uriEncode(s, false)
	}
	out := strings.Join(segs, "/")
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	return out
}

// mustParseURL 只在驱动构造时使用。
func mustParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: endpoint 非法: %v", ErrInvalid, err)
	}
	return u, nil
}
