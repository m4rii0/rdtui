package download_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/m4rii0/rdtui/internal/download"
)

func TestMacDesktopHandoff(t *testing.T) {
	// Capture the real child process arguments and stdin without opening a
	// window or replacing the runner's clipboard.
	dir := t.TempDir()
	capture := filepath.Join(dir, "capture")
	t.Setenv("CAPTURE", capture)
	t.Setenv("PATH", dir)
	for name, script := range map[string]string{
		"pbcopy": `exec /bin/cat > "$CAPTURE"`,
		"open":   `printf '%s\0' "$@" > "$CAPTURE"`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	check := func(want string) {
		t.Helper()
		got, err := os.ReadFile(capture)
		if err != nil || string(got) != want {
			t.Fatalf("helper received %q, want %q (read error: %v)", got, want, err)
		}
	}
	desktop := download.NewSystemDesktop(t.Context())
	const url = "https://example.test/movie?part=1&lang=ja"
	if copied, err := desktop.CopyURL(t.Context(), url); err != nil || !copied {
		t.Fatalf("copy: %v, %v", copied, err)
	}
	check(url)

	path := filepath.Join(dir, "movie & 日本語.mkv")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := desktop.OpenFile(path); err != nil {
		t.Fatal(err)
	}
	check(path + "\x00")
	if err := desktop.RevealInDirectory(path); err != nil {
		t.Fatal(err)
	}
	check("-R\x00" + path + "\x00")
}
