//go:build linux || darwin

package download

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReplacementUsesOnlyStagedOwnerReadWriteBits(t *testing.T) {
	for _, tc := range []struct {
		name              string
		old, staged, want os.FileMode
	}{
		{"private destination", 0o600, 0o644, 0o600},
		{"restrictive staged permissions", 0o664, 0o444, 0o400},
		{"ignore destination mode", 0o000, 0o766, 0o600},
		{"no staged owner permissions", 0o644, 0o066, 0o000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			final := filepath.Join(t.TempDir(), "file")
			dest, err := StageDestination(final, true)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = dest.Cleanup() }()
			for path, mode := range map[string]os.FileMode{final: tc.old, dest.Path(): tc.staged} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(final)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != tc.want {
				t.Fatalf("replaced mode %o with %o, want %o", tc.old, mode, tc.want)
			}
		})
	}
}

func TestReplacementOfMissingFileUsesCreateOnlyPermissions(t *testing.T) {
	final := filepath.Join(t.TempDir(), "file")
	dest, err := StageDestination(final, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dest.Cleanup() })
	if err := os.WriteFile(dest.Path(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dest.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(final)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Fatalf("create-only mode = %o, want 644", mode)
	}
}

func TestReplacementKeepsStagedUnixOwnership(t *testing.T) {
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
		if err := os.Chmod(path, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	staged, err := os.Stat(dest.Path())
	if err != nil {
		t.Fatal(err)
	}
	st := staged.Sys().(*syscall.Stat_t)
	uid, gid := st.Uid, st.Gid
	if os.Geteuid() == 0 {
		uid, gid = uid^1, gid^1
	} else {
		groups, err := os.Getgroups()
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range groups {
			if uint32(group) != st.Gid {
				gid = uint32(group)
				break
			}
		}
		if gid == st.Gid {
			t.Skip("requires a supplementary group to exercise a different destination group")
		}
	}
	if err := os.Chown(final, int(uid), int(gid)); err != nil {
		t.Fatal(err)
	}
	if err := dest.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(final)
	if err != nil {
		t.Fatal(err)
	}
	got := info.Sys().(*syscall.Stat_t)
	if got.Uid != st.Uid || got.Gid != st.Gid || info.Mode().Perm() != 0o600 {
		t.Fatalf("replacement: owner/group %d/%d, mode %o; want %d/%d, 600",
			got.Uid, got.Gid, info.Mode().Perm(), st.Uid, st.Gid)
	}
}

func TestReplacementDoesNotFollowDestinationSymlink(t *testing.T) {
	dir := t.TempDir()
	target, final := filepath.Join(dir, "target"), filepath.Join(dir, "file")
	if err := os.WriteFile(target, []byte("untouched"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, final); err != nil {
		t.Fatal(err)
	}
	dest, err := StageDestination(final, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dest.Cleanup() })
	if err := os.WriteFile(dest.Path(), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dest.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{final: "replacement", target: "untouched"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("read %s: %q, %v; want %q", path, data, err, want)
		}
	}
	info, err := os.Stat(final)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("symlink replacement mode = %o, want 600", mode)
	}
}
