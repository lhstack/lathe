//go:build !web

package main

import "lathe/internal/chat"

// 不进入 Web RPC；授权只驻留在当前桌面进程，与普通 ControlChat 分离。
func (a *App) EnableControlBash(modelID string) (chat.ControlBashGrant, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.ControlBashGrant{}, err
	}
	return s.EnableControlBash(a.ctx, modelID)
}

func (a *App) DisableControlBash(id string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	s.DisableControlBash(id)
	return nil
}

func (a *App) ControlChatWithBash(id string, in chat.ControlRequest) (chat.ControlReply, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.ControlReply{}, err
	}
	return controlResponse(s.ControlChatWithBash(a.ctx, id, in))
}
