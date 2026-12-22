package chat

import (
	"strconv"
	"strings"
	"testing"
)

func TestModelCapabilityCSVLimitsAndPhysicalRowNumbers(t *testing.T) {
	header := strings.Join(modelCapabilityCSVColumns, ",") + "\n"
	var many strings.Builder
	many.WriteString(header)
	for i := range modelCapabilityCSVMaxRows + 1 {
		many.WriteString("model-" + strconv.Itoa(i) + ",名称,,64000,,,,\n")
	}
	for _, tc := range []struct{ text, want string }{
		{strings.Repeat("a", ModelCapabilityCSVMaxBytes+1), "2 MiB"},
		{many.String(), "1000 条"},
		{header + "m1,\"多\n行名称\",,64000,,,,\n\nm2,模型,,NaN,,,,\n", "第 5 行"},
		{header + "m,\xff,,64000,,,,\n", "UTF-8"},
		{header + "m,模型,,64000,70000,,,\n", "输出预算"},
	} {
		if _, err := parseModelCapabilityCSV(tc.text); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want error containing %q, got %v", tc.want, err)
		}
	}
}
