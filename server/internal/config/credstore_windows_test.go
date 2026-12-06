//go:build windows

package config

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func utf16le(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u)*2)
	for _, v := range u {
		var buf [2]byte
		binary.LittleEndian.PutUint16(buf[:], v)
		out = append(out, buf[0], buf[1])
	}
	return out
}

func TestDecodeCredBlob(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want string
	}{
		{"裸 UTF-8（本机 COS 凭据的存法）", []byte("AKIDxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"), "AKIDxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"},
		{"裸 UTF-8 32 字节", []byte("0123456789abcdef0123456789abcdef"), "0123456789abcdef0123456789abcdef"},
		{"UTF-16LE", utf16le("AKIDabc"), "AKIDabc"},
		{"UTF-16LE 带结尾 NUL", utf16le("sk\x00"), "sk"},
		{"空", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := decodeCredBlob(c.in); got != c.want {
				t.Fatalf("decodeCredBlob(%q) = %q，期望 %q", c.in, got, c.want)
			}
		})
	}
}

func TestLooksUTF16LE(t *testing.T) {
	if looksUTF16LE([]byte("ABCD")) {
		t.Fatal("普通 ASCII 不能被判成 UTF-16LE")
	}
	if !looksUTF16LE(utf16le("ABCD")) {
		t.Fatal("UTF-16LE 应被识别")
	}
	if looksUTF16LE([]byte("abc")) {
		t.Fatal("奇数长度不可能是 UTF-16LE")
	}
}
