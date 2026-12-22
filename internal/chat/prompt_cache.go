package chat

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"

	"github.com/cloudwego/eino/components/model"

	"lathe/internal/config"
	"lathe/internal/events"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// 一轮固定同一份模型配置和已初始化的客户端。重做先准备成功再裁剪历史，
// 避免删除回复后才发现设备文件无效，或校验、执行分别读取文件得到不同结果。
type turnModel struct {
	searchReady bool
	clock       *reasoningClock
	videoUsage  sync.Map // 本轮 callID → 视频子请求用量，随工具结果一次落库。
	creds       provider.Credentials
	model       store.Model
	client      model.ToolCallingChatModel
}

func (s *Service) prepareTurnModel(ctx context.Context, session store.Session, reasoning string, tools config.NativeTools) (*turnModel, error) {
	creds, selected, err := s.credentials(ctx, session.ProviderID, session.ModelID, reasoning)
	if err != nil {
		return nil, err
	}
	if err := validateTurnTools(config.NativeToolsFor(creds.Protocol, creds.BaseURL), selected, tools); err != nil {
		return nil, err
	}
	creds.SetNativeTools(tools)
	// 时钟只交给主客户端。保留干净的凭据，供独立的托管媒体请求复用。
	clientCreds := creds
	var clock *reasoningClock
	if creds.Protocol == config.ProtocolOpenAIResponses && creds.Reasoning == config.ReasoningPersistent && creds.ProviderName != provider.MockProviderName {
		clock = &reasoningClock{service: s, state: events.PersistentReasoning{SessionID: session.ID}}
		clientCreds.Clock = clock
	}
	client, err := s.newSessionModel(ctx, clientCreds, session.ID, "chat")
	if err != nil {
		return nil, err
	}
	return &turnModel{creds: creds, model: selected, client: client, clock: clock}, nil
}

// newSessionModel 在绑定工具和重试之前确定缓存键。离线模型和其他协议不依赖设备文件。
func (s *Service) newSessionModel(ctx context.Context, creds provider.Credentials, sessionID, purpose string) (model.ToolCallingChatModel, error) {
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
	return provider.NewChatModel(ctx, creds)
}

// 用途也参与摘要，避免不同用途发出相同的设备与会话指纹。最长的子代理键为 58 字符。
func promptCacheKey(deviceID, sessionID, purpose string) string {
	sum := sha256.Sum256([]byte(deviceID + "\x00" + purpose + "\x00" + sessionID))
	return "lathe:" + purpose + ":" + base64.RawURLEncoding.EncodeToString(sum[:])
}
