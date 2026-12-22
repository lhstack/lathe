package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestModelOutputBudgetRoundTrip 验证 max_output_tokens 能写入、更新并被读回。
//
// 输出预算参与「思考 + 正文 + 工具参数」的总量分配，被静默丢掉等于回到写死上限：
// 用户设了 32000 却仍按 8192 发请求，症状与不改完全一样。
func TestModelOutputBudgetRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	created, err := st.CreateProvider(ctx, Provider{
		ID: "p1", Name: "p1", BaseURL: "https://example.com/v1", APIKey: "sk-1",
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}

	model, err := st.CreateModel(ctx, Model{
		ID: "m1", ProviderID: created.ID, Name: "m1", Label: "m1",
		ContextWindow: 252000, MaxOutputTokens: 32000, Capabilities: "text",
	})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	if model.MaxOutputTokens != 32000 {
		t.Fatalf("created MaxOutputTokens = %d, want 32000", model.MaxOutputTokens)
	}

	stored, err := st.GetModel(ctx, model.ID)
	if err != nil {
		t.Fatalf("get model: %v", err)
	}
	if stored.MaxOutputTokens != 32000 {
		t.Fatalf("stored MaxOutputTokens = %d, want 32000", stored.MaxOutputTokens)
	}

	if err := st.UpdateModel(ctx, Model{
		ID: model.ID, Label: "m1", ContextWindow: 252000,
		MaxOutputTokens: 65536, Capabilities: "text",
	}); err != nil {
		t.Fatalf("update model: %v", err)
	}
	updated, err := st.GetModel(ctx, model.ID)
	if err != nil {
		t.Fatalf("get model after update: %v", err)
	}
	if updated.MaxOutputTokens != 65536 {
		t.Fatalf("MaxOutputTokens after update = %d, want 65536", updated.MaxOutputTokens)
	}

	// 列表查询走另一份 SQL，列顺序错位会让这里的值与前两次不一致。
	models, err := st.ListModels(ctx, created.ID)
	if err != nil {
		t.Fatalf("list models: %v", err)
	}
	if len(models) != 1 || models[0].MaxOutputTokens != 65536 {
		t.Fatalf("ListModels MaxOutputTokens = %+v, want 65536", models)
	}
	all, err := st.ListAllModels(ctx)
	if err != nil {
		t.Fatalf("list all models: %v", err)
	}
	if len(all) != 1 || all[0].MaxOutputTokens != 65536 {
		t.Fatalf("ListAllModels MaxOutputTokens = %+v, want 65536", all)
	}
}

// TestLegacyModelDefaultsToNoOutputBudget 验证旧库补列后输出预算为 0（不指定）。
func TestLegacyModelDefaultsToNoOutputBudget(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// 直接写一个不带 max_output_tokens 的行，模拟旧库补列前的存量数据。
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO providers (id, name, base_url, api_key, protocol, created_at, updated_at)
		 VALUES ('p1', 'p1', 'https://example.com/v1', 'sk-1', '', 1, 1)`); err != nil {
		t.Fatalf("insert provider: %v", err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO models (id, provider_id, model_name, label, context_window, reasoning, capabilities, created_at)
		 VALUES ('m1', 'p1', 'm1', 'm1', 252000, '', 'text', 1)`); err != nil {
		t.Fatalf("insert legacy model: %v", err)
	}

	stored, err := st.GetModel(ctx, "m1")
	if err != nil {
		t.Fatalf("get legacy model: %v", err)
	}
	if stored.MaxOutputTokens != 0 {
		t.Fatalf("legacy MaxOutputTokens = %d, want 0", stored.MaxOutputTokens)
	}
}

// TestOpenAddsOutputBudgetColumnToLegacyDatabase 验证旧库打开时会补上 max_output_tokens。
//
// ensureColumns 是旧库唯一的演进路径：如果这里漏了，旧库的模型永远读不出该列，
// SELECT 会直接报「no such column」，整个供应商页打不开。
func TestOpenAddsOutputBudgetColumnToLegacyDatabase(t *testing.T) {
	dir := t.TempDir()

	// 先用手工 DSN 建一个「没有 max_output_tokens」的旧 models 表。
	legacy, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE models (
		id TEXT PRIMARY KEY, provider_id TEXT NOT NULL, model_name TEXT NOT NULL,
		label TEXT NOT NULL DEFAULT '', context_window INTEGER NOT NULL DEFAULT 0,
		reasoning TEXT NOT NULL DEFAULT '', capabilities TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL, UNIQUE (provider_id, model_name))`); err != nil {
		t.Fatalf("create legacy models table: %v", err)
	}
	if _, err := legacy.Exec(`INSERT INTO models (id, provider_id, model_name, label, context_window, reasoning, capabilities, created_at)
		VALUES ('m1', 'p1', 'm1', 'm1', 252000, '', 'text', 1)`); err != nil {
		t.Fatalf("insert legacy model: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open store over legacy db: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	model, err := st.GetModel(context.Background(), "m1")
	if err != nil {
		t.Fatalf("get legacy model after upgrade: %v", err)
	}
	if model.MaxOutputTokens != 0 {
		t.Fatalf("MaxOutputTokens = %d, want 0", model.MaxOutputTokens)
	}
}

func TestLegacyNativeToolsStayWithOriginalProtocol(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`ALTER TABLE models DROP COLUMN native_tools;
		INSERT INTO providers (id,name,base_url,api_key,protocol,created_at,updated_at) VALUES ('p','p','url','','deepseek-responses',1,1);
		INSERT INTO models (id,provider_id,model_name,capabilities,created_at)
		VALUES ('a','p','flash','text,web_search,read_url',1), ('b','p','closed','text',2)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	items, err := st.ListModels(t.Context(), "p")
	if err != nil || len(items) != 2 || items[0].NativeTools != `{"deepseek-responses":["web_search","read_url"]}` || items[1].NativeTools != `{"deepseek-responses":[]}` {
		t.Fatalf("legacy declarations: %+v, %v", items, err)
	}
}
