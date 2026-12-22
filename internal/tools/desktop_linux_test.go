package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopDirectoryUsesXDG(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, tc := range []struct{ name, value, want string }{
		{"no config", "", filepath.Join(home, "Desktop")},
		{"localized", `"$HOME/我的 桌面"`, filepath.Join(home, "我的 桌面")},
		{"redirected", `"/data/desktop"`, "/data/desktop"},
		{"disabled", `"$HOME/"`, ""},
		{"invalid", `"relative/path"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			if tc.value != "" {
				content := "# Desktop\nXDG_MUSIC_DIR=\"$HOME/Music\"\nXDG_DESKTOP_DIR=" + tc.value + "\n"
				if err := os.WriteFile(filepath.Join(config, "user-dirs.dirs"), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := DesktopDirectory()
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("DesktopDirectory() = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
