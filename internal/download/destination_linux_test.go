package download

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Linux POSIX ACL xattrs are a little-endian version followed by
// (tag, permissions, ID) entries.
func linuxTestACL() []byte {
	const noID = ^uint32(0)
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{0x01, 6, noID},                    // owner: rw
		{0x02, 4, uint32(os.Getuid()) ^ 1}, // named user: r
		{0x04, 4, noID},                    // owning group: r
		{0x08, 6, uint32(os.Getgid()) ^ 1}, // named group: rw
		{0x10, 6, noID},                    // group class mask: rw
		{0x20, 4, noID},                    // other: r
	} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.perm)
		acl = binary.LittleEndian.AppendUint32(acl, entry.id)
	}
	return acl
}

func TestLinuxReplacementDiscardsAccessACLs(t *testing.T) {
	for _, source := range []string{"destination", "inherited"} {
		t.Run(source, func(t *testing.T) {
			final := filepath.Join(t.TempDir(), "file")
			dest, err := StageDestination(final, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dest.Cleanup() })
			if err := os.WriteFile(final, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			path, attr := final, "system.posix_acl_access"
			if source == "inherited" {
				path, attr = filepath.Dir(dest.Path()), "system.posix_acl_default"
			}
			if err := unix.Lsetxattr(path, attr, linuxTestACL(), 0); err != nil {
				if errors.Is(err, unix.ENOTSUP) {
					t.Skipf("filesystem lacks POSIX ACLs: %v", err)
				}
				t.Fatal(err)
			}
			if err := os.WriteFile(dest.Path(), nil, 0o666); err != nil {
				t.Fatal(err)
			}
			if source == "inherited" {
				n, err := unix.Lgetxattr(dest.Path(), "system.posix_acl_access", nil)
				if err != nil || n == 0 {
					t.Fatalf("staged payload did not inherit ACL: size=%d, err=%v", n, err)
				}
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(final)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Fatalf("replacement mode = %o, want 600", mode)
			}
			n, err := unix.Lgetxattr(final, "system.posix_acl_access", nil)
			if !errors.Is(err, unix.ENODATA) {
				t.Fatalf("replacement should have no ACL: size=%d, err=%v", n, err)
			}
		})
	}
}
