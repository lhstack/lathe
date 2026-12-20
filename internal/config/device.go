package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// DeviceID 只在需要提示词缓存标识时调用。已有文件损坏或不可读时不得换号。
func (c *Config) DeviceID() (string, error) {
	if !filepath.IsAbs(c.DeviceIDPath) {
		return "", errors.New("config: device ID path must be absolute")
	}
	id, err := readDeviceID(c.DeviceIDPath)
	if !errors.Is(err, os.ErrNotExist) {
		return id, err
	}
	if err := createDeviceID(c.DeviceIDPath); err != nil {
		return "", fmt.Errorf("config: create device ID: %w", err)
	}
	return readDeviceID(c.DeviceIDPath)
}

func readDeviceID(path string) (string, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !stat.Mode().IsRegular() || stat.Size() != 36 {
		return "", errors.New("config: invalid device ID file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	id, err := uuid.ParseBytes(raw)
	if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		return "", errors.New("config: invalid device ID")
	}
	return id.String(), nil
}

// 桌面和 Web 进程可能同时首次使用。先写完私有临时文件，再用硬链接原子发布，
// 不覆盖已存在的标识；双方都只使用最终路径中读到的值。
func createDeviceID(path string) (err error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".lathe-device-id-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(file.Name())) }()
	_, writeErr := file.WriteString(id.String())
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}
