package main

import "lathe/internal/store"

func (a *App) ControlHistory(before int64) ([]store.ControlRecord, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return s.ControlHistory(a.ctx, before)
}
func (a *App) NewControlThread() error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.NewControlThread(a.ctx)
}
func (a *App) ControlMemories() ([]store.ControlMemory, error) {
	s, err := a.chatService()
	if err != nil {
		return nil, err
	}
	return s.ControlMemories(a.ctx)
}
func (a *App) ControlMemorySource(id string) (string, error) {
	s, err := a.chatService()
	if err != nil {
		return "", err
	}
	return s.ControlMemorySource(a.ctx, id)
}
func (a *App) ChangeControlMemory(m store.ControlMemory, forget bool) (store.ControlMemory, error) {
	s, err := a.chatService()
	if err != nil {
		return m, err
	}
	return s.ChangeControlMemory(a.ctx, m, forget)
}
