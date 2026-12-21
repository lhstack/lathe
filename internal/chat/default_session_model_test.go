package chat

import (
	"strings"
	"testing"

	"lathe/internal/config"
	"lathe/internal/store"
)

func TestNewSessionsUseConfiguredModelAndReasoning(t *testing.T) {
	svc, st, _, firstModelID := newTestService(t)
	ctx, workDir := t.Context(), t.TempDir()
	original, err := svc.CreateSession(ctx, "原会话", workDir)
	if err != nil || original.ModelID != firstModelID {
		t.Fatalf("unset default = %+v, err=%v", original, err)
	}
	if _, err := st.AppendMessage(ctx, store.Message{SessionID: original.ID, Role: "user", Content: "原提问"}); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProvider(ctx, store.Provider{ID: "p2", Name: "second", Protocol: config.ProtocolAnthropic})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.CreateModel(ctx, store.Model{ID: "m2", ProviderID: p.ID, Name: "model-two", Reasoning: "low"})
	if err != nil {
		t.Fatal(err)
	}
	chosen := store.DefaultSessionModel{ModelID: m.ID, Reasoning: "high"}
	if err := svc.SaveDefaultSessionModel(ctx, chosen); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []store.DefaultSessionModel{
		{ModelID: "missing"}, {ModelID: m.ID, Reasoning: "minimal"},
	} {
		if err := svc.SaveDefaultSessionModel(ctx, bad); err == nil {
			t.Fatalf("invalid preference saved: %+v", bad)
		}
	}
	if got, err := svc.DefaultSessionModel(ctx); err != nil || got != chosen {
		t.Fatalf("saved preference = %+v, err=%v", got, err)
	}
	assertChoice := func(got store.Session, err error, providerID, modelID, reasoning string) {
		t.Helper()
		if err != nil || got.ProviderID != providerID || got.ModelID != modelID || got.Reasoning != reasoning {
			t.Fatalf("selection = (%s, %s, %s), err=%v; want (%s, %s, %s)", got.ProviderID, got.ModelID, got.Reasoning, err, providerID, modelID, reasoning)
		}
	}
	created, err := svc.CreateSession(ctx, "新会话", workDir)
	assertChoice(created, err, p.ID, m.ID, "high")
	loaded, err := svc.GetSession(ctx, original.ID)
	assertChoice(loaded, err, original.ProviderID, original.ModelID, original.Reasoning)
	branch, err := svc.BranchSession(ctx, original.ID, 0)
	assertChoice(branch, err, original.ProviderID, original.ModelID, original.Reasoning)

	if err := svc.SaveDefaultSessionModel(ctx, store.DefaultSessionModel{ModelID: m.ID}); err != nil {
		t.Fatal(err)
	}
	following, err := svc.CreateSession(ctx, "跟随模型设置", workDir)
	assertChoice(following, err, p.ID, m.ID, "")
	creds, _, err := svc.credentials(ctx, following.ProviderID, following.ModelID, following.Reasoning)
	if err != nil || creds.Reasoning != "low" {
		t.Fatalf("effective reasoning = %q, err=%v", creds.Reasoning, err)
	}
	if err := svc.SaveDefaultSessionModel(ctx, store.DefaultSessionModel{}); err != nil {
		t.Fatal(err)
	}
	fallback, err := svc.CreateSession(ctx, "恢复自动选择", workDir)
	assertChoice(fallback, err, original.ProviderID, original.ModelID, "")
	loaded, err = svc.GetSession(ctx, created.ID)
	assertChoice(loaded, err, p.ID, m.ID, "high")
}

func TestDeletedDefaultModelDoesNotSilentlySelectAnother(t *testing.T) {
	for _, deletion := range []string{"model", "provider"} {
		t.Run(deletion, func(t *testing.T) {
			svc, st, _, fallbackID := newTestService(t)
			ctx, dir := t.Context(), t.TempDir()
			p, err := st.CreateProvider(ctx, store.Provider{ID: "p2", Name: "second"})
			if err != nil {
				t.Fatal(err)
			}
			m, err := st.CreateModel(ctx, store.Model{ID: "m2", ProviderID: p.ID, Name: "model-two"})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.SaveDefaultSessionModel(ctx, store.DefaultSessionModel{ModelID: m.ID}); err != nil {
				t.Fatal(err)
			}
			if deletion == "model" {
				err = st.DeleteModel(ctx, m.ID)
			} else {
				err = st.DeleteProvider(ctx, p.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := svc.CreateSession(ctx, "不应创建", dir); err == nil || !strings.Contains(err.Error(), "设置 → 新建会话的默认模型") || got.ID != "" {
				t.Fatalf("stale preference created %+v or had no actionable error: %v", got, err)
			}
			if err := svc.SaveDefaultSessionModel(ctx, store.DefaultSessionModel{}); err != nil {
				t.Fatal(err)
			}
			if got, err := svc.CreateSession(ctx, "默认恢复", dir); err != nil || got.ModelID != fallbackID {
				t.Fatalf("automatic choice = %+v, err=%v", got, err)
			}
		})
	}
}
