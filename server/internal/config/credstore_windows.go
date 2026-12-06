//go:build windows

package config

import (
	"fmt"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// CRED_TYPE_GENERIC：通用凭据（Windows 凭据管理器 → "Windows 凭据" 列表）。
const credTypeGeneric = 1

// credential 对应 Win32 的 CREDENTIALW（只声明用得到的字段，布局必须一致）。
type credential struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

// readGenericCredential 用 CredReadW 读一条通用凭据，返回（用户名，密码）。
//
// 只读系统凭据库本身：不读 `D:\xiaozhai.dev\qcloud\cred\`、不复制、不打印。
func readGenericCredential(target string) (string, string, error) {
	advapi := syscall.NewLazyDLL("advapi32.dll")
	credRead := advapi.NewProc("CredReadW")
	credFree := advapi.NewProc("CredFree")

	name, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return "", "", err
	}
	var cred *credential
	r, _, callErr := credRead.Call(
		uintptr(unsafe.Pointer(name)),
		credTypeGeneric,
		0, // 保留位必须为 0
		uintptr(unsafe.Pointer(&cred)),
	)
	if r == 0 {
		if callErr == nil {
			callErr = syscall.EINVAL
		}
		return "", "", fmt.Errorf("CredReadW 失败：%v", callErr)
	}
	defer credFree.Call(uintptr(unsafe.Pointer(cred)))

	var blob []byte
	if cred.CredentialBlobSize > 0 && cred.CredentialBlob != nil {
		blob = unsafe.Slice(cred.CredentialBlob, int(cred.CredentialBlobSize))
	}
	return utf16PtrToString(cred.UserName), decodeCredBlob(blob), nil
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var out []uint16
	for ptr := unsafe.Pointer(p); ; ptr = unsafe.Add(ptr, 2) {
		v := *(*uint16)(ptr)
		if v == 0 {
			break
		}
		out = append(out, v)
	}
	return string(utf16.Decode(out))
}

// decodeCredBlob：凭据体可能是**裸 UTF-8**（大多数工具，含本机的 cos-secret-id/-key：
// 36 / 32 字节），也可能是 UTF-16LE（PowerShell 的 SecureString 路线）。
//
// 不能「先按 UTF-16 解、失败再试 UTF-8」：ASCII 密钥长度恰好是偶数，会被 UTF-16 解成乱码
// 却不报错（2026-12-06 实测：COS 直接回 InvalidAccessKeyId）。这里用「奇数位是否大面积是 0」
// 判断 UTF-16LE，其余一律当原始字节。
func decodeCredBlob(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if looksUTF16LE(b) {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		return strings.TrimRight(string(utf16.Decode(u)), "\x00")
	}
	return strings.TrimRight(string(b), "\x00")
}

// looksUTF16LE：偶数长度，且过半的奇数位是 0（ASCII 文本的 UTF-16LE 特征）。
func looksUTF16LE(b []byte) bool {
	if len(b) < 2 || len(b)%2 != 0 {
		return false
	}
	zeros := 0
	for i := 1; i < len(b); i += 2 {
		if b[i] == 0 {
			zeros++
		}
	}
	return zeros*2 >= len(b)/2
}
