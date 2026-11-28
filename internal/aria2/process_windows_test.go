package aria2

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestExecProcessStopsLauncherAndDescendant(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "child")
	t.Setenv("RDTUI_TEST_ARIA2_CHILD_PID", pidFile)
	proc, err := newExecProcess(executable, []string{"-test.run=^TestAria2LauncherFixture$"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- proc.Wait() }()
	t.Cleanup(func() { _ = proc.Kill() })
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var pid uint64
	for pid == 0 {
		select {
		case <-deadline:
			t.Fatal("launcher did not publish a child PID")
		case <-tick.C:
			data, err := os.ReadFile(pidFile)
			if err == nil {
				pid, _ = strconv.ParseUint(string(data), 10, 32)
			}
		}
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	defer windows.TerminateProcess(child, 1) // Also cleans up the launcher-only implementation.
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-deadline:
		t.Fatal("launcher was not reaped")
	}
	if status, err := windows.WaitForSingleObject(child, 1000); err != nil || status != windows.WAIT_OBJECT_0 {
		t.Fatalf("aria2 child was left running: status=%d err=%v", status, err)
	}
}

func TestAria2LauncherFixture(t *testing.T) {
	pidFile := os.Getenv("RDTUI_TEST_ARIA2_CHILD_PID")
	if pidFile == "" {
		t.Skip("subprocess fixture")
	}
	if os.Getenv("RDTUI_TEST_ARIA2_CHILD") != "" {
		time.Sleep(time.Minute)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAria2LauncherFixture$")
	cmd.Env = append(os.Environ(), "RDTUI_TEST_ARIA2_CHILD=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFile+".tmp", fmt.Appendf(nil, "%d", cmd.Process.Pid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(pidFile+".tmp", pidFile); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
}
