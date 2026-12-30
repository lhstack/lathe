package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/openai/openai-go/v4/packages/param"
	"github.com/openai/openai-go/v4/packages/websocket"
	"github.com/openai/openai-go/v4/responses"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 每次只借出一个连接给一个消费者。权威输入是完整的宿主历史，
// 增量发送、协议拒绝后的重建都只修改出站副本，不重读时钟或重跑工具。
type socketExchange struct {
	model    *responsesModel
	ctx      context.Context
	req      responseRequest
	slot     *socketSlot
	link     *socketLink
	nextID   string
	received bool
}

func (m *responsesModel) openSocket(ctx context.Context, req responseRequest) (responseEvents, error) {
	x := &socketExchange{model: m, ctx: ctx, req: req}
	// 视频等一次性请求不参与续接，也不取走主对话的空闲连接。
	if len(req.history) > 0 {
		x.ctx, x.slot, x.link = m.socket.take(ctx)
	}
	if err := x.start(); err != nil {
		x.close()
		return responseEvents{}, err
	}
	return responseEvents{next: x.next, close: x.close, socket: x}, nil
}

func (x *socketExchange) start() error {
	if x.link == nil || !x.link.continues(x.model.socket, x.req) {
		return x.startFull()
	}
	req := x.req.ResponseNewParams
	req.PreviousResponseID = param.NewOpt(x.link.id)
	req.Input.OfMediaInputItemList = req.Input.OfMediaInputItemList[len(x.link.history):]
	err := x.send(req)
	var delivery *websocket.DeliveryError
	if errors.As(err, &delivery) && !delivery.MayHaveBeenSent && x.ctx.Err() == nil {
		// 对端在空闲时断开，SDK 明确未写入；不重放投递结果不确定的请求。
		return x.startFull()
	}
	return err
}

func (x *socketExchange) startFull() error {
	if x.link != nil {
		x.link.conn.Abort()
		x.link = nil
	}
	if err := x.ctx.Err(); err != nil {
		return err
	}
	opening, cancel := context.WithTimeout(x.ctx, 30*time.Second)
	defer cancel()
	conn, err := x.model.api.Connect(opening, responses.ResponseConnectionOptions{MaxBufferedBytes: 64 << 20, MaxBufferedEvents: 16384})
	if err != nil {
		return fmt.Errorf("provider: Responses WebSocket 握手失败：%w", err)
	}
	x.link = &socketLink{conn: conn, opened: time.Now(), identity: x.model.socket.identity, model: x.req.Model,
		instructions: sha256.Sum256([]byte(x.req.Instructions.Value))}
	return x.send(x.req.ResponseNewParams)
}

func (x *socketExchange) send(req responses.ResponseNewParams) error {
	// WS 与 HTTP 的 SDK 联合类型不同。保留原生多模态、工具和缓存参数。
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("provider: Responses WebSocket 编码失败：%w", err)
	}
	body, err = sjson.SetBytes(body, "type", "response.create")
	if err != nil {
		return fmt.Errorf("provider: Responses WebSocket 事件编码失败：%w", err)
	}
	if err := x.link.conn.SendRaw(x.ctx, body); err != nil {
		return fmt.Errorf("provider: Responses WebSocket 发送失败：%w", err)
	}
	x.model.prompt.write(x.ctx, "WS", "", body)
	return nil
}

func (x *socketExchange) next() (responses.ResponseStreamEventUnion, error) {
	for {
		var ev responses.ResponseStreamEventUnion
		data, err := x.link.conn.RecvRaw(x.ctx)
		if err != nil {
			if x.ctx.Err() != nil {
				return ev, x.ctx.Err()
			}
			return ev, &ResponsesEventError{cause: fmt.Errorf("WebSocket 连接中断：%w", io.ErrUnexpectedEOF), Event: "websocket.read", Message: err.Error()}
		}
		if err := json.Unmarshal(data, &ev); err != nil {
			return ev, &ResponsesEventError{cause: errors.New("WebSocket 事件格式错误"), Event: "websocket.decode", Message: err.Error()}
		}
		if ev.Type == "error" || ev.Type == "response.failed" {
			// 只有增量请求在任何输出前被明确拒绝才重建一次，其他错误仍交给 WithRetry。
			if x.link.id != "" && !x.received && rejectedContinuation(data) {
				if err := x.startFull(); err != nil {
					return ev, err
				}
				continue
			}
			if ev.Type == "error" {
				cause := errors.New("WebSocket 请求失败，请确认供应商支持该传输方式和模型参数")
				if status := gjson.GetBytes(data, "status").Int(); status >= 400 && status < 600 {
					cause = fmt.Errorf("WebSocket 请求失败（HTTP %d）", status)
				}
				return ev, responseEventError(cause, ev.Type, string(data))
			}
		}
		if !x.received && ev.Type != "response.created" && ev.Type != "response.in_progress" {
			x.received = true
			// 已经不能做协议恢复，无需在生成期间继续持有完整输入和媒体。
			x.req.ResponseNewParams = responses.ResponseNewParams{}
		}
		return ev, nil
	}
}

func rejectedContinuation(data []byte) bool {
	root := gjson.ParseBytes(data)
	detail := root.Get("response.error")
	if !detail.Exists() {
		detail = root.Get("error")
	}
	if !detail.Exists() {
		detail = root
	}
	switch detail.Get("code").Str {
	case "previous_response_not_found", "websocket_connection_limit_reached":
		return true
	case "unsupported_parameter", "unknown_parameter":
		return detail.Get("param").Str == "previous_response_id"
	}
	return false
}

// 终态通过转换和校验后才记住 ID。按宿主的回放顺序比对模型输出，
// 不能把上次助手正文、密文和 function_call 再当作本次增量发送。
func (x *socketExchange) completed(id string, full *schema.Message) {
	if x.slot == nil || strings.TrimSpace(id) == "" || len(id) > 256 || len(x.req.history) == 0 {
		return
	}
	items := responseAssistantInput(full, x.model.clock != nil)
	if len(items) == 0 || x.req.history.appendItems(items) != nil {
		return
	}
	x.nextID = strings.Clone(id)
}

func (x *socketExchange) close() {
	if x.nextID != "" && x.ctx.Err() == nil {
		x.link.id = x.nextID
		x.link.history = x.req.history
		x.model.socket.release(x.slot, x.link)
		return
	}
	// 取消、断流、失败、无 ID 和一次性任务都必须释放 SDK 读协程。
	if x.link != nil {
		x.link.conn.Abort()
	}
	x.model.socket.release(x.slot, nil)
}
