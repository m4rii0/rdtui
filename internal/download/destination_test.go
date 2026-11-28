package download

import (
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
