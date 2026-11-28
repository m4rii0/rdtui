//go:build !windows

package debug

import (
	"os"
	"path/filepath"
)

func openPlatformLog(dir string) (*os.File, error) {
	// Earlier versions created this directory with broader permissions.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, ".debug-*")
	if err != nil {
		return nil, err
	}
	// Replace the old inode, so readers that opened it before the permission
	// change cannot read new diagnostics through their existing descriptors.
	if err := os.Rename(file.Name(), filepath.Join(dir, "debug.log")); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	return file, nil
}
