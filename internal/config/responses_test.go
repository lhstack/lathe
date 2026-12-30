package config

import "testing"

func TestInstructionModeSurvivesEveryProviderProtocol(t *testing.T) {
	for _, protocol := range Protocols() {
		for _, mode := range []string{"", InstructionNative, InstructionDeveloper, InstructionCompat} {
			got, err := (ResponsesOptions{
				Transport: TransportWS, CacheTTL: "12h", Diagnostics: true, InstructionMode: mode,
			}).ForProtocol(protocol)
			if mode == InstructionDeveloper && protocol != ProtocolOpenAIChat && !IsResponsesProtocol(protocol) {
				if err == nil {
					t.Errorf("%s should not accept developer", protocol)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s mode %q: %v", protocol, mode, err)
			}
			if got.InstructionMode != mode {
				t.Errorf("%s mode %q became %q", protocol, mode, got.InstructionMode)
			}
			if protocol == ProtocolOpenAIResponses {
				if got.Transport != TransportWS || got.CacheTTL != "12h" || !got.Diagnostics {
					t.Errorf("Responses-specific options were lost: %+v", got)
				}
			} else if got.Transport != TransportSSE || got.CacheTTL != "" || got.Diagnostics {
				t.Errorf("non-Responses options were not normalized: %+v", got)
			}
		}
	}
	if !SupportsDeveloperInstructions("") || IsResponsesProtocol(ProtocolOpenAIChat) || SupportsDeveloperInstructions("unknown") {
		t.Fatal("developer capability must not change Chat's protocol classification")
	}
	if _, err := (ResponsesOptions{InstructionMode: "guess"}).ForProtocol(ProtocolGemini); err == nil {
		t.Fatal("invalid instruction mode was accepted")
	}
}
