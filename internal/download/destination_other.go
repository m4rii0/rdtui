//go:build !windows && !linux && !darwin

package download

import (
	"context"
	"errors"
	"os"
)

func publishNewFile(ctx context.Context, staged, final string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Link(staged, final)
}

// No ACL clearing implementation for this target; refuse replacement.
func clearAccessACL(string) error { return errors.ErrUnsupported }
