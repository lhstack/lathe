package provider

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/openai/openai-go/v3/responses"
	"github.com/tidwall/gjson"

	"lathe/internal/events"
)

type searchObserverKey struct{}

// WithSearchObserver 只在实际收到原生搜索元数据时通知本轮观察者。
func WithSearchObserver(ctx context.Context, observe func(events.SearchRecord)) context.Context {
	return context.WithValue(ctx, searchObserverKey{}, observe)
}

func newWebSources(ctx context.Context) webSources {
	observe, _ := ctx.Value(searchObserverKey{}).(func(events.SearchRecord))
	return webSources{observe: observe}
}

// 每个响应各自累积搜索，消息末尾的 Markdown 仍用于导出和回放。
type webSources struct {
	events.SearchRecord
	observe  func(events.SearchRecord)
	searched bool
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
				for _, a := range part.Annotations {
					if a.Type == "url_citation" {
						s.cite(a.Title, a.URL)
					}
				}
			}
		case "web_search_call":
			s.searched = true
			action := gjson.Get(item.RawJSON(), "action")
			switch kind := action.Get("type").String(); kind {
			case "open_page", "find_in_page":
				s.step(kind, action.Get("pattern").String(), action.Get("url").String())
			default:
				s.queries(action)
			}
			if item.Status == "failed" {
				s.Error = "联网搜索失败"
			}
			for _, page := range action.Get("sources").Array() {
				s.page(page.Get("title").String(), page.Get("url").String())
			}
		}
	}
}

func (s *webSources) annotation(a any) {
	if fields, ok := a.(map[string]any); ok && fields["type"] == "url_citation" {
		title, _ := fields["title"].(string)
		address, _ := fields["url"].(string)
		s.cite(title, address)
	}
}

func (s *webSources) cite(title, address string) { s.Citations = addLink(s.Citations, title, address) }
func (s *webSources) page(title, address string) { s.Pages = addLink(s.Pages, title, address) }

var escapeLinkTitle = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `<`, `\<`, `>`, `\>`, `*`, `\*`, "`", "\\`", `|`, `\|`)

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

func addLink(links []events.SearchLink, title, address string) []events.SearchLink {
	u := webURL(address)
	if u == nil || len(links) >= 32 {
		return links
	}
	address = u.String()
	for _, link := range links {
		if link.URL == address {
			return links
		}
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" || len(title) > 2048 {
		title = u.Hostname()
	}
	return append(links, events.SearchLink{Title: title, URL: address})
}

func (s *webSources) markdown() string {
	if s.Error != "" {
		s.publish("error")
	} else {
		s.publish("ok")
	}
	links, label := s.Citations, "引用来源"
	if len(links) == 0 {
		links, label = s.Pages, "搜索来源"
	}
	if len(links) == 0 {
		if s.Error != "" {
			return "\n\n_联网搜索失败_"
		}
		if s.searched {
			return "\n\n_已联网搜索_"
		}
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n\n**联网搜索 · %s**\n", label)
	for _, link := range links {
		fmt.Fprintf(&out, "\n- [%s](<%s>)", escapeLinkTitle.Replace(link.Title), link.URL)
	}
	return out.String()
}
