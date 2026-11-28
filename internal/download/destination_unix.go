//go:build unix

package download

import (
	"context"
	"errors"
	"fmt"
	"os"
)

func makeStageDir(dir string) (string, error) {
	return os.MkdirTemp(dir, ".rdtui-download-*")
}

func publishFile(ctx context.Context, staged, final string, replace bool) error {
	if !replace {
		return publishNewFile(ctx, staged, final)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := os.Lstat(final)
	if errors.Is(err, os.ErrNotExist) {
		return publishNewFile(ctx, staged, final)
	}
	if err != nil {
		return err
	}
	// Rename cannot check that the destination is still the inode we looked
	// up. Never copy its metadata: keep the staged owner and group, allow
	// only its existing owner read/write bits, and remove inherited ACLs.
	if err := makeReplacementPrivate(staged); err != nil {
		return fmt.Errorf("secure staged replacement: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(staged, final)
}

func makeReplacementPrivate(staged string) error {
	file, err := os.Lstat(staged)
	if err != nil {
		return err
	}
	if !file.Mode().IsRegular() {
		return errors.New("staged payload is not a regular file")
	}
	if err := os.Chmod(staged, file.Mode().Perm()&0o600); err != nil {
		return err
	}
	return clearAccessACL(staged)
}
