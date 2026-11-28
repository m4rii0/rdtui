package download

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishNewFile(ctx context.Context, staged, final string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := unix.Renameat2(unix.AT_FDCWD, staged, unix.AT_FDCWD, final, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		// Older kernels/filesystems can still atomically claim a name by linking.
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Link(staged, final)
	}
	return err
}

func clearAccessACL(path string) error {
	err := unix.Lremovexattr(path, "system.posix_acl_access")
	if errors.Is(err, unix.ENODATA) {
		return nil
	}
	return err
}
