package download

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Linux's system.posix_acl_access xattr is a little-endian version followed
// by (tag, permissions, ID) entries. Mode bits alone cannot represent the
// named user below: ordinary users may read, but that user may not.
func linuxTestACL() []byte {
	const noID = ^uint32(0)
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{0x01, 6, noID},                    // owner: rw
		{0x02, 0, uint32(os.Getuid()) ^ 1}, // named user: no access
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

func TestLinuxReplacementPreservesNamedACLAndModeCap(t *testing.T) {
	for _, existingACL := range []bool{true, false} {
		name := "discard staged ACL"
		if existingACL {
			name = "preserve destination ACL"
		}
		t.Run(name, func(t *testing.T) {
			final := filepath.Join(t.TempDir(), "file")
			dest, err := StageDestination(final, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dest.Cleanup() })
			for _, path := range []string{final, dest.Path()} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			acl, aclPath := linuxTestACL(), dest.Path()
			if existingACL {
				aclPath = final
			}
			if err := unix.Lsetxattr(aclPath, "system.posix_acl_access", acl, 0); err != nil {
				if errors.Is(err, unix.ENOTSUP) {
					t.Skipf("filesystem lacks POSIX ACLs: %v", err)
				}
				t.Fatal(err)
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(final)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o644 {
				t.Fatalf("replacement mode = %o, want 644", info.Mode().Perm())
			}
			var out [256]byte
			n, err := unix.Lgetxattr(final, "system.posix_acl_access", out[:])
			if !existingACL {
				if !errors.Is(err, unix.ENODATA) {
					t.Fatalf("replacement unexpectedly has a staged ACL, read = %d, %v", n, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// chmod caps the group class, not individual named entries.
			binary.LittleEndian.PutUint16(acl[4+4*8+2:], 4)
			if got := out[:n]; !bytes.Equal(got, acl) {
				t.Fatalf("replacement ACL = %x, want %x", got, acl)
			}
		})
	}
}
