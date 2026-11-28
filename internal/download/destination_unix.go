//go:build !windows

package download

import (
	"errors"
	"os"
)

func makeStageDir(dir string) (string, error) {
	return os.MkdirTemp(dir, ".rdtui-download-*")
}

func publishFile(staged, final string, replace bool) error {
	if replace {
		// Keep a private destination private, without granting permissions that
		// the downloader's umask withheld. Do not follow a destination symlink.
		old, err := os.Lstat(final)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && old.Mode().IsRegular() {
			file, err := os.Stat(staged)
			if err != nil {
				return err
			}
			if err := os.Chmod(staged, file.Mode().Perm()&old.Mode().Perm()); err != nil {
				return err
			}
		}
		return os.Rename(staged, final)
	}
	return publishNewFile(staged, final)
}
