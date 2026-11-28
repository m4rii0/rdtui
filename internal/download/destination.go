package download

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Destination isolates one transfer, including any aria2 control files, on the
// same filesystem as the final name. Only Publish can change the final name.
type Destination struct {
	dir     string
	final   string
	replace bool
}

func StageDestination(final string, replace bool) (*Destination, error) {
	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	stage, err := makeStageDir(dir)
	if err != nil {
		return nil, err
	}
	return &Destination{dir: stage, final: final, replace: replace}, nil
}

func (d *Destination) Path() string { return filepath.Join(d.dir, "payload") }

// Publish returns success once the final name is committed, even if the
// context is canceled afterward.
func (d *Destination) Publish(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publishFile(ctx, d.Path(), d.final, d.replace); err != nil {
		return fmt.Errorf("publish %s: %w", d.final, err)
	}
	return nil
}

func (d *Destination) Cleanup() error {
	return os.RemoveAll(d.dir)
}
