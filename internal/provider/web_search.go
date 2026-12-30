package provider

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/cli"
	"lathe/internal/events"
)

type searchObserverKey struct{}

// WithSearchObserver 只在实际收到原生搜索元数据时通知本轮观察者。
func WithSearchObserver(ctx context.Context, observe func(events.SearchRecord)) context.Context {
	ctx = cli.WithCodexSearchObserver(ctx, codexSearchObserver(observe))
	return context.WithValue(ctx, searchObserverKey{}, observe)
}

func codexSearchObserver(observe func(events.SearchRecord)) func(cli.CodexSearch) {
	if observe == nil {
		return nil
	}
	active := map[string]*webSources{}
	return func(e cli.CodexSearch) {
		s := active[e.ID]
		if s == nil {
			s = &webSources{observe: observe, searched: true}
			active[e.ID] = s
		}
		switch e.Action {
		case "openPage":
			s.step("open_page", "", e.URL)
		case "findInPage":
			s.step("find_in_page", e.Pattern, e.URL)
		default:
			for _, q := range e.Queries {
				s.step("search", q, "")
			}
		}
		if e.Completed {
			s.publish("ok")
			delete(active, e.ID)
			return
		}
		s.publish("running")
	}
}

func newWebSources(ctx context.Context) webSources {
	observe, _ := ctx.Value(searchObserverKey{}).(func(events.SearchRecord))
	return webSources{observe: observe}
}

func newResponseSources(ctx context.Context, deepSeek bool) webSources {
	s := newWebSources(ctx)
	if deepSeek {
		s.calls = make(map[int64]*webSources)
		s.byID = make(map[string]*webSources)
	}
	return s
}

// DeepSeek 的多个调用可能先全部 added，再交错返回结果。一个调用里的
// 多个查询词是步骤；不同 output_index 即使查的是同一个词也不能合并。
func (s *webSources) responseItem(index int64, item responses.ResponseOutputItemUnion) {
	if s.calls == nil || item.Type != "web_search_call" {
		s.responses([]responses.ResponseOutputItemUnion{item})
		return
	}
	// completed 可能是省略部分输出项的紧凑数组，优先按已知 ID 归并。
	call := s.byID[item.ID]
	if call == nil {
		call = s.calls[index]
		// 压紧后的另一个调用可能占用这个旧索引。只有一边缺 ID 时才能按索引归并。
		if call != nil && call.hasCallID && item.ID != "" {
			call = nil
		}
	}
	if call == nil {
		raw := gjson.Parse(item.RawJSON())
		action := raw.Get("action.type").String()
		// 深搜自行打开页面/页内查找仍属于之前的搜索，而非用户指定链接。
		if raw.Get("kind").String() != "read_link" && (action == "open_page" || action == "find_in_page") {
			call = s.lastSearch
		}
		if call == nil {
			call = &webSources{observe: s.observe}
			if len(s.ordered) == 0 {
				// 只有终态才包含调用详情时，沿用先到的进度/引用卡，而非多算一次。
				call.SearchRecord, s.SearchRecord = s.SearchRecord, events.SearchRecord{}
				s.searched = false
			}
			s.ordered = append(s.ordered, call)
			if raw.Get("kind").String() != "read_link" {
				s.lastSearch = call
			}
		}
		s.calls[index] = call
	}
	if item.ID != "" {
		call.hasCallID = true
		s.byID[item.ID] = call
	}
	call.responses([]responses.ResponseOutputItemUnion{item})
	call.publish("running")
}

func (s *webSources) snapshot(items []responses.ResponseOutputItemUnion) {
	for i, item := range items {
		s.responseItem(int64(i), item)
	}
}

// 每个供应商响应分别累积结构化搜索记录，不改写模型正文。
type webSources struct {
	events.SearchRecord
	observe    func(events.SearchRecord)
	searched   bool
	hasCallID  bool
	calls      map[int64]*webSources
	byID       map[string]*webSources
	ordered    []*webSources
	lastSearch *webSources
}

// 列表只追加。按完整协议事件发布，避免一批结果逐条推送或重复发送最终快照。
func (s *webSources) publish(status string) {
	if s.observe == nil || (!s.searched && len(s.Citations)+len(s.Pages) == 0) {
		return
	}
	if s.Status != "" && s.Status != "running" {
		return
	}
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	revision := 1 + len(s.Steps) + len(s.Citations) + len(s.Pages)
	// 同一 URL 的标识可能在后续完整快照中才补齐，也要发布新版本。
	for _, links := range [][]events.SearchLink{s.Citations, s.Pages} {
		for _, link := range links {
			revision += len(link.RefIDs)
		}
	}
	if status != "running" {
		revision++
	}
	if s.Revision == revision {
		return
	}
	s.Status, s.Revision = status, revision
	s.observe(s.SearchRecord)
}

func (s *webSources) step(kind, query, address string) {
	query = strings.TrimSpace(query)
	if len(s.Steps) >= 64 || len(query) > 8192 {
		return
	}
	if kind == "search" {
		if query == "" {
			return
		}
	} else {
		u := webURL(address)
		if u == nil {
			return
		}
		address = u.String()
	}
	s.searched = true
	step := events.SearchStep{Kind: kind, Query: query, URL: address}
	if !slices.Contains(s.Steps, step) {
		s.Steps = append(s.Steps, step)
	}
}

func (s *webSources) queries(action gjson.Result) {
	for _, name := range []string{"queries", "query"} {
		for _, q := range action.Get(name).Array() {
			if q.Type == gjson.String {
				s.step("search", q.String(), "")
			}
		}
	}
}

func (s *webSources) responses(items []responses.ResponseOutputItemUnion) {
	for _, item := range items {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				var text citationText
				if len(part.Annotations) > 0 {
					text.append(part.Text)
				}
				for _, a := range part.Annotations {
					if a.Type == "url_citation" {
						s.cite(a.Title, a.URL, text.ref(gjson.Parse(a.RawJSON())))
					}
				}
			}
		case "web_search_call":
			s.searched = true
			raw := gjson.Parse(item.RawJSON())
			action := raw.Get("action")
			page := raw.Get("page")
			if page.IsObject() {
				s.page(page.Get("title").String(), page.Get("url").String(), explicitRef(page))
			}
			kind := action.Get("type").String()
			switch {
			case raw.Get("kind").String() == "read_link":
				// 有些网关只在 page 中返回读取地址，不能误归为搜索。
				address := action.Get("url").String()
				if address == "" {
					address = page.Get("url").String()
				}
				s.step("read_link", "", address)
			case kind == "open_page" || kind == "find_in_page":
				s.step(kind, action.Get("pattern").String(), action.Get("url").String())
			default:
				s.queries(action)
			}
			if item.Status == "failed" {
				if raw.Get("kind").String() == "read_link" {
					s.Error = "网页读取失败"
				} else {
					s.Error = "联网搜索失败"
				}
			}
			for _, page := range action.Get("sources").Array() {
				s.page(page.Get("title").String(), page.Get("url").String(), explicitRef(page))
			}
		}
	}
}

func (s *webSources) annotation(a responses.ResponseOutputTextAnnotationAddedEventAnnotationUnion, text *citationText) {
	if a.Type == "url_citation" {
		s.cite(a.Title, a.URL, text.ref(gjson.Parse(a.RawJSON())))
	}
}

func (s *webSources) cite(title, address, ref string) {
	if len(s.ordered) != 0 {
		// 同一注解可能先流式到达，再出现在 message 和 completed 中。
		// 优先保留原归属，其次匹配来源 URL；无候选页时挂到最近一次调用。
		owner := s.ordered[len(s.ordered)-1]
		matches := func(link events.SearchLink) bool { return link.URL == address }
		for _, call := range s.ordered {
			if slices.ContainsFunc(call.Citations, matches) {
				owner = call
				break
			}
			if slices.ContainsFunc(call.Pages, matches) {
				owner = call
			}
		}
		owner.cite(title, address, ref)
		owner.publish("running")
		return
	}
	s.Citations = addLink(s.Citations, title, address, ref)
}

func (s *webSources) page(title, address, ref string) {
	s.Pages = addLink(s.Pages, title, address, ref)
}

func webURL(address string) *url.URL {
	if len(address) > 8192 {
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return nil
	}
	if strings.ContainsAny(u.String(), "<>\\\r\n\t ") {
		return nil
	}
	return u
}

func addLink(links []events.SearchLink, title, address, ref string) []events.SearchLink {
	u := webURL(address)
	if u == nil {
		return links
	}
	address = u.String()
	for i, link := range links {
		if link.URL == address {
			if ref != "" && len(link.RefIDs) < 32 && !slices.Contains(link.RefIDs, ref) {
				// 正在显示的旧快照可能仍引用这两个切片。
				links = slices.Clone(links)
				links[i].RefIDs = append(slices.Clone(link.RefIDs), ref)
			}
			return links
		}
	}
	if len(links) >= 32 {
		return links
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" || len(title) > 2048 {
		title = u.Hostname()
	}
	link := events.SearchLink{Title: title, URL: address}
	if ref != "" {
		link.RefIDs = []string{ref}
	}
	return append(links, link)
}

func (s *webSources) finish() {
	for _, call := range s.ordered {
		call.finish()
	}
	if s.Error != "" {
		s.publish("error")
	} else {
		s.publish("ok")
	}
}
