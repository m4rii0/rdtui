package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestConcurrentCreateOnlyPublicationHasOneWinner(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "download")
	start := make(chan struct{})
	type result struct {
		content string
		err     error
	}
	const count = 8
	results := make(chan result, count)
	for i := range count {
		dest, err := StageDestination(final, false)
		if err != nil {
			t.Fatal(err)
		}
		content := fmt.Sprint(i)
		if err := os.WriteFile(dest.Path(), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			err := dest.Publish(t.Context())
			if cleanupErr := dest.Cleanup(); cleanupErr != nil {
				t.Errorf("cleanup: %v", cleanupErr)
			}
			results <- result{content, err}
		}()
	}
	close(start)
	var winner string
	for range count {
		r := <-results
		switch {
		case r.err == nil:
			if winner != "" {
				t.Fatalf("both %q and %q replaced the destination", winner, r.content)
			}
			winner = r.content
		case !errors.Is(r.err, os.ErrExist):
			t.Errorf("unexpected publication error: %v", r.err)
		}
	}
	b, err := os.ReadFile(final)
	if err != nil || winner == "" || string(b) != winner {
		t.Fatalf("winner=%q, contents=%q, err=%v", winner, b, err)
	}
}

type cancelAtPublication struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelAtPublication) Err() error {
	c.checks++
	if c.checks == 2 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPublicationRechecksCancellationBeforeChangingName(t *testing.T) {
	for _, tc := range []struct {
		name              string
		replace, existing bool
	}{
		{name: "create"},
		{name: "replace absent", replace: true},
		{name: "replace existing", replace: true, existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			final := filepath.Join(t.TempDir(), "file")
			if tc.existing {
				if err := os.WriteFile(final, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			dest, err := StageDestination(final, tc.replace)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dest.Cleanup() })
			if err := os.WriteFile(dest.Path(), []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := dest.Publish(&cancelAtPublication{Context: ctx, cancel: cancel}); !errors.Is(err, context.Canceled) {
				t.Fatalf("publish = %v, want canceled", err)
			}
			got, err := os.ReadFile(final)
			if tc.existing && (err != nil || string(got) != "old") {
				t.Fatalf("replacement after cancellation: %q, %v", got, err)
			}
			if !tc.existing && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("creation after cancellation: %q, %v", got, err)
			}
		})
	}
}
