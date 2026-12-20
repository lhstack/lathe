//go:build !windows && !darwin && !linux

package fileops

import "os"

func RenameNew(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}
func CrossDevice(err error) bool { return false }
