//go:build unix

package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
)

func makeStageDir(dir string) (string, error) {
	return os.MkdirTemp(dir, ".rdtui-download-*")
}

func publishFile(ctx context.Context, staged, final string, replace bool) error {
	if !replace {
		return publishNewFile(ctx, staged, final)
	}
	old, err := os.Lstat(final)
	if errors.Is(err, os.ErrNotExist) {
		return publishNewFile(ctx, staged, final)
	}
	if err != nil {
		return err
	}
	// Replacing a symlink still replaces the link itself, not its referent.
	if old.Mode().IsRegular() {
		if err := preserveUnixPermissions(staged, final, old); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(staged, final)
}

func preserveUnixPermissions(staged, final string, old os.FileInfo) error {
	file, err := os.Lstat(staged)
	if err != nil {
		return err
	}
	if !file.Mode().IsRegular() {
		return errors.New("staged payload is not a regular file")
	}
	acl, err := readAccessACL(final)
	if err != nil {
		return fmt.Errorf("read destination ACL: %w", err)
	}
	before, after := old.Sys().(*syscall.Stat_t), file.Sys().(*syscall.Stat_t)
	if before.Uid != after.Uid {
		// Clearing owner bits wouldn't help: the new owner could change them.
		if err := os.Chown(staged, int(before.Uid), -1); err != nil {
			return fmt.Errorf("preserve destination owner: %w", err)
		}
	}
	mode := file.Mode().Perm() & old.Mode().Perm()
	if before.Gid != after.Gid {
		if err := os.Chown(staged, -1, int(before.Gid)); err != nil {
			if acl != nil {
				return fmt.Errorf("preserve ACL owning group: %w", err)
			}
			// The staged group isn't entitled to group access. Members of
			// the old group will now use the other bits, so cap those too.
			mode = mode&0o700 | (mode & (old.Mode().Perm() >> 3) & 0o007)
		}
	}
	// Copy named entries, including entries that restrict access compared
	// with the mode bits; the platform decides how the mode caps them.
	if err := applyAccessACL(staged, acl, mode); err != nil {
		return fmt.Errorf("preserve destination permissions: %w", err)
	}
	return nil
}
