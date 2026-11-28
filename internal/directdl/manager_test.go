package directdl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m4rii0/rdtui/internal/download"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestManagerDownloadsFileDirectly(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "12")
		_, _ = w.Write([]byte("hello world!"))
	}))
	defer server.Close()

	m := NewManager()
	t.Cleanup(func() {
		_ = m.Shutdown(context.Background())
	})

	dir := t.TempDir()
	started, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{
		URL:      server.URL,
		Dir:      dir,
		Filename: "file.txt",
	})
	if err != nil {
		t.Fatalf("StartDownload() error = %v", err)
	}

	var status models.ManagedDownload
	for range 100 {
		status, err = m.DownloadStatus(t.Context(), started.GID)
		if err != nil {
			t.Fatalf("DownloadStatus() error = %v", err)
		}
		if status.IsComplete() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !status.IsComplete() {
		t.Fatalf("status = %+v, want complete", status)
	}
	data, err := os.ReadFile(filepath.Join(dir, "file.txt"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(data) != "hello world!" {
		t.Fatalf("downloaded file = %q", data)
	}
}

// The barrier holds a start immediately before the admission/registration lock.
// Removing the closed check admits a worker after the shutdown waiter finished.
func TestStartRacingWithShutdown(t *testing.T) {
	m := NewManager()
	entered, release := make(chan struct{}), make(chan struct{})
	m.beforeAdmission = func() { close(entered); <-release }
	result := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		_, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{Dir: dir, Filename: "file"})
		result <- err
	}()
	<-entered
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(release)
	if startErr := <-result; !errors.Is(startErr, download.ErrClosed) {
		t.Fatalf("late start: %v", startErr)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func TestOnlyCompleteResponsesPublishToPreparedPath(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		status                     int
		body, length, contentRange string
		replace, chunked, success  bool
	}{
		{name: "short replacement", status: 200, body: "short", length: "20", replace: true},
		{name: "partial", status: 206, body: "half", contentRange: "bytes 0-3/8"},
		{name: "no content", status: 204},
		{name: "empty object", status: 200, length: "0", success: true},
		{name: "chunked", status: 200, body: "unmeasured", chunked: true, success: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.length != "" {
					w.Header().Set("Content-Length", tc.length)
				}
				if tc.contentRange != "" {
					w.Header().Set("Content-Range", tc.contentRange)
				}
				w.WriteHeader(tc.status)
				if tc.chunked {
					w.(http.Flusher).Flush()
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			m := NewManager()
			dir := t.TempDir()
			final := filepath.Join(dir, "object")
			if tc.replace {
				if err := os.WriteFile(final, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{
				URL: server.URL, Dir: dir, Filename: "object", Replace: tc.replace,
			})
			if err != nil || d.FilePath != final {
				t.Fatal(d, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			status := d
			for tick := time.Tick(10 * time.Millisecond); !status.IsTerminal(); {
				select {
				case <-tick:
				case <-ctx.Done():
					t.Fatal("response did not reach terminal status")
				}
				status, err = m.DownloadStatus(ctx, d.GID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if status.IsComplete() != tc.success || status.FilePath != final {
				t.Fatal(status)
			}
			data, readErr := os.ReadFile(final)
			switch {
			case tc.success:
				if readErr != nil || string(data) != tc.body {
					t.Fatal(string(data), readErr)
				}
			case tc.replace:
				if readErr != nil || string(data) != "old" {
					t.Fatal(string(data), readErr)
				}
			default:
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("unexpected publication: %q (%v)", data, readErr)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "object" {
					t.Fatalf("staging left behind: %s", entry.Name())
				}
			}
		})
	}
}

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The transport acknowledges cancellation but cannot finish until released.
// This exposes premature shutdown completion and per-caller abandoned waiters.
func blockedDownload(t *testing.T) (*Manager, <-chan struct{}, func(), *atomic.Int64) {
	t.Helper()
	m := NewManager()
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseGate := sync.OnceFunc(func() { close(release) })
	dir := t.TempDir()
	t.Cleanup(func() {
		// Failure/Goexit must release the transport before waiting for workers.
		releaseGate()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Errorf("fixture shutdown: %v", err)
		}
	})
	completed := new(atomic.Int64)
	var enteredOnce, canceledOnce sync.Once
	m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		enteredOnce.Do(func() { close(entered) })
		<-r.Context().Done()
		canceledOnce.Do(func() { close(canceled) })
		<-release
		completed.Add(1)
		return nil, r.Context().Err()
	})
	_, err := m.StartDownload(t.Context(), models.ManagedDownloadRequest{URL: "https://example.com/file", Dir: dir, Filename: "file"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	return m, canceled, releaseGate, completed
}

func TestConcurrentShutdown(t *testing.T) {
	m, canceled, release, completed := blockedDownload(t)
	const callers = 8
	results := make(chan error, callers)
	for range callers {
		go func() { results <- m.Shutdown(t.Context()) }()
	}
	<-canceled
	select {
	case err := <-results:
		t.Fatalf("shutdown finished before worker: %v", err)
	default:
	}
	release()
	for range callers {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	acceptedWorkers, completedWorkers := int64(1), completed.Load()
	if acceptedWorkers != completedWorkers {
		t.Fatal("shutdown left admitted work")
	}
}

func TestShutdownDeadlineCanBeRetried(t *testing.T) {
	m, canceled, release, completed := blockedDownload(t)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	firstCloseErr := m.Shutdown(ctx)
	if !errors.Is(firstCloseErr, context.DeadlineExceeded) {
		t.Fatal(firstCloseErr)
	}
	<-canceled
	_, startErr := m.StartDownload(t.Context(), models.ManagedDownloadRequest{Dir: t.TempDir(), Filename: "late"})
	release()
	secondCloseErr := m.Shutdown(t.Context())
	if secondCloseErr != nil {
		t.Fatal(secondCloseErr)
	}
	if !errors.Is(startErr, download.ErrClosed) {
		t.Fatalf("late start: %v", startErr)
	}
	if completed.Load() != 1 {
		t.Fatal("shutdown left admitted work")
	}
}

func TestBlockedDownloadCleanupDrainsWithoutExplicitRelease(t *testing.T) {
	var m *Manager
	var release func()
	var completed *atomic.Int64
	t.Run("fixture", func(t *testing.T) {
		m, _, release, completed = blockedDownload(t)
		// Returning here models any early assertion/Goexit before explicit release.
	})
	defer func() {
		release()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	}()
	if completed.Load() != 1 {
		t.Fatal("fixture cleanup left blocked transport worker")
	}
	select {
	case <-m.done:
	default:
		t.Fatal("fixture cleanup did not finish shutdown")
	}
}

func TestTransferContextCancelsHTTP(t *testing.T) {
	m := NewManager()
	ctx, cancel := context.WithCancel(t.Context())
	entered, canceled := make(chan struct{}), make(chan struct{})
	m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
		return nil, r.Context().Err()
	})
	_, err := m.StartDownload(ctx, models.ManagedDownloadRequest{URL: "https://example.com/file", Dir: t.TempDir(), Filename: "file"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel()
	// A deterministic barrier on the manager's task set, not scheduler timing.
	// Baseline has no transfer bridge, so inspect the actual request context.
	select {
	case <-canceled:
	case <-time.After(time.Second):
		_ = m.Shutdown(t.Context())
		t.Fatal("transfer cancellation did not reach HTTP request")
	}
	if err := m.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type publicationTestBody struct {
	io.Reader
	onEOF   func()
	onClose func() error
}

func (b publicationTestBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		b.onEOF()
	}
	return n, err
}

func (b publicationTestBody) Close() error { return b.onClose() }

func TestDirectCancellationRespectsPublicationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		shutdown, afterCommit bool
	}{
		{name: "transfer before commit"},
		{name: "manager before commit", shutdown: true},
		{name: "transfer after commit", afterCommit: true},
		{name: "manager after commit", shutdown: true, afterCommit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadline, finish := context.WithTimeout(t.Context(), 5*time.Second)
			defer finish()
			ctx, cancel := context.WithCancel(deadline)
			defer cancel()
			m := NewManager()
			dir := t.TempDir()
			t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
			final := filepath.Join(dir, "file")
			if err := os.WriteFile(final, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			atBoundary, release := make(chan context.Context, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			m.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := publicationTestBody{
					Reader: strings.NewReader("new"),
					onEOF: func() {
						atBoundary <- r.Context()
						<-release
					},
					onClose: func() error {
						// Hold any post-commit cleanup until cancellation, without
						// requiring the backend to close the body after publishing.
						if tc.afterCommit {
							if data, _ := os.ReadFile(final); string(data) == "new" {
								<-r.Context().Done()
								return r.Context().Err()
							}
						}
						return r.Context().Err()
					},
				}
				return &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: 3}, nil
			})
			d, err := m.StartDownload(ctx, models.ManagedDownloadRequest{
				URL: "https://example.com/file", Dir: dir, Filename: "file", Replace: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			var request context.Context
			select {
			case request = <-atBoundary:
			case <-deadline.Done():
				t.Fatal("transfer did not reach publication boundary")
			}
			want := "old"
			if tc.afterCommit {
				unblock()
				want = "new"
				// Use the committed file, not the order of body.Close and Publish,
				// to determine which side of the boundary we are canceling on.
				for tick := time.Tick(time.Millisecond); ; {
					data, err := os.ReadFile(final)
					if err != nil {
						t.Fatal(err)
					}
					if string(data) == want {
						break
					}
					select {
					case <-tick:
					case <-deadline.Done():
						t.Fatal("transfer did not publish")
					}
				}
			}
			if data, err := os.ReadFile(final); err != nil || string(data) != want {
				t.Fatalf("before cancellation: got %q, %v; want %q", data, err, want)
			}
			done := make(chan error, 1)
			if tc.shutdown {
				go func() { done <- m.Shutdown(deadline) }()
			} else {
				cancel()
			}
			select {
			case <-request.Done():
			case <-deadline.Done():
				t.Fatal("cancellation did not reach download")
			}
			unblock()
			if tc.shutdown {
				err = <-done
			} else {
				err = m.Shutdown(deadline)
			}
			if err != nil {
				t.Fatal(err)
			}
			status, err := m.DownloadStatus(deadline, d.GID)
			if err != nil || !status.IsTerminal() || status.IsComplete() != tc.afterCommit {
				t.Fatalf("completion after cancellation: %+v, %v", status, err)
			}
			if !tc.afterCommit && (!status.IsError() || !strings.Contains(status.ErrorMessage, context.Canceled.Error())) {
				t.Fatalf("unpublished transfer did not report cancellation: %+v", status)
			}
			if data, err := os.ReadFile(final); err != nil || string(data) != want {
				t.Fatalf("after cancellation: got %q, %v; want %q", data, err, want)
			}
		})
	}
}

func TestManagerShutdownCancelsConcurrentDownloads(t *testing.T) {
	t.Parallel()
	const count = 8
	dir := t.TempDir()
	requests := make(chan struct{}, count)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	m := NewManager()
	t.Cleanup(func() {
		// t.Context is canceled before cleanup; shutdown needs its own context.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Shutdown(ctx); err != nil {
			t.Errorf("cleanup Shutdown() error = %v", err)
		}
	})
	type result struct {
		download models.ManagedDownload
		err      error
	}
	results := make(chan result, count)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			download, err := m.StartDownload(ctx, models.ManagedDownloadRequest{
				URL: server.URL, Dir: dir, Filename: fmt.Sprintf("file-%d", i),
			})
			results <- result{download, err}
		})
	}
	wg.Wait()
	ids := make(map[string]bool, count)
	for range count {
		res := <-results
		if res.err != nil {
			t.Fatalf("StartDownload() error = %v", res.err)
		}
		if res.download.GID == "" || ids[res.download.GID] {
			t.Fatalf("download ID %q is empty or duplicated", res.download.GID)
		}
		ids[res.download.GID] = true
	}
	for range count {
		select {
		case <-requests:
		case <-ctx.Done():
			t.Fatalf("waiting for active requests: %v", ctx.Err())
		}
	}
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	for id := range ids {
		status, err := m.DownloadStatus(ctx, id)
		if err != nil {
			t.Fatalf("DownloadStatus(%q) error = %v", id, err)
		}
		if !status.IsError() || !strings.Contains(status.ErrorMessage, context.Canceled.Error()) {
			t.Errorf("download %q after shutdown = %+v, want cancellation error", id, status)
		}
	}
}
