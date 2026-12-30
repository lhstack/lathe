package chat

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"

	"lathe/internal/cli"
	"lathe/internal/config"
	"lathe/internal/provider"
	"lathe/internal/store"
)

// ListCLIModels updates the in-memory capability snapshot only after a complete,
// authenticated catalog. Static API catalogs contain IDs, not client declarations.
func (s *Service) ListCLIModels(ctx context.Context, p store.Provider) ([]string, error) {
	o := provider.FromStore(p, store.Model{}, "").CLIOptions()
	if p.Protocol == config.ProtocolCodexCLI && o.Source == config.CLIAuthOfficial {
		o.OnCodexCatalog = s.codexPublisher(p.ID)
	}
	return cli.ListModels(ctx, o)
}

// A request completing after a source change can only update its detached slot.
func (s *Service) codexPublisher(id string) func(cli.CodexCatalog) {
	slot, _ := s.codexCatalogs.LoadOrStore(id, new(atomic.Pointer[cli.CodexCatalog]))
	return func(c cli.CodexCatalog) { slot.(*atomic.Pointer[cli.CodexCatalog]).Store(&c) }
}

// ForgetCodexCatalog discards client metadata when its provider is removed or switches source.
func (s *Service) ForgetCodexCatalog(id string) {
	if s != nil {
		s.codexCatalogs.Delete(id)
	}
}

func (s *Service) codexModel(p store.Provider, name string) cli.CodexModel {
	if s != nil && p.Protocol == config.ProtocolCodexCLI && p.Responses.CLIAuth == config.CLIAuthOfficial {
		if slot, ok := s.codexCatalogs.Load(p.ID); ok {
			if catalog := slot.(*atomic.Pointer[cli.CodexCatalog]).Load(); catalog != nil {
				return (*catalog)[name]
			}
		}
	}
	return cli.CodexModel{}
}

// ModelOptions projects current capabilities without changing an existing model.
func (s *Service) ModelOptions(p store.Provider, name string, presets []store.ModelCapabilityPreset) (levels []string, codexAudio bool) {
	p.Protocol = config.Protocol(p.Protocol)
	client := s.codexModel(p, name)
	levels = modelReasoningLevels(p.Protocol, name, presets, client)
	if p.Protocol != config.ProtocolCodexCLI {
		return levels, false
	}
	return levels, supportsCodexAudio(client, matchModelPreset(name, presets))
}

func supportsCodexAudio(client cli.CodexModel, preset *store.ModelCapabilityPreset) bool {
	if preset != nil && !config.HasCapability(preset.Capabilities, config.CapabilityAudio) {
		return false
	}
	if client.Inputs != nil {
		return slices.Contains(client.Inputs, config.CapabilityAudio)
	}
	return preset != nil
}

func (s *Service) ValidateCLIModel(ctx context.Context, p store.Provider, name string, maxOutput int, caps string) error {
	if err := ValidateCLIModel(p.Protocol, name, maxOutput, caps); err != nil {
		return err
	}
	if p.Protocol != config.ProtocolCodexCLI || !config.HasCapability(caps, config.CapabilityAudio) {
		return nil
	}
	return s.validateCodexAudio(ctx, p, name)
}

func (s *Service) validateCodexAudio(ctx context.Context, p store.Provider, name string) error {
	ok, err := s.CodexAudioSupported(ctx, p, []string{name})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("当前 Codex 模型未声明音频输入，请刷新模型列表、检查能力库或取消音频声明")
	}
	return nil
}

// CodexAudioSupported checks manual selections locally; it never starts a client.
func (s *Service) CodexAudioSupported(ctx context.Context, p store.Provider, names []string) (bool, error) {
	if !config.DesktopCLI || p.Protocol != config.ProtocolCodexCLI || len(names) == 0 || len(names) > 5000 {
		return false, nil
	}
	presets, err := s.store.ListModelCapabilityPresets(ctx)
	if err != nil {
		return false, err
	}
	for _, name := range names {
		if cli.ValidateModel(name, 0) != nil || !supportsCodexAudio(s.codexModel(p, name), matchModelPreset(name, presets)) {
			return false, nil
		}
	}
	return true, nil
}
