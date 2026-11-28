package download

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishNewFile(staged, final string) error {
	err := unix.RenamexNp(staged, final, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		return os.Link(staged, final)
	}
	return err
}
