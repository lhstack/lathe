package clipboard

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"lathe/internal/config"
)

func TestClipboardBitmapURL(t *testing.T) {
	for _, test := range []struct {
		name                  string
		header, depth         int
		topDown, masks, alpha bool
	}{
		{"DIB padded RGB", 40, 24, false, false, false},
		{"DIB BGRX", 40, 32, false, false, false},
		{"DIB bitfields", 40, 32, true, true, false},
		{"V5 without alpha mask", 124, 32, true, true, false},
		{"V5 with alpha mask", 124, 32, true, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dib := testHeader(test.header, test.depth)
			le := binary.LittleEndian
			if test.topDown {
				le.PutUint32(dib[8:], 0xfffffffe) // -2
			}
			if test.masks {
				if test.header == 40 {
					dib = append(dib, make([]byte, 12)...)
				}
				le.PutUint32(dib[16:], 3)
				le.PutUint32(dib[40:], 0xff0000)
				le.PutUint32(dib[44:], 0xff00)
				le.PutUint32(dib[48:], 0xff)
			}
			red, blue := []byte{0, 0, 255, 0}, []byte{255, 0, 0, 0}
			wantAlpha := uint8(255)
			if test.alpha {
				le.PutUint32(dib[52:], 0xff000000)
				red[3], blue[3], wantAlpha = 128, 255, 128
			}
			if !test.topDown {
				red, blue = blue, red
			}
			url, err := bitmapURL(append(append(dib, red...), blue...))
			if err != nil {
				t.Fatal(err)
			}
			payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, "data:image/png;base64,"))
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			if got := color.NRGBAModel.Convert(img.At(0, 0)); got != (color.NRGBA{R: 255, A: wantAlpha}) {
				t.Fatalf("unexpected top pixel: %v", got)
			}
			if got := color.NRGBAModel.Convert(img.At(0, 1)); got != (color.NRGBA{B: 255, A: 255}) {
				t.Fatalf("unexpected bottom pixel: %v", got)
			}
		})
	}
}

func TestClipboardRejectsInvalidBitmap(t *testing.T) {
	huge := testHeader(40, 32)
	binary.LittleEndian.PutUint32(huge[4:], 1<<30)
	for _, dib := range [][]byte{nil, make([]byte, 40), testHeader(40, 32), huge} {
		if _, err := bitmapURL(dib); err == nil {
			t.Fatal("invalid bitmap accepted")
		}
	}
	var out limitedPNG
	if _, err := out.Write(make([]byte, config.MaxAttachmentBytes+1)); err == nil {
		t.Fatal("oversize PNG accepted")
	}
}

func testHeader(size, depth int) []byte {
	dib := make([]byte, size)
	le := binary.LittleEndian
	le.PutUint32(dib, uint32(size))
	le.PutUint32(dib[4:], 1)
	le.PutUint32(dib[8:], 2)
	le.PutUint16(dib[12:], 1)
	le.PutUint16(dib[14:], uint16(depth))
	return dib
}
