package chat

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"lathe/internal/agent"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 一轮固定同一份通过校验的模型配置。普通发送在落库前解析，客户端仍在后台初始化；
// 重做则先初始化成功再裁剪历史，避免配置或设备文件无效时丢失回复。
type turnModel struct {
	breakdown  atomic.Pointer[store.ContextBreakdown]
	clock      *reasoningClock
	videoUsage sync.Map // 本轮 callID → 视频子请求用量，随工具结果一次落库。
	creds      provider.Credentials
	model      store.Model
	client     model.ToolCallingChatModel
}

func (s *Service) resolveTurnModel(ctx context.Context, session store.Session, reasoning string, tools config.NativeTools) (*turnModel, error) {
	// 显式覆盖优先于会话；两者都为空时 credentials 取模型默认值。只校验最终档位。
	if reasoning == "" {
		reasoning = strings.TrimSpace(session.Reasoning)
	}
	creds, selected, err := s.credentials(ctx, session.ProviderID, session.ModelID, reasoning)
	if err != nil {
		return nil, err
	}
	if err := s.validateModelReasoning(ctx, creds.Protocol, selected, creds.Reasoning); err != nil {
		return nil, err
	}
	if creds.Protocol == config.ProtocolCodexCLI && config.HasCapability(selected.Capabilities, config.CapabilityAudio) {
		p := store.Provider{ID: selected.ProviderID, Protocol: creds.Protocol, Responses: creds.Responses}
		if err := s.validateCodexAudio(ctx, p, selected.Name); err != nil {
			return nil, err
		}
	}
	if err := s.validateTurnTools(ctx, config.NativeToolsFor(creds.Protocol, creds.BaseURL), selected, tools); err != nil {
		return nil, err
	}
	creds.SetNativeTools(tools)
	return &turnModel{creds: creds, model: selected}, nil
}

func usesClientClock(creds provider.Credentials) bool {
	return (creds.Protocol == config.ProtocolOpenAIResponses || creds.Protocol == config.ProtocolCodexCLI) &&
		creds.Reasoning == config.ReasoningPersistent && creds.ProviderName != provider.MockProviderName
}

func (s *Service) initTurnModel(ctx context.Context, sessionID string, turn *turnModel) error {
	// 时钟只交给主客户端。保留干净的凭据，供独立的托管媒体请求复用。
	clientCreds := turn.creds
	var clock *reasoningClock
	if usesClientClock(clientCreds) {
		clock = newReasoningClock(s, sessionID)
		clientCreds.Clock = clock
	}
	client, err := s.newSessionModel(ctx, clientCreds, sessionID, "chat")
	if err != nil {
		return err
	}
	turn.client, turn.clock = client, clock
	return nil
}

// newSessionModel 在绑定工具和重试之前确定缓存键。离线模型和其他协议不依赖设备文件。
func (s *Service) newSessionModel(ctx context.Context, creds provider.Credentials, sessionID, purpose string) (model.ToolCallingChatModel, error) {
	if purpose != "chat" && creds.Protocol == config.ProtocolCodexCLI {
		creds.SetNativeTools(0)
		// Independent calls keep their native effort, not the parent run's budget.
		creds.Clock = nil
	}
	protocol := config.Protocol(creds.Protocol)
	if strings.TrimSpace(creds.ProviderName) != provider.MockProviderName &&
		(protocol == config.ProtocolOpenAIChat || protocol == config.ProtocolOpenAIResponses) {
		deviceID, err := s.cfg.DeviceID()
		if err != nil {
			return nil, fmt.Errorf("无法读取或创建设备标识，请检查用户主目录权限和 .lathe-device-id 文件：%w", err)
		}
		creds.PromptCacheKey = promptCacheKey(deviceID, sessionID, purpose)
		creds.Comparisons = &s.cacheComparisons
	}
	if purpose == "chat" {
		if protocol == config.ProtocolOpenAIResponses && creds.Responses.Transport == config.TransportWS {
			creds.Sockets = &s.responseSockets
		} else {
			s.responseSockets.Drop(sessionID)
		}
	}
	creds.PromptLogger = s.recorder
	creds.PromptSessionID = sessionID
	creds.PromptPurpose = purpose
	return provider.NewChatModel(ctx, creds)
}

// 预检已计入 ADK 的系统指令。兼容模式只是替换消息角色，预算只补前缀差额。
func conversationModel(cm model.ToolCallingChatModel, creds provider.Credentials, policy provider.RetryPolicy, instruction string) (model.ToolCallingChatModel, int) {
	cm = provider.WithRetry(cm, policy)
	prefix := creds.UserInstructionPrefix()
	if prefix == "" || strings.TrimSpace(instruction) == "" {
		return cm, 0
	}
	overhead := agent.EstimateMessageTokens(schema.UserMessage(prefix+instruction)) -
		agent.EstimateMessageTokens(schema.SystemMessage(instruction))
	return cm, overhead
}

// 用途也参与摘要，避免不同用途发出相同的设备与会话指纹。最长的子代理键为 58 字符。
func promptCacheKey(deviceID, sessionID, purpose string) string {
	sum := sha256.Sum256([]byte(deviceID + "\x00" + purpose + "\x00" + sessionID))
	return "lathe:" + purpose + ":" + base64.RawURLEncoding.EncodeToString(sum[:])
}
