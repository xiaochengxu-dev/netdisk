//go:build windows

package config

import (
	"fmt"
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

// decodeCredBlob：凭据体可能是 UTF-16LE（PowerShell 写入的常见形态），也可能是原始 UTF-8。
func decodeCredBlob(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if len(b)%2 == 0 {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		s := string(utf16.Decode(u))
		if s != "" && !containsNUL(s) {
			return s
		}
	}
	return string(b)
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}
