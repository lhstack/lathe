package store

import "testing"

func TestExtensionPreferencePersistenceAndIsolation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 旧库没有偏好表，升级不得影响既有工作目录或设置。
	if _, err := st.db.Exec(`DROP TABLE extension_preferences`); err != nil {
		t.Fatal(err)
	}
	reopen := func() {
		t.Helper()
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		st, err = Open(dir)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	global := ExtensionKey{Source: "global", Kind: "tool", Server: "git", Name: "commit"}
	a, b := global, global
	a.WorkDir, b.WorkDir = "project-a", "project-b"
	on, off := true, false
	if err := st.SetExtensionPreferences(ctx, []ExtensionKey{global, b}, &off); err != nil {
		t.Fatal(err)
	}
	if err := st.SetExtensionPreferences(ctx, []ExtensionKey{a}, &on); err != nil {
		t.Fatal(err)
	}
	reopen()
	defer st.Close()
	check := func(key ExtensionKey, count int, expected bool) {
		t.Helper()
		prefs, err := st.ExtensionPreferences(ctx, key.WorkDir)
		value, found := prefs[key]
		if err != nil || len(prefs) != count || !found || value != expected {
			t.Fatalf("preferences for %+v: %+v, %v", key, prefs, err)
		}
	}
	check(global, 1, false)
	check(a, 2, true)
	check(b, 2, false)
	if _, err := st.db.Exec(`CREATE TRIGGER fail_second BEFORE DELETE ON extension_preferences
		WHEN OLD.work_dir='project-b' BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	if err := st.SetExtensionPreferences(ctx, []ExtensionKey{a, b}, nil); err == nil {
		t.Fatal("expected failed batch")
	}
	check(a, 2, true)
}
