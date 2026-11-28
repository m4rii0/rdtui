//go:build !windows

package download

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplacementCannotBroadenFileMode(t *testing.T) {
	for _, tc := range []struct {
		name              string
		old, staged, want os.FileMode
	}{
		{"private destination", 0o600, 0o644, 0o600},
		{"restrictive downloader umask", 0o664, 0o640, 0o640},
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
