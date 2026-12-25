package clipboard

import (
	"bytes"
	"testing"
)

func TestFileDropData(t *testing.T) {
	// 路径含空格、汉字和代理对。逐字节检查偏移、Unicode 标志和列表终止符。
	got := fileDropData(`C:\音 🎵`)
	want := []byte{
		20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0,
		'C', 0, ':', 0, '\\', 0, 0xf3, 0x97, ' ', 0, 0x3c, 0xd8, 0xb5, 0xdf, 0, 0, 0, 0,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("DROPFILES = %x, want %x", got, want)
	}
}
