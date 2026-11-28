//go:build !windows && !linux && !darwin

package download

import (
	"context"
	"os"
)

func publishNewFile(ctx context.Context, staged, final string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(staged, final)
}

func readAccessACL(string) ([]byte, error) { return nil, nil }

func applyAccessACL(path string, _ []byte, mode os.FileMode) error { return os.Chmod(path, mode) }
