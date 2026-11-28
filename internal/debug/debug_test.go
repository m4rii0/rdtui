package debug

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOpenLogReplacesLegacyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows access is controlled by the user cache directory's ACL")
	}
	dir := filepath.Join(t.TempDir(), "rdtui")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "debug.log")
	if err := os.WriteFile(path, []byte("previous log"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacy.Close() }()
	file, err := openLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("new diagnostics"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(legacy); err != nil || string(got) != "previous log" {
		t.Fatalf("legacy descriptor observed %q, %v", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new diagnostics" {
		t.Fatalf("new log contains %q, %v", got, err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", path, got, want)
		}
	}
}
