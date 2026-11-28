package download_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/m4rii0/rdtui/internal/aria2"
	"github.com/m4rii0/rdtui/internal/directdl"
	"github.com/m4rii0/rdtui/internal/download"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestBackendPublishesOnlyAuthorizedBytes(t *testing.T) {
	backends := map[string]func(*testing.T) download.Backend{
		"direct": func(*testing.T) download.Backend { return directdl.NewManager() },
		"aria2": func(t *testing.T) download.Backend {
			path, err := exec.LookPath("aria2c")
			if err != nil {
				t.Skip("aria2c is not installed")
			}
			return aria2.NewManager(path)
		},
	}
	for name, create := range backends {
		for _, tc := range []struct {
			scenario string
			replace  bool
			remove   bool
			want     string
		}{
			{"late destination", false, false, "original"},
			{"confirmed replacement", true, false, "downloaded"},
			{"confirmed replacement after removal", true, true, "downloaded"},
		} {
			t.Run(name+"/"+tc.scenario, func(t *testing.T) {
				wantComplete, wantContent := tc.replace, tc.want
				switch runtime.GOOS {
				case "linux", "android", "darwin", "ios", "windows":
				default:
					if tc.replace && !tc.remove {
						// Without target-specific ACL clearing, Unix replacement fails closed.
						wantComplete, wantContent = false, "original"
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				ready, release := make(chan struct{}, 1), make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case ready <- struct{}{}:
					default:
					}
					select {
					case <-release:
						_, _ = io.WriteString(w, "downloaded")
					case <-r.Context().Done():
					}
				}))
				defer server.Close()
				backend := create(t)
				defer func() {
					drain, stop := context.WithTimeout(context.Background(), 3*time.Second)
					defer stop()
					if err := backend.Shutdown(drain); err != nil {
						t.Errorf("shutdown: %v", err)
					}
				}()
				dir := t.TempDir()
				path := filepath.Join(dir, "target")
				writeOriginal := func() {
					t.Helper()
					if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if tc.replace {
					writeOriginal()
				}
				task, err := backend.StartDownload(ctx, models.ManagedDownloadRequest{URL: server.URL + "/source", Dir: dir, Filename: "target", Replace: tc.replace})
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-ready:
				case <-ctx.Done():
					t.Fatal("backend did not request the source")
				}
				if !tc.replace {
					writeOriginal()
				} else if tc.remove {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				close(release)
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				// Leaving the progress screen stops UI polling. Publication must
				// finish even if nobody has called DownloadStatus since admission.
				if wantComplete {
					for {
						info, err := os.Stat(path)
						if err == nil && info.Size() == int64(len(wantContent)) {
							break
						}
						if err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
						select {
						case <-ctx.Done():
							t.Fatal("backend did not publish without a status observer")
						case <-ticker.C:
						}
					}
				}
				for !task.IsTerminal() {
					select {
					case <-ctx.Done():
						t.Fatal("download did not finish")
					case <-ticker.C:
					}
					task, err = backend.DownloadStatus(ctx, task.GID)
					if err != nil {
						t.Fatal(err)
					}
				}
				if task.IsComplete() != wantComplete {
					t.Fatalf("unexpected terminal status: %+v", task)
				}
				data, err := os.ReadFile(path)
				if err != nil || string(data) != wantContent {
					t.Fatalf("destination: %q, %v; want %q", data, err, wantContent)
				}
				if runtime.GOOS != "windows" && !tc.remove {
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					if mode := info.Mode().Perm(); mode&^0o600 != 0 {
						t.Fatalf("publication left permissions outside owner read/write: %o", mode)
					}
				}
			})
		}
	}
}
