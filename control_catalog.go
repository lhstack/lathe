package main

import (
	"lathe/internal/store"
)

// 复用管理页的协议、Mock、模型能力校验。主控从不接收或返回 API Key。
type controlCatalog struct{ *App }

func (c controlCatalog) AddControlProvider(p store.Provider) (string, error) {
	view, err := c.CreateProviderWithOptions(p.Name, p.BaseURL, p.APIKey, "", p.Protocol, p.Responses)
	return view.ID, err
}

func (a *App) SubmitControlProviderKey(progressID, requestID, key string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SubmitControlProviderKey(progressID, requestID, key)
}
