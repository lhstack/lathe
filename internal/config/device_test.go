package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestDeviceIDFollowsHostNotSessionData(t *testing.T) {
	load := func(home, data string) *Config {
		t.Helper()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("AGENT_DATA_DIR", data)
		t.Setenv("AGENT_WORK_DIR", data)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	home, data := t.TempDir(), t.TempDir()
	cfg := load(home, data)
	if cfg.DeviceIDPath != filepath.Join(home, ".lathe-device-id") {
		t.Fatalf("unexpected device ID path: %s", cfg.DeviceIDPath)
	}
	if _, err := os.Stat(cfg.DeviceIDPath); !os.IsNotExist(err) {
		t.Fatalf("loading config should not create a device file: %v", err)
	}
	id, err := cfg.DeviceID()
	if err != nil || id == "" {
		t.Fatalf("first use: %v", err)
	}
	stat, err := os.Stat(cfg.DeviceIDPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && stat.Mode().Perm()&0o077 != 0 {
		t.Fatalf("device file is not private: %v", stat.Mode())
	}
	if got, err := load(home, t.TempDir()).DeviceID(); err != nil || got != id {
		t.Fatalf("fresh config with another data directory lost the device ID: %v", err)
	}
	if got, err := load(t.TempDir(), data).DeviceID(); err != nil || got == id {
		t.Fatalf("a different host using the same data must have a different ID: %v", err)
	}
}

func TestDeviceIDConcurrentFirstUse(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".lathe-device-id")
	var wg sync.WaitGroup
	var ids [16]string
	start := make(chan struct{})
	for i := range ids {
		wg.Go(func() {
			cfg := &Config{DeviceIDPath: path}
			<-start
			id, err := cfg.DeviceID()
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	close(start)
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatal("concurrent first use returned inconsistent device IDs")
		}
	}
	if files, err := os.ReadDir(home); err != nil || len(files) != 1 || files[0].Name() != filepath.Base(path) {
		t.Fatalf("unexpected files after creation: %v, %v", files, err)
	}
}

func TestDeviceIDRejectsBrokenStorage(t *testing.T) {
	cfg := &Config{DeviceIDPath: filepath.Join(t.TempDir(), ".lathe-device-id")}
	for _, bad := range []string{"", strings.Repeat("x", 36)} {
		if err := os.WriteFile(cfg.DeviceIDPath, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if id, err := cfg.DeviceID(); err == nil || id != "" {
			t.Fatal("invalid ID must return an error, not a replacement")
		}
		if got, err := os.ReadFile(cfg.DeviceIDPath); err != nil || string(got) != bad {
			t.Fatalf("invalid file was modified: %v", err)
		}
	}
	cfg.DeviceIDPath = filepath.Join(t.TempDir(), "missing", ".lathe-device-id")
	if id, err := cfg.DeviceID(); err == nil || id != "" {
		t.Fatal("creation failure must not yield an ephemeral ID")
	}
}
