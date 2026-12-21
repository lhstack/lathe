package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lathe/internal/store"
)

func (s *Service) DefaultSessionModel(ctx context.Context) (store.DefaultSessionModel, error) {
	return s.store.LoadDefaultSessionModel(ctx)
}

func (s *Service) SaveDefaultSessionModel(ctx context.Context, in store.DefaultSessionModel) error {
	in.ModelID = strings.TrimSpace(in.ModelID)
	in.Reasoning = strings.TrimSpace(in.Reasoning)
	if in.ModelID == "" {
		in.Reasoning = ""
	} else if _, err := s.resolveDefaultSessionModel(ctx, in); err != nil {
		return err
	}
	return s.store.SaveDefaultSessionModel(ctx, in)
}

// 保存和创建会话都校验：模型、供应商、协议或能力预设可能在设置保存之后发生变化。
func (s *Service) resolveDefaultSessionModel(ctx context.Context, in store.DefaultSessionModel) (store.Session, error) {
	invalid := errors.New("新会话的默认模型或供应商已不可用，请在「设置 → 新建会话的默认模型」重新选择")
	model, err := s.store.GetModel(ctx, in.ModelID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Session{}, invalid
	}
	if err != nil {
		return store.Session{}, err
	}
	protocol, err := s.providerProtocol(ctx, model.ProviderID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Session{}, invalid
		}
		return store.Session{}, err
	}
	if err := s.validateModelReasoning(ctx, protocol, model.Name, in.Reasoning); err != nil {
		return store.Session{}, fmt.Errorf("请在「设置 → 新建会话的默认模型」检查推理级别：%w", err)
	}
	return store.Session{ProviderID: model.ProviderID, ModelID: model.ID, Reasoning: in.Reasoning}, nil
}
