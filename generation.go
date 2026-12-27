package main

import (
	"lathe/internal/chat"
	"lathe/internal/generation"
)

func (a *App) GenerationSettings(sessionID string) (chat.GenerationView, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.GenerationView{}, err
	}
	return s.GenerationSettings(a.ctx, sessionID)
}
func (a *App) SaveGenerationProvider(id, name, baseURL, key string, clear bool) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SaveGenerationProvider(a.ctx, id, name, baseURL, key, clear)
}
func (a *App) SaveGenerationModel(m generation.Model) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SaveGenerationModel(a.ctx, m)
}
func (a *App) DeleteGenerationEntry(id string, provider bool) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.DeleteGenerationEntry(a.ctx, id, provider)
}
func (a *App) SaveGenerationSelection(sessionID string, selected map[string]string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.SaveGenerationSelection(a.ctx, sessionID, selected)
}

func (a *App) ProbeGenerationModels(providerID, baseURL, api string) (chat.GenerationDiscovery, error) {
	s, err := a.chatService()
	if err != nil {
		return chat.GenerationDiscovery{}, err
	}
	return s.ProbeGenerationModels(a.ctx, providerID, baseURL, api)
}

func (a *App) ImportGenerationModels(providerID, baseURL, api string, picks []generation.Pick) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.ImportGenerationModels(a.ctx, providerID, baseURL, api, picks)
}

func (a *App) DeleteGenerationPresets(ids []string) error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.DeleteGenerationPresets(a.ctx, ids)
}

func (a *App) RestoreGenerationPresets() error {
	s, err := a.chatService()
	if err != nil {
		return err
	}
	return s.RestoreGenerationPresets(a.ctx)
}
