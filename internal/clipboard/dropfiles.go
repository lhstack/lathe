package clipboard

import (
	"encoding/binary"
	"unicode/utf16"
)

// fileDropData 编码 Windows DROPFILES：20 字节固定头，后接双 NUL 结尾的 UTF-16 文件列表。
func fileDropData(abs string) []byte {
	const header = 20
	path := utf16.Encode([]rune(abs))
	data := make([]byte, header+2*(len(path)+2))
	binary.LittleEndian.PutUint32(data, header) // pFiles
	binary.LittleEndian.PutUint32(data[16:], 1) // fWide
	for i, unit := range path {
		binary.LittleEndian.PutUint16(data[header+2*i:], unit)
	}
	return data
}
