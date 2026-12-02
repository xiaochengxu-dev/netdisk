// GB18030 → UTF-8 解码。
//
// 纯 stdlib 没有 GB18030 编解码器，而「打开一个 Windows 上存的 .txt」是最常见的
// 需求，所以这里自带一份完整映射（见 gb18030_table.go，由字节码表 + 分段线性
// 区间压缩而成）。
//
// 解码是「整体成功或整体失败」：任意一个非法序列就返回 false，由调用方回 EINVAL。
// 这样不会把半个乱码文本吐给前端。
package api

import "strings"

// decodeGB18030 把 GB18030 字节流转成 UTF-8 字符串。
// 失败（非法序列/截断）时返回 false。
func decodeGB18030(data []byte) (string, bool) {
	var b strings.Builder
	b.Grow(len(data) * 3 / 2)
	for i := 0; i < len(data); {
		c := data[i]
		switch {
		case c < 0x80:
			b.WriteByte(c)
			i++
		case c == 0x80:
			return "", false
		case c >= 0x81 && c <= 0xFE:
			if i+1 >= len(data) {
				return "", false
			}
			n := data[i+1]
			switch {
			case (n >= 0x40 && n <= 0x7E) || (n >= 0x80 && n <= 0xFE):
				r := gb18030TwoByteRune(c, n)
				if r == 0 {
					return "", false
				}
				b.WriteRune(r)
				i += 2
			case n >= 0x30 && n <= 0x39:
				if i+3 >= len(data) {
					return "", false
				}
				c3, c4 := data[i+2], data[i+3]
				if c3 < 0x81 || c3 > 0xFE || c4 < 0x30 || c4 > 0x39 {
					return "", false
				}
				r, ok := gb18030FourByteRune(c, n, c3, c4)
				if !ok {
					return "", false
				}
				b.WriteRune(r)
				i += 4
			default:
				return "", false
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// gb18030TwoByteRune 查双字节表；0 表示未定义。
func gb18030TwoByteRune(lead, trail byte) rune {
	li := int(lead) - 0x81
	var ti int
	switch {
	case trail >= 0x40 && trail <= 0x7E:
		ti = int(trail) - 0x40
	case trail >= 0x80 && trail <= 0xFE:
		ti = int(trail) - 0x80 + 63
	default:
		return 0
	}
	idx := li*190 + ti
	if idx < 0 || idx >= len(gb18030TwoByte) {
		return 0
	}
	return rune(gb18030TwoByte[idx])
}

// gb18030FourByteRune 按线性区间表查四字节码位。
func gb18030FourByteRune(b1, b2, b3, b4 byte) (rune, bool) {
	idx := (uint32(b1)-0x81)*10*126*10 + (uint32(b2)-0x30)*126*10 + (uint32(b3)-0x81)*10 + (uint32(b4)-0x30)
	// 二分找最后一个起点 ≤ idx 的区间。
	lo, hi := 0, len(gb18030FourByteRanges)-1
	best := -1
	for lo <= hi {
		mid := (lo + hi) / 2
		if gb18030FourByteRanges[mid][0] <= idx {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best < 0 {
		return 0, false
	}
	base := gb18030FourByteRanges[best]
	if best+1 < len(gb18030FourByteRanges) && idx >= gb18030FourByteRanges[best+1][0] {
		return 0, false
	}
	r := base[1] + (idx - base[0])
	if r > 0x10FFFF || (r >= 0xD800 && r <= 0xDFFF) {
		return 0, false
	}
	return rune(r), true
}
