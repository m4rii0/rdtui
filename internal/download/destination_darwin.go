package download

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"syscall"
	"unsafe"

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

const (
	darwinFilesecMagic = 0x012cc16d
	darwinFilesecSize  = 44 // Magic, owner/group UUIDs, entry count, and flags.
	darwinACESize      = 24
	darwinACEMaxCount  = 128
	darwinNoACL        = 0xffffffff
)

func readAccessACL(path string) ([]byte, error) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	// get returns [total size, attrreference, kauth_filesec]. x/sys only
	// wraps the setter; use the Darwin syscall without requiring cgo.
	const headerSize = 4 + 8
	var buf [headerSize + darwinFilesecSize + darwinACESize*darwinACEMaxCount]byte
	_, _, errno := syscall.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		unix.FSOPT_NOFOLLOW|unix.FSOPT_REPORT_FULLSIZE, 0)
	if errors.Is(errno, unix.ENOTSUP) {
		return nil, nil
	}
	if errno != 0 {
		return nil, errno
	}
	total := int(binary.NativeEndian.Uint32(buf[:4]))
	offset := 4 + int(int32(binary.NativeEndian.Uint32(buf[4:8])))
	size := int(binary.NativeEndian.Uint32(buf[8:12]))
	if total < headerSize || total > len(buf) {
		return nil, errors.New("invalid extended security attribute size")
	}
	if size == 0 {
		return nil, nil
	}
	if offset < headerSize || size < darwinFilesecSize || offset > total-size {
		return nil, errors.New("invalid extended security attribute reference")
	}
	acl := buf[offset : offset+size]
	if binary.NativeEndian.Uint32(acl[:4]) != darwinFilesecMagic {
		return nil, errors.New("invalid extended security attribute")
	}
	if binary.NativeEndian.Uint32(acl[36:40]) == darwinNoACL {
		return nil, nil
	}
	return bytes.Clone(acl), nil
}

func applyAccessACL(path string, acl []byte, mode os.FileMode) error {
	// Darwin's ACL does not mirror the mode. Apply the mode cap before an
	// existing deny ACE can prevent us from adjusting the file's metadata.
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	if acl == nil {
		// Avoid setting a security attribute on filesystems without ACLs.
		old, err := readAccessACL(path)
		if err != nil || old == nil {
			return err
		}
		var empty [darwinFilesecSize]byte
		binary.NativeEndian.PutUint32(empty[:4], darwinFilesecMagic)
		binary.NativeEndian.PutUint32(empty[36:40], darwinNoACL)
		acl = empty[:]
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	// set takes [attrreference, kauth_filesec] with no leading size.
	var buf [8 + darwinFilesecSize + darwinACESize*darwinACEMaxCount]byte
	binary.NativeEndian.PutUint32(buf[:4], 8)
	binary.NativeEndian.PutUint32(buf[4:8], uint32(len(acl)))
	copy(buf[8:], acl)
	return unix.Setattrlist(path, &attrs, buf[:8+len(acl)], unix.FSOPT_NOFOLLOW)
}
