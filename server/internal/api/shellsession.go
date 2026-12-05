// 壳会话（XShell v0.7）：壳用它每次启动新生成的 Ed25519 密钥签一张 60 秒票据，
// 放在 `X-Shell-Session` 头里随转发请求送到插件。
//
// 验签通过 = 「这条请求是本 App 经壳转发来的、单用户已登录」，于是不必再要求用户设访问密码。
// 契约见 XShell 仓 `docs/xshell-v0.7-插件会话.md`；Rust 侧实现在 `src/svcsession.rs`，
// 两边共用一条固定测试向量（见 shellsession_test.go）。
//
// 它**不是**数据保密方案：同一 Windows 用户下的进程仍可直读本插件的数据目录；
// 它要挡的是「本机随便一个程序通过 loopback HTTP 接口操作云匣」。
package api

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	// shellSessionHeader 是壳注入的请求头（只对声明了 auth:"shell" 的服务）。
	shellSessionHeader = "X-Shell-Session"
	// shellSessionDomain 是签名域分隔，必须与壳侧逐字节一致。
	shellSessionDomain = "XSHELL-SVC-SESSION\x00v1."
	// shellSessionSkew 容忍壳与插件的时钟偏差。
	shellSessionSkew = 5 * time.Second
	// shellSessionTTLMax 票据自身声明的有效期上限：超过就不认（防止壳侧配置写错）。
	shellSessionTTLMax = 5 * time.Minute
)

// shellTicket 是票据 payload（键序无关，验签用的是收到的原始字节）。
type shellTicket struct {
	V      int    `json:"v"`
	App    string `json:"app"`
	Svc    string `json:"svc"`
	Origin string `json:"origin"`
	Iat    int64  `json:"iat"`
	Exp    int64  `json:"exp"`
	Nonce  string `json:"nonce"`
}

// decodeShellPubKey 解析壳给的环境变量（base64url，无 padding，32 字节）。
// 空串 = 没有壳会话（老壳 / 未声明 auth:"shell"）→ 返回 nil，调用方维持密码模式。
func decodeShellPubKey(raw string) (ed25519.PublicKey, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("壳公钥不是合法的 base64url：%w", err)
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("壳公钥必须是 %d 字节（收到 %d）", ed25519.PublicKeySize, len(b))
	}
	return ed25519.PublicKey(b), nil
}

// verifyShellTicket 校验票据；返回解析后的 payload 或错误。
func verifyShellTicket(pub ed25519.PublicKey, svcID, ticket string, now time.Time) (*shellTicket, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("没有可用的壳公钥")
	}
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return nil, errors.New("没有现场票据")
	}
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 || parts[0] != "v1" {
		return nil, errors.New("票据格式不对")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("票据签名不是合法的 base64url(sig64)")
	}
	msg := append([]byte(shellSessionDomain), parts[1]...)
	if !ed25519.Verify(pub, msg, sig) {
		return nil, errors.New("票据签名校验失败")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("票据 payload 不是合法的 base64url")
	}
	var t shellTicket
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("票据 payload 不是 JSON：%w", err)
	}
	if t.V != 1 {
		return nil, fmt.Errorf("票据版本不支持：%d", t.V)
	}
	if svcID == "" {
		return nil, errors.New("没配置 service id，拒绝认票据")
	}
	if t.Svc != svcID {
		return nil, fmt.Errorf("票据不是给这个服务的（%q，本机是 %q）", t.Svc, svcID)
	}
	if strings.TrimSpace(t.Origin) == "" {
		return nil, errors.New("票据缺少 origin")
	}
	if t.Exp <= t.Iat || time.Duration(t.Exp-t.Iat)*time.Second > shellSessionTTLMax {
		return nil, errors.New("票据有效期不合理")
	}
	if now.Before(time.Unix(t.Iat, 0).Add(-shellSessionSkew)) {
		return nil, errors.New("票据还没生效")
	}
	if now.After(time.Unix(t.Exp, 0).Add(shellSessionSkew)) {
		return nil, errors.New("票据已过期")
	}
	return &t, nil
}

// shellSessionTrusted 判断当前请求是否带着壳现场票据。
// 没配公钥（老壳/未声明）→ false，一切照旧。
func (s *Server) shellSessionTrusted(r *http.Request) bool {
	if len(s.shellPub) == 0 {
		return false
	}
	_, err := verifyShellTicket(s.shellPub, s.shellSvcID, r.Header.Get(shellSessionHeader), s.now())
	return err == nil
}
