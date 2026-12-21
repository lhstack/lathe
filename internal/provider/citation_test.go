package provider

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
	"lathe/internal/events"
)

func TestCitationStreamPreservesTextAndEnrichesSnapshots(t *testing.T) {
	const id = "turn624875search0"
	const marker = "\ue200cite\ue202" + id + "\ue201"
	var records []events.SearchRecord
	ctx := WithSearchObserver(t.Context(), func(record events.SearchRecord) { records = append(records, record) })
	stream := responseStream{webSearch: true, refs: newWebSources(ctx)}
	consume := func(raw string) string {
		t.Helper()
		var event responses.ResponseStreamEventUnion
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		msg, _, err := stream.consume(event)
		if err != nil {
			t.Fatal(err)
		}
		if msg != nil {
			return msg.Content
		}
		return ""
	}
	for _, chunk := range []string{"中文🌤", "\ue200ci", "te\ue202turn624875", "search0\ue201"} {
		raw := fmt.Sprintf(`{"type":"response.output_text.delta","output_index":2,"content_index":1,"delta":%q}`, chunk)
		if got := consume(raw); got != chunk {
			t.Fatalf("delta changed: %q", got)
		}
	}
	// 相同偏移不能跨文本块绑定。补充标识后应发新快照，不得改变旧快照或重复加来源。
	for _, part := range []int{0, 1, 1} {
		raw := fmt.Sprintf(`{"type":"response.output_text.annotation.added","output_index":2,"content_index":%d,"annotation":{"type":"url_citation","url":"https://example.org/one","start_index":3,"end_index":%d}}`, part, 3+utf8.RuneCountInString(marker))
		if got := consume(raw); got != "" {
			t.Fatalf("annotation changed text: %q", got)
		}
	}
	if len(records) != 2 || records[1].Revision <= records[0].Revision || len(records[0].Citations[0].RefIDs) != 0 ||
		len(records[1].Citations) != 1 || !slices.Equal(records[1].Citations[0].RefIDs, []string{id}) {
		t.Fatalf("snapshots: %+v", records)
	}
}

func TestCitationIDsDoNotDependOnSourceOrder(t *testing.T) {
	const raw = `[{"type":"web_search_call","action":{"type":"search","sources":[{"url":"https://example.org/two","ref_id":"turn1search2"}]}},
	{"type":"message","content":[{"type":"output_text","text":"\ue200cite\ue202turn1search0\ue202turn1search2\ue201","annotations":[
		{"type":"url_citation","url":"https://example.org/unknown","start_index":0,"end_index":32},
		{"type":"url_citation","url":"https://example.org/one","ref_id":"turn1search0"},
		{"type":"url_citation","url":"https://example.org/one","start_index":6,"end_index":17},
		{"type":"url_citation","url":"https://example.org/one","ref_id":"turn1view1"},
		{"type":"url_citation","url":"https://example.org/one","ref_id":"bad-id"},
		{"type":"url_citation","url":"file:///tmp/example","ref_id":"turn1search2"}
	]}]}]`
	var output []responses.ResponseOutputItemUnion
	if err := json.Unmarshal([]byte(raw), &output); err != nil {
		t.Fatal(err)
	}
	var refs webSources
	refs.responses(output)
	if len(refs.Pages) != 1 || !slices.Equal(refs.Pages[0].RefIDs, []string{"turn1search2"}) ||
		len(refs.Citations) != 2 || len(refs.Citations[0].RefIDs) != 0 ||
		!slices.Equal(refs.Citations[1].RefIDs, []string{"turn1search0", "turn1view1"}) {
		t.Fatalf("links: %+v", refs.SearchRecord)
	}
}

func TestChatCitationSpanSplitAcrossChunks(t *testing.T) {
	r := searchReply{protocol: config.ProtocolOpenAIChat}
	for _, raw := range []string{
		`{"choices":[{"delta":{"content":"前\ue200cite\ue202turn1"}}]}`,
		`{"choices":[{"delta":{"content":"view0\ue201后"}}]}`,
		`{"choices":[{"delta":{"annotations":[{"url_citation":{"url":"https://example.org/a","start_index":1,"end_index":17}}]}}]}`,
	} {
		if text, err := r.convert(raw, true); err != nil || text != raw {
			t.Fatalf("chat content changed: %s (%v)", text, err)
		}
	}
	if len(r.refs.Citations) != 1 || !slices.Equal(r.refs.Citations[0].RefIDs, []string{"turn1view0"}) {
		t.Fatalf("chat citation: %+v", r.refs.Citations)
	}
}
