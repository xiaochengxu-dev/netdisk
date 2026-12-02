package driver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	vecAccessKey = "AKIDEXAMPLE"
	vecSecretKey = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
)

func vectorTime(t *testing.T, rfc string) func() time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		t.Fatalf("解析测试时间失败: %v", err)
	}
	return func() time.Time { return ts }
}

// TestSigV4GetVanilla 用 AWS 官方测试套件的 get-vanilla 向量断言签名。
// 期望值同时与 Python(hmac) 独立实现对照过。
func TestSigV4GetVanilla(t *testing.T) {
	s := &SigV4{
		AccessKey: vecAccessKey,
		SecretKey: vecSecretKey,
		Region:    "us-east-1",
		Service:   "service",
		Now:       vectorTime(t, "2015-08-30T12:36:00Z"),
	}
	req, err := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if err := s.Sign(req, EmptyPayloadHash); err != nil {
		t.Fatalf("sign: %v", err)
	}
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, " +
		"SignedHeaders=host;x-amz-date, " +
		"Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization 不符\n got: %s\nwant: %s", got, want)
	}
	if req.Header.Get("X-Amz-Date") != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date=%q", req.Header.Get("X-Amz-Date"))
	}
}

// TestSigV4IAMDocExample 用 AWS 文档「创建规范请求 / 计算签名」示例断言
// 规范请求、待签串哈希与最终签名。
func TestSigV4IAMDocExample(t *testing.T) {
	headers := http.Header{}
	headers.Set("Host", "iam.amazonaws.com")
	headers.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	headers.Set("X-Amz-Date", "20150830T123600Z")
	signed := []string{"content-type", "host", "x-amz-date"}

	canonical := BuildCanonicalRequest(
		http.MethodGet, "/", "Action=ListUsers&Version=2010-05-08",
		headers, signed, EmptyPayloadHash,
	)
	wantCanonical := "GET\n" +
		"/\n" +
		"Action=ListUsers&Version=2010-05-08\n" +
		"content-type:application/x-www-form-urlencoded; charset=utf-8\n" +
		"host:iam.amazonaws.com\n" +
		"x-amz-date:20150830T123600Z\n" +
		"\n" +
		"content-type;host;x-amz-date\n" +
		EmptyPayloadHash
	if canonical != wantCanonical {
		t.Fatalf("规范请求不符\n got:\n%s\nwant:\n%s", canonical, wantCanonical)
	}
	if got := sha256Hex([]byte(canonical)); got != "f536975d06c0309214f805bb90ccff089219ecd68b2577efef23edd43b7e1a59" {
		t.Fatalf("规范请求哈希不符: %s", got)
	}

	s := &SigV4{AccessKey: vecAccessKey, SecretKey: vecSecretKey, Region: "us-east-1", Service: "iam"}
	sts := s.StringToSign("20150830T123600Z", "20150830/us-east-1/iam/aws4_request", canonical)
	if !strings.Contains(sts, "f536975d06c0309214f805bb90ccff089219ecd68b2577efef23edd43b7e1a59") {
		t.Fatalf("待签串哈希不对: %s", sts)
	}
	if got := s.Signature("20150830", sts); got != "5d672d79c15b13162d9279b0855cfba6789a8edb4c82c400e06b5924a6f2b5d7" {
		t.Fatalf("签名不符: %s", got)
	}
}

// TestSigV4UnsignedPayload 断言 UNSIGNED-PAYLOAD 进入规范请求并被签名。
// 期望签名由独立的 Python(hmac) 实现算出。
func TestSigV4UnsignedPayload(t *testing.T) {
	s := &SigV4{
		AccessKey: vecAccessKey,
		SecretKey: vecSecretKey,
		Region:    "us-east-1",
		Service:   "s3",
		Now:       vectorTime(t, "2026-12-02T00:00:00Z"),
	}
	raw := "http://127.0.0.1:18333/xdrive/docs/%E6%8A%A5%E5%91%8A.txt"
	req, err := http.NewRequest(http.MethodPut, raw, strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Amz-Content-Sha256", UnsignedPayload)
	if err := s.Sign(req, UnsignedPayload); err != nil {
		t.Fatalf("sign: %v", err)
	}
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261202/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;x-amz-content-sha256;x-amz-date, " +
		"Signature=ef032834beec1bb27b3dc9783e693c88a4c9978c1b7cd658c14c4afc7da20d69"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("UNSIGNED-PAYLOAD 签名不符\n got: %s\nwant: %s", got, want)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "x-amz-content-sha256") {
		t.Fatalf("SignedHeaders 必须包含 x-amz-content-sha256")
	}
}

// TestSigV4QueryCanonicalization 断言 query 排序 + RFC3986 编码（中文/空格/斜杠）。
func TestSigV4QueryCanonicalization(t *testing.T) {
	q := url.Values{}
	q.Set("prefix", "docs/报告 2026/")
	q.Set("list-type", "2")
	q.Set("delimiter", "/")
	want := "delimiter=%2F&list-type=2&prefix=docs%2F%E6%8A%A5%E5%91%8A%202026%2F"
	if got := canonicalQueryString(q); got != want {
		t.Fatalf("canonical query=%q want=%q", got, want)
	}

	s := &SigV4{
		AccessKey: vecAccessKey,
		SecretKey: vecSecretKey,
		Region:    "us-east-1",
		Service:   "s3",
		Now:       vectorTime(t, "2026-12-02T01:02:03Z"),
	}
	raw := "http://127.0.0.1:18333/xdrive?list-type=2&prefix=docs%2F%E6%8A%A5%E5%91%8A%202026%2F&delimiter=%2F"
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Amz-Content-Sha256", UnsignedPayload)
	if err := s.Sign(req, UnsignedPayload); err != nil {
		t.Fatalf("sign: %v", err)
	}
	wantAuth := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261202/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;x-amz-content-sha256;x-amz-date, " +
		"Signature=5e335aa89049064e8515a9cf157589620001b647d3081846cd1ddea617e9e078"
	if got := req.Header.Get("Authorization"); got != wantAuth {
		t.Fatalf("带 query 的签名不符\n got: %s\nwant: %s", got, wantAuth)
	}
	// 签名后 RawQuery 必须被归一化成规范形式，保证线上字节与签名一致。
	if req.URL.RawQuery != want {
		t.Fatalf("RawQuery=%q want=%q", req.URL.RawQuery, want)
	}
}

// TestSigV4MissingCredentials 断言缺凭据时明确失败（不静默发未签名请求）。
func TestSigV4MissingCredentials(t *testing.T) {
	s := &SigV4{Region: "us-east-1", Service: "s3"}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:18333/xdrive", nil)
	if err := s.Sign(req, UnsignedPayload); err == nil {
		t.Fatalf("缺凭据应报错")
	}
}
