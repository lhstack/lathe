package hashline

import "testing"

// TestTagIsFourUppercaseHexAndStable 钉住指纹的形状与稳定性。
func TestTagIsFourUppercaseHexAndStable(t *testing.T) {
	tag := TagOfText("hello\n")
	if len(tag) != 4 {
		t.Fatalf("tag = %q, want 4 字符", tag)
	}
	for _, item := range []byte(tag) {
		if !(item >= '0' && item <= '9') && !(item >= 'A' && item <= 'F') {
			t.Fatalf("tag = %q, want 大写十六进制", tag)
		}
	}
	if tag != TagOfText("hello\n") {
		t.Fatal("同一内容必须算出同一个 tag")
	}
	if tag == TagOfText("hello") {
		t.Fatal("终止换行必须参与哈希")
	}
}

// TestTagIgnoresTrailingWhitespaceAndCRLF 守「盘上字节与屏幕内容算同一个 tag」。
func TestTagIgnoresTrailingWhitespaceAndCRLF(t *testing.T) {
	lf := TagOfText("a  \nb\t\n")
	crlf := TagOfText(NormalizeFile([]byte("a  \r\nb\t\r\n")).Text)
	if lf != crlf {
		t.Fatalf("crlf tag = %q, lf tag = %q，两者应相同", crlf, lf)
	}
	if lf != TagOfText("a\nb\n") {
		t.Fatal("行尾空白不应影响 tag")
	}
}

// TestBOMIsStrippedForTagAndRestoredOnEncode 守编码往返。
func TestBOMIsStrippedForTagAndRestoredOnEncode(t *testing.T) {
	raw := append(append([]byte{}, utf8BOM...), []byte("hi\n")...)
	file := NormalizeFile(raw)
	if !file.BOM {
		t.Fatal("应识别 UTF-8 BOM")
	}
	if file.Text != "hi\n" {
		t.Fatalf("text = %q, want hi\\n", file.Text)
	}
	if TagOfText(file.Text) != TagOfText("hi\n") {
		t.Fatal("BOM 不应参与 tag")
	}
	if encoded := EncodeBytes(file); string(encoded) != string(raw) {
		t.Fatalf("encode = %q, want %q", encoded, raw)
	}
}

// TestUTF16IsDecodedBeforeBinaryCheck 守 PowerShell 日志不被误判成二进制。
func TestUTF16IsDecodedBeforeBinaryCheck(t *testing.T) {
	file := NormalizedFile{Text: "日志内容\n", UTF16: boolPtr(true)}
	raw := EncodeBytes(file)
	if LooksBinary(raw) {
		t.Fatal("带 BOM 的 UTF-16 不是二进制")
	}
	decoded := NormalizeFile(raw)
	if decoded.Text != "日志内容\n" {
		t.Fatalf("text = %q", decoded.Text)
	}
}

// TestCRLFRoundTrips 守「改一行不翻转整个文件的换行风格」。
func TestCRLFRoundTrips(t *testing.T) {
	file := NormalizeFile([]byte("a\r\nb\r\n"))
	if file.Ending != LineEndingCRLF {
		t.Fatal("应识别 CRLF")
	}
	if file.Text != "a\nb\n" {
		t.Fatalf("text = %q, want LF 规范化", file.Text)
	}
	file.Text = "a\nB\n"
	if encoded := string(EncodeBytes(file)); encoded != "a\r\nB\r\n" {
		t.Fatalf("encode = %q, want 还原 CRLF", encoded)
	}
}

// TestSplitJoinRoundTripsTrailingNewline 钉住切行与拼回的边界。
func TestSplitJoinRoundTripsTrailingNewline(t *testing.T) {
	if len(SplitLines("")) != 0 {
		t.Fatal("空文件没有行")
	}
	if got := SplitLines("a\nb\n"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("split = %q", got)
	}
	if got := JoinLines([]string{"a", "b"}, true); got != "a\nb\n" {
		t.Fatalf("join = %q", got)
	}
	if got := JoinLines(nil, false); got != "" {
		t.Fatalf("join = %q", got)
	}
}

// TestStripWriteMarkupDropsHeaderAndLineNumbers 守 write 剥粘贴标记。
func TestStripWriteMarkupDropsHeaderAndLineNumbers(t *testing.T) {
	pasted := "[src/main.go#A1B2]\n1:func main() {\n2:\tprintln(\"hi\")\n3:}\n"
	want := "func main() {\n\tprintln(\"hi\")\n}\n"
	if got := StripWriteMarkup(pasted); got != want {
		t.Fatalf("strip = %q, want %q", got, want)
	}
	if got := StripWriteMarkup("plain\ntext\n"); got != "plain\ntext\n" {
		t.Fatalf("strip = %q, want 原样返回", got)
	}
}

// boolPtr 取布尔指针。
func boolPtr(value bool) *bool {
	return &value
}
