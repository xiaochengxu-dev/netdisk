package api

import "testing"

// TestDecodeGB18030 覆盖常见中文与四字节（emoji）映射。
func TestDecodeGB18030(t *testing.T) {
	cases := []struct {
		in   []byte
		want string
	}{
		{[]byte{0xC4, 0xE3, 0xBA, 0xC3}, "你好"},
		{[]byte{0xD4, 0xC6, 0xCF, 0xBB, 0xCD, 0xF8, 0xC5, 0xCC}, "云匣网盘"},
		{[]byte("plain ascii"), "plain ascii"},
		{[]byte{0x94, 0x39, 0xFC, 0x36}, "😀"}, // GB18030 四字节区
	}
	for _, tc := range cases {
		got, ok := decodeGB18030(tc.in)
		if !ok {
			t.Fatalf("%x 解码失败", tc.in)
		}
		if got != tc.want {
			t.Fatalf("%x 解码=%q want=%q", tc.in, got, tc.want)
		}
	}
}

// TestDecodeGB18030Rejects 覆盖非法/截断序列（必须整体失败）。
func TestDecodeGB18030Rejects(t *testing.T) {
	bad := [][]byte{
		{0x80},
		{0xC4},
		{0xFF, 0xFE},
		{0xC4, 0x20},
		{0x94, 0x39, 0xFC},
		{0x94, 0x39, 0x20, 0x36},
	}
	for _, in := range bad {
		if _, ok := decodeGB18030(in); ok {
			t.Fatalf("%x 应解码失败", in)
		}
	}
}

// TestLooksBinary 覆盖二进制嗅探。
func TestLooksBinary(t *testing.T) {
	if looksBinary([]byte("普通文本 中文")) {
		t.Fatalf("中文文本不应判为二进制")
	}
	if !looksBinary([]byte{'a', 0x00, 'b'}) {
		t.Fatalf("含 NUL 应判为二进制")
	}
	if looksBinary(nil) {
		t.Fatalf("空数据不是二进制")
	}
}

// TestDecodeTextAndBOM 覆盖 UTF-8 BOM 处理与 GB18030 回退。
func TestDecodeTextAndBOM(t *testing.T) {
	text, enc, err := decodeText([]byte{0xEF, 0xBB, 0xBF, 'h', 'i'})
	if err != nil || text != "hi" || enc != "utf-8" {
		t.Fatalf("BOM 处理: text=%q enc=%q err=%v", text, enc, err)
	}
	text, enc, err = decodeText([]byte{0xC4, 0xE3, 0xBA, 0xC3})
	if err != nil || text != "你好" || enc != "gb18030" {
		t.Fatalf("GB18030 回退: text=%q enc=%q err=%v", text, enc, err)
	}
	if _, _, err := decodeText([]byte{0xFF, 0xFE, 0xFF}); err == nil {
		t.Fatalf("既非 UTF-8 也非 GB18030 应报错")
	}
}
