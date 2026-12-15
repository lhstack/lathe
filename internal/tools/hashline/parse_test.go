package hashline

import (
	"strings"
	"testing"
)

// TestParseRangePutAndGapInsert 守主路径语法。
func TestParseRangePutAndGapInsert(t *testing.T) {
	parsed, err := ParseOps("PUT 2.=3:\n+new two\n+new three\nPUT >$:\n+tail\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(parsed.Ops) != 2 {
		t.Fatalf("ops = %d, want 2", len(parsed.Ops))
	}
	first := parsed.Ops[0]
	if first.Locator.Kind != LocatorRange || first.Locator.Start != 2 || first.Locator.End != 3 {
		t.Fatalf("locator = %+v", first.Locator)
	}
	if len(first.Body) != 2 || first.Body[0] != "new two" {
		t.Fatalf("body = %q", first.Body)
	}
	if parsed.Ops[1].Locator.Kind != LocatorEnd {
		t.Fatalf("locator = %+v", parsed.Ops[1].Locator)
	}
}

// TestParseRejectsMinusRowsAndEmptyPut 守「没有 -old 行、空 PUT 不是删除」。
func TestParseRejectsMinusRowsAndEmptyPut(t *testing.T) {
	cases := []struct {
		name string
		ops  string
		code string
	}{
		{"减号行", "PUT 1.=1:\n-old\n+new\n", CodeParseFailed},
		{"空 PUT", "PUT 1.=1:\n", CodeParseFailed},
		{"无定位符", "PUT 2:\n+new\n", CodeParseFailed},
		{"孤立加号行", "+orphan\n", CodeParseFailed},
		{"CUT 带冒号", "CUT 2.=2:\n", CodeParseFailed},
		{"反向区间", "PUT 3.=1:\n+x\n", CodeRangeInvalid},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			_, err := ParseOps(item.ops)
			if err == nil {
				t.Fatalf("ops %q 应该报错", item.ops)
			}
			if err.Code != item.code {
				t.Fatalf("code = %q, want %q（message: %s）", err.Code, item.code, err.Message)
			}
		})
	}
}

// TestParseExplainsMissingColon 守「错误文本直接说出正确写法」。
func TestParseExplainsMissingColon(t *testing.T) {
	_, err := ParseOps("PUT 48.=48\n+replacement\n")
	if err == nil {
		t.Fatal("缺少冒号应该报错")
	}
	if !strings.Contains(err.Message, "PUT 48.=48:") {
		t.Fatalf("message = %q, want 点明正确写法", err.Message)
	}
}

// TestParseErrorsNameCorrectiveOperation 守语法错误带上修法。
func TestParseErrorsNameCorrectiveOperation(t *testing.T) {
	for _, ops := range []string{
		"PUT 2.=2:\n",
		"@@ -1,2 +1,2 @@\n",
		"### Heading\n",
		"CUT 2.=2:\n",
		"+orphan\n",
	} {
		_, err := ParseOps(ops)
		if err == nil {
			t.Fatalf("ops %q 应该报错", ops)
		}
		if !strings.Contains(err.Message, "PUT") && !strings.Contains(err.Message, "CUT") {
			t.Fatalf("message = %q, want 点明 PUT/CUT", err.Message)
		}
	}
}

// TestParseOptionalHeaderAndRegister 守 `[path#TAG]` 头与寄存器。
func TestParseOptionalHeaderAndRegister(t *testing.T) {
	parsed, err := ParseOps("[src/a.go#AB12]\nCUT 4.=5 @fn\nPUT <1 @fn\nREM\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.HeaderPath != "src/a.go" || parsed.HeaderTag != "AB12" {
		t.Fatalf("header = %q/%q", parsed.HeaderPath, parsed.HeaderTag)
	}
	if parsed.Ops[0].Kind != OpCut || parsed.Ops[0].Register != "fn" {
		t.Fatalf("op = %+v", parsed.Ops[0])
	}
	if parsed.Ops[1].Kind != OpPut || parsed.Ops[1].Register != "fn" {
		t.Fatalf("op = %+v", parsed.Ops[1])
	}
	if parsed.Ops[2].Kind != OpRem {
		t.Fatalf("op = %+v", parsed.Ops[2])
	}
}

// TestParseRejectsBodyUnderRegisterPaste 守「寄存器粘贴不吃 body」。
func TestParseRejectsBodyUnderRegisterPaste(t *testing.T) {
	_, err := ParseOps("PUT <1 @fn:\n+x\n")
	if err == nil {
		t.Fatal("寄存器粘贴带 body 应该报错")
	}
	if !strings.Contains(err.Message, "寄存器") && !strings.Contains(err.Message, "冒号") {
		t.Fatalf("message = %q", err.Message)
	}
}

// TestParseRejectsOversizedPayload 守载荷上限。
func TestParseRejectsOversizedPayload(t *testing.T) {
	huge := "PUT 1.=1:\n+" + strings.Repeat("a", MaxOpsBytes) + "\n"
	if _, err := ParseOps(huge); err == nil {
		t.Fatal("超过字节上限应该报错")
	}
}
