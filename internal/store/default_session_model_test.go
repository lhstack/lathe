package store

import "testing"

func TestDefaultSessionModelPersistsIndependentlyOfSettings(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if got, err := st.LoadDefaultSessionModel(ctx); err != nil || got != (DefaultSessionModel{}) {
		t.Fatalf("unset default = %+v, err=%v", got, err)
	}
	want := DefaultSessionModel{ModelID: "model-2", Reasoning: "high"}
	if err := st.SaveDefaultSessionModel(ctx, want); err != nil {
		t.Fatal(err)
	}
	settings, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.RetryMax = 5
	if err := st.SaveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st = reopened
	if got, err := st.LoadDefaultSessionModel(ctx); err != nil || got != want {
		t.Fatalf("reopened default = %+v, err=%v", got, err)
	}
	if err := st.SaveDefaultSessionModel(ctx, DefaultSessionModel{}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.LoadDefaultSessionModel(ctx); err != nil || got != (DefaultSessionModel{}) {
		t.Fatalf("cleared default = %+v, err=%v", got, err)
	}
	if got, err := st.LoadSettings(ctx); err != nil || got.RetryMax != 5 {
		t.Fatalf("clearing the model affected other settings: %+v, err=%v", got, err)
	}
}
