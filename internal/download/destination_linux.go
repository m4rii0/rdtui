package download

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishNewFile(staged, final string) error {
	err := unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, final, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		// Older kernels/filesystems can still atomically claim a name by linking.
		return os.Link(staged, final)
	}
	return err
}
