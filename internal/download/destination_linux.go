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

const accessACL = "system.posix_acl_access"

func readAccessACL(path string) ([]byte, error) {
	size, err := unix.Lgetxattr(path, accessACL, nil)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return nil, errors.New("empty POSIX ACL")
	}
	acl := make([]byte, size)
	n, err := unix.Lgetxattr(path, accessACL, acl)
	if err != nil {
		return nil, err
	}
	return acl[:n], nil
}

func applyAccessACL(path string, acl []byte, mode os.FileMode) error {
	if acl != nil {
		if err := unix.Lsetxattr(path, accessACL, acl, 0); err != nil {
			return err
		}
	} else {
		// The private staging directory may itself have inherited a default ACL.
		if err := unix.Lremovexattr(path, accessACL); err != nil &&
			!errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP) {
			return err
		}
	}
	// Linux stores the owner, group-class mask, and other mode bits in
	// the ACL. Cap the mode after installing the destination's entries.
	return os.Chmod(path, mode)
}
