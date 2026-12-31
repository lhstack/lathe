package chat

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"lathe/internal/store"
)

// 独立于 ask_user。进度只有目标信息，模型只收到保存结果，密钥不进入问答与回执。
type ControlProviderInput struct {
	RequestID string `json:"requestId"`
	Name      string `json:"name"`
	Protocol  string `json:"protocol"`
	BaseURL   string `json:"baseURL"`
}

func (p *controlProgress) requestProviderKey(ctx context.Context, provider store.Provider) (string, error) {
	if p == nil || !p.live || !p.personal {
		return "", errors.New("请在主控窗口或供应商页填写 API Key，勿在聊天中发送")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	reply := make(chan string, 1)
	p.mu.Lock()
	if p.closed || p.providerKey != nil {
		p.mu.Unlock()
		return "", errors.New("当前无法接收供应商凭据")
	}
	p.providerKey = reply
	p.view.ProviderInput = &ControlProviderInput{RequestID: uuid.NewString(), Name: provider.Name, Protocol: provider.Protocol, BaseURL: provider.BaseURL}
	p.view.Revision++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.providerKey = nil
		p.view.ProviderInput = nil
		p.view.Revision++
		p.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case key := <-reply:
		if key == "" {
			return "", errors.New("用户取消填写，未保存供应商")
		}
		return key, nil
	}
}

func (s *Service) SubmitControlProviderKey(progressID, requestID, key string) error {
	if len(key) > 8192 {
		return errors.New("凭据过长")
	}
	s.mu.Lock()
	p := s.controlProgress[progressID]
	s.mu.Unlock()
	expired := errors.New("本次凭据输入已结束或不存在")
	if p == nil {
		return expired
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.providerKey == nil || p.view.ProviderInput == nil || p.view.ProviderInput.RequestID != requestID {
		return expired
	}
	p.providerKey <- strings.TrimSpace(key)
	p.providerKey = nil
	return nil
}
