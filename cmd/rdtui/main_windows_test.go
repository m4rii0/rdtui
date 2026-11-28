package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopHelperPreservesParentDebugLog(t *testing.T) {
	if os.Getenv("RDTUI_TEST_HELPER_CHILD") == "1" {
		main()
		return
	}
	cache := t.TempDir()
	logDir := filepath.Join(cache, "rdtui")
	if err := os.Mkdir(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logDir, "debug.log")
	const original = "diagnostics from the parent\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// An invalid action exercises the real child entry point without opening a desktop app.
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestDesktopHelperPreservesParentDebugLog$")
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+cache, "RDTUI_DEBUG=1",
		"RDTUI_TEST_HELPER_CHILD=1", "RDTUI_INTERNAL_DESKTOP_ACTION=invalid")
	output, err := cmd.CombinedOutput()
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 1 || !strings.Contains(string(output), "invalid internal desktop action") {
		t.Fatalf("helper was not dispatched: %v: %s", err, output)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != original {
		t.Fatalf("parent log after helper exit: %q, %v", data, err)
	}
}
