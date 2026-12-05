package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 跨语言测试向量：XShell 仓 `src/svcsession.rs::cross_language_vector` 生成同一串东西。
// 任何一边改了签名域、编码或字段，这条测试就会红——它守的是「两边逐字节一致」。
const (
	vectorPubKey = "6kpsY-KcUgq-9VB7Ey7F-ZVHdq6-vnuSQh7qaRRG0iw"
	vectorTicket = "v1.eyJhcHAiOiI4NTc5Yzc2OGQ1ODZhMThjIiwiZXhwIjoxNzk2NTAwMDYwLCJpYXQiOjE3OTY1MDAwMDAsIm5vbmNlIjoiYWFhYWFhYWFhYWFhYWFhYSIsIm9yaWdpbiI6Imh0dHBzOi8vbmV0ZGlzay54aWFvY2hlbmd4dS5kZXYiLCJzdmMiOiJ4ZHJpdmUiLCJ2IjoxfQ.imqTd6ZsEhBkiO8b7Y4BMLhXIwInF1tITyEurstS9E2pHvyyJIUA0TUUAgHdUkIIn7BnZuu_K_sbb6V8XpPpCg"
	// 向量票据的 iat / exp 分别是 1796500000 / 1796500060。
	vectorIat = 1796500000
)

func vectorTime(delta int64) time.Time { return time.Unix(vectorIat+delta, 0) }

func TestShellTicketCrossLanguageVector(t *testing.T) {
	pub, err := decodeShellPubKey(vectorPubKey)
	if err != nil {
		t.Fatalf("解码向量公钥失败：%v", err)
	}
	tk, err := verifyShellTicket(pub, "xdrive", vectorTicket, vectorTime(30))
	if err != nil {
		t.Fatalf("向量票据必须验签通过：%v", err)
	}
	if tk.Svc != "xdrive" || tk.App != "8579c768d586a18c" {
		t.Fatalf("payload 字段不对：%+v", tk)
	}
	if tk.Origin != "https://netdisk.xiaochengxu.dev" {
		t.Fatalf("origin 不对：%q", tk.Origin)
	}
	if tk.Nonce != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("nonce 不对：%q", tk.Nonce)
	}
}

func TestShellTicketRejectsTampering(t *testing.T) {
	pub, _ := decodeShellPubKey(vectorPubKey)
	parts := strings.Split(vectorTicket, ".")
	if len(parts) != 3 {
		t.Fatalf("向量票据格式变了")
	}

	// 1) 改 payload 一个字符（签名的原文变了）
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	raw[len(raw)/2] ^= 0x01
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw) + "." + parts[2]
	if _, err := verifyShellTicket(pub, "xdrive", tampered, vectorTime(30)); err == nil {
		t.Fatal("载荷被改后必须验签失败")
	}

	// 2) 换服务 id
	if _, err := verifyShellTicket(pub, "其他服务", vectorTicket, vectorTime(30)); err == nil {
		t.Fatal("票据 svc 不匹配时必须拒绝")
	}

	// 2b) 没配 service id（只给了公钥）→ 一律拒绝，不猜
	if _, err := verifyShellTicket(pub, "", vectorTicket, vectorTime(30)); err == nil {
		t.Fatal("没有 service id 时必须拒绝")
	}

	// 3) 换一把公钥（模拟别的壳实例）
	other := ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)
	if _, err := verifyShellTicket(other, "xdrive", vectorTicket, vectorTime(30)); err == nil {
		t.Fatal("换公钥必须验签失败")
	}

	// 4) 过期 / 还没生效（±5s 之外）
	if _, err := verifyShellTicket(pub, "xdrive", vectorTicket, vectorTime(60+6)); err == nil {
		t.Fatal("过期票据必须拒绝")
	}
	if _, err := verifyShellTicket(pub, "xdrive", vectorTicket, vectorTime(-6)); err == nil {
		t.Fatal("未来票据必须拒绝")
	}

	// 5) 畸形
	for _, bad := range []string{"", "v1", "v2.x.y", "v1.notbase64.zzz", "v1." + parts[1] + ".zzz"} {
		if _, err := verifyShellTicket(pub, "xdrive", bad, vectorTime(30)); err == nil {
			t.Fatalf("畸形票据必须拒绝：%q", bad)
		}
	}
}

func TestShellSessionTrustedOnRequest(t *testing.T) {
	pub, _ := decodeShellPubKey(vectorPubKey)

	// 没配公钥（老壳 / 未声明 auth:"shell"）→ 永远不信任。
	off := &Server{}
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.Header.Set(shellSessionHeader, vectorTicket)
	if off.shellSessionTrusted(r) {
		t.Fatal("没有公钥时不能信任壳票据")
	}

	on := &Server{
		shellPub:   pub,
		shellSvcID: "xdrive",
		now:        func() time.Time { return vectorTime(30) },
	}
	if !on.shellSessionTrusted(r) {
		t.Fatal("带有效票据时必须信任")
	}

	// 没有票据 → 不信任（回到密码/会话流程）。
	plain := httptest.NewRequest("GET", "/api/me", nil)
	if on.shellSessionTrusted(plain) {
		t.Fatal("没有票据时不能信任")
	}

	// 页面伪造的票据（乱写）→ 不信任。
	fake := httptest.NewRequest("GET", "/api/me", nil)
	fake.Header.Set(shellSessionHeader, "v1."+strings.Split(vectorTicket, ".")[1]+".AAAA")
	if on.shellSessionTrusted(fake) {
		t.Fatal("伪造签名不能被信任")
	}
}

func TestDecodeShellPubKey(t *testing.T) {
	if p, err := decodeShellPubKey(""); p != nil || err != nil {
		t.Fatalf("空值应返回 nil,nil（维持密码模式）：%v %v", p, err)
	}
	if _, err := decodeShellPubKey("not-base64!!"); err == nil {
		t.Fatal("非法 base64 必须报错")
	}
	short := base64.RawURLEncoding.EncodeToString([]byte("short"))
	if _, err := decodeShellPubKey(short); err == nil {
		t.Fatal("长度不对必须报错")
	}
}

// healthz 的语义：经壳认证的请求不再是「首次使用」，页面因此不会再弹设密码页。
func TestHealthzReportsTrusted(t *testing.T) {
	pub, _ := decodeShellPubKey(vectorPubKey)
	s := &Server{
		shellPub:   pub,
		shellSvcID: "xdrive",
		now:        func() time.Time { return vectorTime(30) },
		started:    vectorTime(0),
		version:    "test",
	}
	// handleHealthz 依赖 drv/auth，这里只验证 trusted 判定的输入输出关系（其余字段由其它测试覆盖）。
	r := httptest.NewRequest("GET", "/api/healthz", nil)
	r.Header.Set(shellSessionHeader, vectorTicket)
	if !s.shellSessionTrusted(r) {
		t.Fatal("带票据的 healthz 请求应判为 trusted")
	}
	payload := map[string]any{"trusted": s.shellSessionTrusted(r)}
	b, _ := json.Marshal(payload)
	if !strings.Contains(string(b), `"trusted":true`) {
		t.Fatalf("trusted 字段编码异常：%s", b)
	}
}
