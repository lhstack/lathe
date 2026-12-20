package fileops

import (
	"errors"
	"golang.org/x/sys/unix"
)

func RenameNew(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
}
func CrossDevice(err error) bool { return errors.Is(err, unix.EXDEV) }
