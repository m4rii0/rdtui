package download

import (
	"context"
	"encoding/binary"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func publishNewFile(ctx context.Context, staged, final string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := unix.RenamexNp(staged, final, unix.RENAME_EXCL)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return os.Link(staged, final)
	}
	return err
}

func clearAccessACL(path string) error {
	const (
		referenceSize      = 8
		darwinFilesecSize  = 44 // Magic, owner/group UUIDs, entry count, and flags.
		darwinNoACL        = 0xffffffff
		darwinFilesecMagic = 0x012cc16d
	)
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	// set takes [attrreference, kauth_filesec] with no leading size.
	var buf [referenceSize + darwinFilesecSize]byte
	binary.NativeEndian.PutUint32(buf[:4], referenceSize)
	binary.NativeEndian.PutUint32(buf[4:8], darwinFilesecSize)
	binary.NativeEndian.PutUint32(buf[8:12], darwinFilesecMagic)
	binary.NativeEndian.PutUint32(buf[referenceSize+36:referenceSize+40], darwinNoACL)
	return unix.Setattrlist(path, &attrs, buf[:], unix.FSOPT_NOFOLLOW)
}
