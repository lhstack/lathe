package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/openai/openai-go/v4/packages/ssestream"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"lathe/internal/config"
)

type responseEvents struct {
	next  func() (responses.ResponseStreamEventUnion, error)
	close func()
}

func (m *responsesModel) openEvents(ctx context.Context, req responses.ResponseNewParams) (responseEvents, error) {
	if m.options.Transport == config.TransportWS {
		return m.openSocket(ctx, req)
	}
	stream := m.api.NewStreaming(ctx, req)
	if err := stream.Err(); err != nil {
		stream.Close()
		return responseEvents{}, fmt.Errorf("provider: Responses stream: %w", err)
	}
	return responseEvents{
		close: func() { stream.Close() },
		next: func() (responses.ResponseStreamEventUnion, error) {
			if stream.Next() {
				return stream.Current(), nil
			}
			err := stream.Err()
			var failure *ssestream.StreamError
			if errors.As(err, &failure) {
				err = responseEventError(err, "error", string(failure.Event.Data))
			}
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return responses.ResponseStreamEventUnion{}, err
		},
	}, nil
}

// 一次尝试独占一条连接，只发一次 create。不用 previous_response_id，不做隐式重发或
// 回退到 SSE；重试由外层 WithRetry 决定，另一会话/下一次重试不会读到上一条流。
func (m *responsesModel) openSocket(ctx context.Context, req responses.ResponseNewParams) (responseEvents, error) {
	// SDK 的 HTTP 与 WS 创建参数有不同的联合类型。复用已经序列化的原生输入、
	// 工具和缓存断点，仅增加 WS 事件信封，避免二次解析丢失多模态字段。
	body, err := json.Marshal(req)
	if err != nil {
		return responseEvents{}, err
	}
	body, err = sjson.SetBytes(body, "type", "response.create")
	if err != nil {
		return responseEvents{}, err
	}
	m.logPrompt("WS", config.TransportWS, body)
	opening, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := m.api.Connect(opening, responses.ResponseConnectionOptions{MaxBufferedBytes: 64 << 20, MaxBufferedEvents: 16384})
	if err != nil {
		return responseEvents{}, fmt.Errorf("provider: Responses WebSocket 握手失败：%w", err)
	}
	if err := conn.SendRaw(ctx, body); err != nil {
		conn.Abort()
		return responseEvents{}, fmt.Errorf("provider: Responses WebSocket 发送失败：%w", err)
	}
	return responseEvents{
		// RecvRaw 的取消只结束等待；终态、断流、取消都必须释放 SDK 读取协程。
		close: conn.Abort,
		next: func() (responses.ResponseStreamEventUnion, error) {
			var event responses.ResponseStreamEventUnion
			data, err := conn.RecvRaw(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return event, ctx.Err()
				}
				return event, &ResponsesEventError{
					cause: fmt.Errorf("WebSocket 连接中断：%w", io.ErrUnexpectedEOF),
					Event: "websocket.read", Message: err.Error(),
				}
			}
			if err := json.Unmarshal(data, &event); err != nil {
				return event, &ResponsesEventError{
					cause: errors.New("WebSocket 事件格式错误"),
					Event: "websocket.decode", Message: err.Error(),
				}
			}
			if event.Type == "error" {
				// WS 的错误可嵌在 error 对象中，不能将原始信封（可能回显输入）交给 UI。
				cause := errors.New("WebSocket 请求失败，请确认供应商支持该传输方式和模型参数")
				if status := gjson.GetBytes(data, "status").Int(); status >= 400 && status < 600 {
					cause = fmt.Errorf("WebSocket 请求失败（HTTP %d）", status)
				}
				return event, responseEventError(cause, event.Type, string(data))
			}
			return event, nil
		},
	}, nil
}
