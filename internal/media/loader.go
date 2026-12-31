// Package media 管理「本轮上下文里携带的多模态内容」。
//
// 设计约定（与模型能力解耦）：
//   - 用户附上文件时，消息里只落元数据（文件名、MIME、大小、路径），从不内联二进制；
//   - 模型调用 read_img / read_video / read_audio 时，工具只回一句状态文本；
//     真正的二进制由本包读出来，挂在「这次工具调用」的 id 上；
//   - 请求发出前，中间件把这些内容作为对应 tool 消息的多模态部分注入，
//     于是模态内容只在本轮上下文里出现，不会写进数据库，也不会回放给之后的轮次。
package media

import (
	"context"
	"sync"

	"github.com/cloudwego/eino/schema"
)

// Kind 是多模态内容的类别。
type Kind string

const (
	// KindImage 是图片。
	KindImage Kind = "image"
	// KindVideo 是视频。
	KindVideo Kind = "video"
	// KindAudio 是音频。
	KindAudio Kind = "audio"
)

// Loader 按工具调用 id 暂存本轮读取出来的模态内容。
//
// 生命周期跟一轮对话一致：run 结束时由调用方 Reset，
// 避免跨轮串味（同一个 call id 理论上不会复用，但状态不能无限增长）。
type Loader struct {
	mu sync.Mutex
	// parts 以 tool call id 为键；同一个 id 多次读取会累加。
	parts map[string][]schema.MessageInputPart
	reads map[attachmentRead]chan struct{}
}

// 只合并不可变的同一附件。托管视频的不同观察问题属于不同请求。
type attachmentRead struct {
	id, focus string
}

// NewLoader 构造一个空的加载器。
func NewLoader() *Loader {
	return &Loader{parts: make(map[string][]schema.MessageInputPart)}
}

// 同一附件的并发调用等到首个调用提交或放弃。失败释放占位，成功保留
// 已关闭的通道作为标记；不持锁读文件，也不缓存第二份媒体内容。
func (l *Loader) beginRead(ctx context.Context, key attachmentRead) (func(bool), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l.mu.Lock()
		if l.reads == nil {
			l.reads = make(map[attachmentRead]chan struct{})
		}
		done, exists := l.reads[key]
		if !exists {
			done = make(chan struct{})
			l.reads[key] = done
			l.mu.Unlock()
			return func(committed bool) {
				l.mu.Lock()
				defer l.mu.Unlock()
				if !committed && l.reads[key] == done {
					delete(l.reads, key)
				}
				close(done)
			}, nil
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
			l.mu.Lock()
			committed := l.reads[key] == done
			l.mu.Unlock()
			if committed {
				return nil, ctx.Err()
			}
		}
	}
}

// Record 记录某个工具调用读取到的模态内容。
func (l *Loader) Record(callID string, parts []schema.MessageInputPart) {
	if callID == "" || len(parts) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.parts[callID] = append(l.parts[callID], parts...)
}

// Peek 取出某个工具调用的模态内容。
//
// 用 Peek 而不是 Take：每次模型调用前都要能重新注入同一批内容，
// 否则多轮迭代里第二轮就看不到图了。本轮结束由 Reset 统一清理。
func (l *Loader) Peek(callID string) []schema.MessageInputPart {
	l.mu.Lock()
	defer l.mu.Unlock()
	parts := l.parts[callID]
	if len(parts) == 0 {
		return nil
	}
	out := make([]schema.MessageInputPart, len(parts))
	copy(out, parts)
	return out
}

// Reset 清空全部暂存内容。
func (l *Loader) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.parts = make(map[string][]schema.MessageInputPart)
	l.reads = nil
}
